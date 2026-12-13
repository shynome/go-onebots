# go-onebots

把 **QQ 官方机器人**（QQ 开放平台）包装成 **OneBot v11** WebSocket 服务端，
可直接被 [ZeroBot](https://github.com/wdvxdr1123/ZeroBot) 等 OneBot v11 客户端连接。

- 只支持 QQ 官方后端
- 只支持 OneBot v11
- 只支持 WebSocket（正向 WS）
- 后端使用 PocketBase（配置与管理界面开箱即用）

## 能力与限制

**支持**

| OneBot action | 说明 |
| --- | --- |
| `get_login_info` | 返回机器人自身 id（映射后的 int64）与名称 |
| `send_private_msg` / `send_group_msg` / `send_msg` | 文本与图片走 Markdown，语音/视频/文件走富媒体；带 `reply` 段时走被动回复，否则为主动消息 |
| `delete_msg` | 撤回消息（QQ 官方限时约 2 分钟） |
| `get_stranger_info` / `get_group_member_info` | 返回最后见到的昵称 / 群名片 / 角色快照；`get_stranger_info` 额外返回本地备注 `remark` |
| `get_group_info` / `get_group_list` | 从已见过的群生成，群名无法获取；`get_group_info` 额外返回 `bot_role` / `allow_proactive_msg` / `recv_msg_setting`（`no_cache=true` 时强制刷新，接口非白名单时字段为空） |
| `get_msg` | 从事件缓存重建原消息（保留期内有效，含机器人自己发的） |
| `get_group_msg_history` / `get_friend_msg_history` | 群 / 私聊消息历史，按时间升序，`count` 默认 20 / 上限 100 |
| `get_friend_list` / `get_group_member_list` | 官方无此接口，用事件缓存里见过的好友 / 群成员生成，不完整；`remark` 是本实现的本地备注 |
| `set_friend_remark` / `set_group_remark` | 非标准扩展（与 NapCat / go-cqhttp 同名），写本地备注；`remark` 传空串表示清除。备注只存在 `onebot_id_map.extra` 里，**不会同步到 QQ**，换协议端或换 bot 不互通 |
| `get_status` / `get_version_info` | 本地返回 |

**事件**：`C2C_MESSAGE_CREATE` → 私聊消息；`GROUP_AT_MESSAGE_CREATE` → 群 @ 消息；
`GROUP_MESSAGE_CREATE` → 群内全量消息（需在开放平台开启「接收所有消息」，不 @ 机器人时不触发命令）。
入站附件（图片 / 语音 / 视频 / 文件）会转成对应的 OneBot 消息段，`sender` 带真实昵称、群名片与群角色。

群管理事件（`GROUP_ADD_ROBOT` / `GROUP_DEL_ROBOT` / `GROUP_MSG_RECEIVE` / `GROUP_MSG_REJECT`）
与单聊开关事件（`C2C_MSG_RECEIVE` / `C2C_MSG_REJECT` / `FRIEND_ADD` / `FRIEND_DEL`）只更新
`onebot_id_map` 里的状态快照（`extra.state` / `extra.proactive` / `extra.friend`），
不推给 OneBot 客户端。

消息作者带 `union_openid` 时（仅特殊应用绑定后返回）会写入 `onebot_id_map.union_openid`，
可在后台按该列检索；它不参与 `openid -> num` 映射，也不影响 OneBot 的 `user_id`。

**本地备注**：`extra.remark` 只能通过 `set_friend_remark` / `set_group_remark` 写入，
或直接在后台改 `onebot_id_map` 记录的 `extra` 字段。QQ 侧没有备注数据，两者不互通。

**消息缓存**：所有入站的聊天消息都会写进 `onebot_events`。客户端掉线期间到达的消息会在
重连后自动补发（保留 30 分钟 / 最多 2000 条），服务重启也会从库里恢复未投递事件。
补发的事件与实时事件内容一致，插件按正常消息处理即可；未投递事件可以在后台按
`delivered = false` 查到。

**历史清理**：`onebot_events` 按 PocketBase 的 `Settings → Logs → Max days` 定期清理
（每天 03:30），中转媒体 `onebot_media` 也按同一保留天数清理，无需单独配置。
`get_msg`、`get_group_msg_history`、`get_friend_msg_history` 与好友 / 群成员列表都基于这份缓存，
超出保留期的消息查不到；好友与成员只能覆盖机器人收到过消息（或好友事件）的用户，不是全量。

**发送可靠性**：每条发出的消息先写入 `onebot_outbox`（`pending`），发送成功转 `sent`
并回填 QQ 消息 id。网络错误 / 429 / 5xx 会退避重试（1s、2s，共 3 次尝试），
其余 4xx（内容审核、权限、频次限制）不重试，直接转 `failed` 并返回错误。
进程崩溃遗留的 `pending` 由每分钟一次的定时任务补发，超过 5 分钟
或累计尝试 3 次后直接标记 `failed`——避免把陈旧消息发到群里。
这张表在 PocketBase 后台可见，便于排查。

> 已知限制：如果 QQ 实际已收到但 HTTP 响应超时，重发会导致重复消息，属 at-least-once，无法完全避免。

**被动回复**：消息里带 `reply` 段时，服务端会取出该入站事件的 `msg_id`，作为 QQ 被动回复凭证
（5 分钟内有效，每个 `msg_id` 最多 5 条），事件里带 `msg_idx` 时同时保留 `message_reference` 的引用展示。
不带 `reply` 段仍是主动消息，QQ 可能直接拒绝（`40034105 主动消息失败, 无权限`）。

**媒体转发**：消息段里的媒体支持四种来源——公网 URL（直接透传）、`base64://`、
`file://`（服务端本机路径）、以及**内网 URL**（`10/8`、`172.16/12`、`192.168/16`、`127/8`、
`localhost`、`*.local`、无点主机名如 `http://nas/a.png`）。内网地址 QQ 服务器拉不到，
会先由服务端下载并存入 PocketBase 中转，再用可访问链接发送；单文件上限 100MB，
且要求**服务端自身能访问该地址**（同内网 / VPN / 同机）。

中转媒体（本地文件 / `base64://` / 内网 URL）**依赖 S3**：未配置 S3 时直接返回
`未配置 S3, 不支持发送图片等中转媒体`，提示改用公网可访问的 URL。
公网 URL 直接透传，不受影响。

S3 可以填**内网 endpoint**（如阿里云 `oss-cn-hangzhou-internal.aliyuncs.com`）：
上传走内网更快也更省流量；生成给 QQ 的下载链接时会自动去掉域名里的 `-internal`，
改用公网域名签名（预签名会把 host 一起签进去，不能用内网域名签）。
自检用内网域名单独签一次，服务器访问不到公网域名也不影响发送。
其它 provider 的 endpoint 原样使用，不做改写。

媒体在**写入发送队列之前**就转存好，`onebot_outbox.segments` / `onebot_events.event`
里只留 `media://<记录id>` 引用，不再保留 base64 副本；发送与查历史时按 id 现取新的
预签名链接，所以文件在存储里只有 `onebot_media` 一份。同一个来源（公网 URL 或内容
sha256）只会转存一次，跨消息复用。

**入站媒体同样会转存**：QQ 下发的附件链接带 `rkey`，实测 **2 小时左右就失效**
（之后返回 `-5503007 download url has expired`，文件被清理则是 `-5503042 file has expired`）。
所以收到消息时就把图片 / 语音 / 视频 / 文件下载进 `onebot_media`，
事件里段变成 `{"file":"<文件名>","url":"media://<记录id>"}`：
- 推给 OneBot 客户端的是现签链接，插件拿到就能直接下载
- 落库的事件保留引用，`get_msg` / 历史查询时重新签发，不怕过期
- 转存前用 QQ 声明的文件大小预判，超过 **100MB** 上限直接跳过（一个字节都不下载）
- 下载是流式写临时文件，大视频不占内存；单条消息总预算 **120 秒**，多附件并发 4 路
- 未配 S3、下载失败或超限时**保留 QQ 原链接**继续投递，
  不会因为转存失败丢消息（此时链接仍是 2 小时短效的）

`onebot_events.raw` 仍保留 QQ 原始事件 JSON（含 `rkey`），只用于排查。

**图文顺序**：QQ 的富媒体消息（`msg_type=7`）固定把图片排在文字前面，无法调整，
而且一条消息只能带一个媒体。所以**默认都走 Markdown 消息**（`msg_type=2`）：
纯文本、图片、图文混排都统一用 markdown 发送，图片位置严格按消息段的顺序，
多张图也在同一条里，尺寸从图片本身读取（QQ 要求 markdown 图片必须带宽高）。

| 消息组成 | 发送方式 |
| --- | --- |
| **纯文本** | **Markdown** |
| **纯图片（1 张或多张）** | **Markdown，一条消息可含多张图** |
| **文本 + 纯图片** | **Markdown 图文混排，一条消息可含多张图** |
| 文本 + 视频/语音/文件 | 富媒体（markdown 不支持这些类型），每条消息一个媒体 |
| 文本（或图片）+ `keyboard` 段 | Markdown + 内嵌键盘（互动按钮） |

也可以显式发 markdown：`{"type":"markdown","data":{"content":"## 标题\n正文"}}`。
自动拼接时普通文本会做转义（`\`、反引号、`*`、`_`、`#`、`[`、`]`、`~`、`|`、`>`
与行首的 `-`/`+`），不会被当成格式渲染；显式 markdown 段则原样发送，由你完全控制。

**互动按钮（内嵌键盘）**：发一个 `keyboard` 段，会随 markdown 消息一起下发给 QQ：

```json
{
  "type": "keyboard",
  "data": {
    "content": "{\"content\":{\"rows\":[{\"buttons\":[{\"id\":\"signin\",\"render_data\":{\"label\":\"签到\",\"style\":1},\"action\":{\"type\":2,\"permission\":{\"type\":1},\"data\":\"/签到\",\"enter\":true}}]}]}}"
  }
}
```

- `data.content` 填完整键盘对象（`{"id":"模板ID"}` 或 `{"content":{"rows":[...]}}`），
  也可以只给按钮行数组 `[{"buttons":[...]}]`（自动包成 `content.rows`）；模板键盘也可用 `data.id`
- 带按钮的消息一律走 markdown（`msg_type=2`），**必须同时有文本或图片**，否则按钮无处挂载会被跳过
- 与 `record` / `video` / `file` 同发时按钮会被跳过（这三类走富媒体消息，挂不上键盘）
- `action.type=2` 指令按钮：点击等同用户发送 `@bot data`，走普通消息事件，现有命令插件直接生效
- 管理员专属：`"permission":{"type":1}`；`0`=指定用户（`specify_user_ids` 填成员 `member_openid`），`2`=所有人。
  `permission` 属于 `Action`，对跳转 / 回调 / 指令三种按钮都生效，由客户端按点击者身份校验
- 同一分组联动变灰是另一个字段：`Button.group_id`，**只有 `action.type=1`（回调按钮）时才有效**
- `action.type=1` 回调按钮需订阅 `INTERACTION` 事件并响应，本服务未实现

**限制（QQ 官方 API 本身）**

- 私聊只能收到用户主动发起的会话
- 群聊需在开放平台开启「接收所有消息」才能收到全量消息，否则只有 @ 机器人
- 拿不到群名、群成员列表、成员入群时间等资料（查询类 API 只能返回消息里见过的快照）
- 机器人可以 **@全体成员**：content 里写 `<qqbot-at-everyone />`，需机器人为群管理员，
  且**每群每天 1 次**（服务端已加本地冷却）
- 也支持 **@单个成员**：`at` 段（`qq` 填成员真实号码）会渲染成
  `<qqbot-at-user id="member_openid" />`，前提是服务端见过该成员的消息（号码与 openid 已有映射）
- 频道相关、群管类（`set_group_ban` / `set_group_kick` / `get_forward_msg` 等）官方无接口，返回 `retcode=1404`

## 快速开始

```bash
go run . serve --http=127.0.0.1:8090
```

1. 打开 `http://127.0.0.1:8090/_/` 创建首个超级管理员
2. 在 `qq_bots` 中新增记录：
   - `name`：随意
   - `app_id` / `app_secret`：QQ 开放平台凭证（AppID 是纯数字）
   - `enabled`：服务启动时是否自动连接；新建记录保存后立即生效，
     运行中改开关要用下面的 `do_action`（`stop` / `restart`）
   - `onebot_token`：OneBot 客户端连接时使用的 Bearer token，留空则不校验
   - `webhook` / `commands`：可选，配置后由外部 webhook 直接响应指令，见「指令 webhook」
3. `ws_status` 变为「运行中」后即可连接

### OneBot 连接地址

```
ws://<host>:8090/onebot/v11/<botId>/ws
```

`botId` 是 `qq_bots` 记录 id（后台列表里可以看到）。

### HTTP API

除正向 WebSocket 外，也提供 HTTP action 接口，与 WS 共用同一套实现（发消息、撤回、查询等
全部 action 都能走 HTTP 调用）：

```
GET  http://<host>:8090/onebot/v11/<botId>/<action>?key=value
POST http://<host>:8090/onebot/v11/<botId>/<action>     # JSON / urlencoded / query 均可
```

机器人由 URL 里的 `botId` 指定；`qq_bots.onebot_token` 非空时才校验 token，
留空则免校验。状态码：

| 状态码 | 含义 |
| --- | --- |
| 200 | 请求已处理，成功与否看响应体 `retcode` |
| 400 | 缺少 `botId` / `action`，或 params 解析失败 |
| 401 | 机器人配了 token，但请求未提供或不匹配 |
| 404 | 机器人不存在，或 action 不存在（不支持的 action 返回 `retcode=1404`） |
| 503 | 仅 WebSocket：机器人尚未就绪（QQ 网关还没连上） |

```bash
curl 'http://127.0.0.1:8090/onebot/v11/<botId>/get_status'
# {"status":"ok","retcode":0,"data":{"good":true,"online":true}}

curl -X POST http://127.0.0.1:8090/onebot/v11/<botId>/send_group_msg \
  -d '{"group_id":10000000005,"message":[{"type":"text","data":{"text":"hi"}}]}'

# query / urlencoded 传参会被自动做类型还原（字符串 "10000000005" -> 数字）
curl -X POST http://127.0.0.1:8090/onebot/v11/<botId>/send_group_msg \
  --data-urlencode "group_id=10000000005" --data-urlencode "message=hi"
```

> 没有实现 OneBot 11 规范里的根路径形式 `POST /{action}`。PocketBase 的根路由会把任意
> 深度路径的首段当成路径参数，挂上 `/{action}` 会吞掉所有未匹配请求、把正常的 404 变成
> 401/1404，代价大于收益。客户端把 base URL 配到 `.../onebot/v11/<botId>` 即可。

注意 ZeroBot 的 HTTP driver 是**纯 HTTP 模式**：`NewHTTPClient(url, token, callerURL, callerToken)`
中 `callerURL` 是 action 请求地址（即上面的接口），`url` 是 ZeroBot 自己监听的地址，
用于**接收服务端上报的事件**（可选 `X-Signature: sha1=<hmac-sha1>` 校验）。
本项目目前只提供 action 接口，**尚未实现事件 HTTP 上报**，所以 ZeroBot 的 HTTP driver
只能完成握手与发消息，收不到事件；需要接收事件请继续用 WebSocket driver。

### ZeroBot 接入

```go
zero.RunAndBlock(&zero.Config{
    CommandPrefix: "/",
    Driver: []zero.Driver{
        driver.NewWebSocketClient("ws://127.0.0.1:8090/onebot/v11/<botId>/ws", "<onebot_token>"),
    },
}, nil)
```

完整示例见 `examples/zerobot`（独立 module）：

```bash
ONEBOT_WS=ws://127.0.0.1:8090/onebot/v11/<botId>/ws \
ONEBOT_TOKEN=<onebot_token> go -C examples/zerobot run .
```

示例也支持走 HTTP（`ONEBOT_MODE=http`，对应 ZeroBot 的 HTTP driver），发消息直接打到
HTTP action 接口：

```bash
ONEBOT_MODE=http \
ONEBOT_HTTP_API=http://127.0.0.1:8090/onebot/v11/<botId> \
ONEBOT_HTTP_LISTEN=127.0.0.1:8092 \
ONEBOT_TOKEN=<onebot_token> go -C examples/zerobot run .
```

- `ONEBOT_HTTP_API` 是 action 地址（即上面 HTTP API 那节），`send_*` 都可用
- `ONEBOT_HTTP_LISTEN` 是示例自己监听、准备接收上报事件的地址；本服务不主动上报事件，
  HTTP 模式只能发、收不到消息，事件仍建议走 WebSocket

### 冒烟测试（不依赖 ZeroBot）

```bash
go run ./cmd/obtest -url ws://127.0.0.1:8090/onebot/v11/<botId>/ws -token <onebot_token>
```

## 指令 webhook

在 `qq_bots` 里配置：

- `webhook`：外部服务地址，留空则不启用
- `commands`：指令名数组，如 `["ping","help"]`

消息去掉 `@` 标记后形如 `/ping args`，且 `ping` 在 `commands` 里时触发。
群聊只在 `@` 机器人时触发，避免全量消息模式下抢答普通聊天；私聊直接触发。
指令名大小写敏感，`/pingx` 不会命中 `ping`。

服务端会 POST 如下 JSON：

```json
{
  "bot_id": "<qq_bots 记录 id>",
  "time": 1765617600,
  "scene": "group",
  "sub_type": "normal",
  "self_id": 10000000001,
  "user_id": 10000000002,
  "group_id": 10000000003,
  "user_openid": "<QQ 用户 openid>",
  "group_openid": "<QQ 群 openid>",
  "message_id": "<QQ 原始 msg_id>",
  "message": "/ping hello",
  "command": "ping",
  "args": "hello",
  "sender": { "user_id": 10000000002, "nickname": "小明", "role": "member" },
  "raw": { "id": "...", "content": "/ping hello" }
}
```

- **返回 200**：响应体按 OneBot 消息解析（段数组 / 单段 / CQ 码字符串 / 纯文本），
  服务端直接用它做被动回复。该入站消息与回复都**不写入 `onebot_events` / `onebot_outbox`**，
  也不会推给 OneBot 客户端，适合不想污染聊天记录的轻量指令。
- **非 200 / 请求失败 / 回复发送失败**：消息按普通消息写入 `onebot_events` 并广播给
  OneBot 客户端，同时以 error 级别写入 PocketBase `_logs`，可在后台日志中排查。

响应体示例（段数组）：

```json
[
  { "type": "text", "data": { "text": "pong" } }
]
```

## 构建与部署

```bash
make build     # 本地静态编译到 ./go-onebots（版本号取自 git describe）
make docker    # 构建镜像 shynome/go-onebots:<版本>
make push      # 推送镜像
```

容器运行：

```bash
docker run -d --name onebots \
  -p 8090:8090 \
  -v /opt/onebots/pb_data:/app/pb_data \
  shynome/go-onebots:<版本>
```

`/app/pb_data` 是 PocketBase 数据目录（数据库、上传文件、S3 等全部设置都在这里），
必须挂载出来，否则重建容器会丢失全部配置。首次启动后访问 `/_/` 创建管理员。

## 使用真实群号 / QQ 号

QQ 官方 API 只给 openid，不提供群号和 QQ 号，所以需要手工填一次：

1. 让机器人先收到该群或该用户的消息，后台 `onebot_id_map` 里会出现对应记录
   （`kind=group` 是群，`kind=user` 是用户）
2. 在记录的 `qq_number` 字段填上真实群号（群）或 QQ 号（用户）并保存
3. 之后**收发统一用真实号码**：
   - `send_group_msg` / `send_private_msg` 直接传真实号码
   - 事件里的 `group_id` / `user_id`、`get_group_list` 返回的也是真实号码

未填写时一切照旧（用映射 id）。填写后映射 id 仍可作为发送参数，便于平滑过渡。

> 历史事件里的 `group_id` 不会回溯修改，仍为绑定前的映射 id。

## @全体 备用端

QQ 官方 API 的 `@全体成员` 有两个硬限制：机器人必须是群管理员，且同群每天只能发 1 次。
超限时官方接口返回 `40034142`，整条消息发送失败。

为此提供一个备用通道：主端（官方 API）被拒时，先去掉 `at` 段把图文正常发出，
再由备用 OneBot 实现补发一条只含 `@全体` 的消息。

配置：

1. 后台新建 `onebot_at_fallback` 记录，填 `base_url`（如 `http://10.0.0.2:5701`）
   和 `access_token`（可空），`name` 随便写个便于识别的备注
2. 到 `onebot_id_map` 的**群记录**上，把 `at_fallback` 选中刚才那条记录
3. 该群必须已填 `qq_number`，否则不会触发备用端

> **重要前提：备用端必须屏蔽目标群的群消息接收。**
>
> 备用端接收群消息和发送消息之间会争抢同一把内部锁。若它照常接收该群的消息
> （尤其是主端刚发出的带图片的 markdown 消息），随后再发 `@全体` 就会失败，
> 报 `Cannot read properties of null (reading 'flashTransferInfo')`。
>
> 需要在备用端账号侧屏蔽该群的消息接收（例如在 NapCat 里屏蔽该群的群消息），
> 只保留它的发送能力。

备用端发送失败只记 warn 日志，不影响主流程结果，可通过后台 `_logs` 排查
（PocketBase 的日志存在 `pb_data/auxiliary.db` 的 `_logs` 表）。

## 管理动作

在 `qq_bots` 记录的 `do_action` 里选择：

| 值 | 行为 |
| --- | --- |
| `stop` | 断开 QQ 网关，状态置为「手动停止」 |
| `restart` | 重新连接（修改 app_id/secret 后用它生效） |

## 目录结构

```
main.go                  PocketBase 启动入口
bots.go                  机器人生命周期 hook + OneBot 路由挂载
events_cleanup.go        事件表与中转媒体的定时清理
Makefile / Dockerfile    构建与镜像
db/                      表结构常量
db/migrations/           表结构迁移
internal/qqbot/          QQ 官方 SDK（token / 网关 / 心跳 / 发消息 / 管理）
internal/idmap/          openid <-> int64 映射（PocketBase 持久化）
internal/eventlog/       事件日志与未投递查询（离线补发）
internal/outbox/         出站消息队列（先落库再发送，支持崩溃补发）
internal/bot/            机器人运行时（连接、状态、事件分发）
internal/onebot/         OneBot v11 协议层（握手、事件转换、action 分发）
internal/media/          中转媒体（下载 / 转存 / 按最近使用时间清理）
internal/storage/        S3 兼容存储封装（中转媒体用）
internal/atall/          @全体 备用端调用（只发一条 @全体）
cmd/obtest/              OneBot 冒烟测试客户端
examples/zerobot/        ZeroBot 示例（独立 module）
```

设计细节见 [design.md](./design.md)。
