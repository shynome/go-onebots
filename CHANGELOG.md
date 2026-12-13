# Changelog

## [0.7.1] - 2026-12-13

### 修复

- **入站媒体收到即转存**：QQ 下发的附件链接带 `rkey`，实测约 2 小时失效
  （`-5503007 download url has expired` / 文件被清理时 `-5503042 file has expired`）
  - 图片 / 语音 / 视频 / 文件统一转存进 `onebot_media`，事件段变成
    `{"file":"<文件名>","url":"media://<记录id>"}`
  - 推给客户端与离线补发队列的是现签链接；`onebot_events` 只留引用，
    `get_msg` / 历史查询时重新签发，不再随 QQ 链接过期
  - 来源按内容 sha256 去重（QQ 链接里的 `rkey` 每次都会变，不能用 URL 做 key）
  - 流式下载到临时文件（大视频不进内存），单条消息总预算 120 秒、多附件并发 4 路
  - 下载前用 QQ 声明的文件大小预判，超过 100MB 直接跳过、不浪费流量
  - 未配 S3、下载失败、超限时保留 QQ 原链接继续投递
- **`onebot_media.file` 单文件上限显式设为 100MB**：FileField 不设 `MaxSize` 时
  PocketBase 默认只允许 5MB，超过的媒体（视频等）此前根本存不进去；
  代码侧常量统一为 `db.MediaMaxSize`
- `broadcast` 拆分落库版本与投递版本：落库存 `media://` 引用，投递用现签链接；
  `resolveMediaRefs` 同时处理放在 `file`（出站）与 `url`（入站）上的引用

## [0.7.0] - 2026-12-13

### 新增

- **指令 webhook**：`qq_bots` 增加 `webhook` / `commands` 字段，外部服务可直接响应固定指令
  - 消息形如 `/cmd args` 且 `cmd` 在 `commands` 中时 POST 到 `webhook`
  - 返回 200 时用响应体（OneBot 消息）直接被动回复，不写 `onebot_events` / `onebot_outbox`，
    也不推给 OneBot 客户端
  - 非 200 / 请求失败 / 回复发送失败时，消息按普通消息记录并广播，错误写入 `_logs`
  - 群聊只在 @ 机器人时触发，私聊直接触发

## [0.6.3] - 2026-12-13

### 修复

- **S3 用内网 endpoint 时，对外链接改用公网域名签名**：预签名会把 host 签进去，
  内网 endpoint（如阿里云 `oss-cn-*-internal.aliyuncs.com`）签出的链接 QQ 拉不到。
  现在签名时自动去掉域名里的 `-internal`，上传/列举仍走内网 endpoint
- 中转媒体自检改用内网 endpoint 单独签一次，避免服务器访问不到公网域名时误报发送失败

## [0.6.2] - 2026-12-13

### 变更

- **中转媒体在写发送队列前落库，数据库里不再保留 base64 副本**：
  `onebot_outbox.segments` / `onebot_events.event` 只存 `media://<记录id>`，
  发送与查历史时按 id 现取新的预签名链接，文件在存储里只有 `onebot_media` 一份
  - 图片与 `record` / `video` / `file` 一视同仁；公网 URL 仍直接透传，不转存
  - 非图片媒体也按「kind + 来源」去重，同一视频/文件重复发送不会重复存
  - `get_msg` / 群历史 / 私聊历史返回的历史消息会自动换成可访问链接
  - 历史消息里的图片段按 OneBot 规范填 `url`：`file` 给文件名、`url` 给新签发的预签名链接，
    客户端不再需要从 `file` 里取 URL；历史段原样回发时自动回退到 `url` 取数据
  - 媒体解析失败时发送接口直接报错，不再先落一条 `failed` 的出站记录

## [0.6.1] - 2026-12-12

### 新增

- `set_friend_remark` / `set_group_remark`：非标准扩展（与 NapCat / go-cqhttp 同名），把备注写进 `onebot_id_map.extra.remark`，`remark` 传空串表示清除
- `get_friend_list` / `get_stranger_info` 返回 `remark`：本实现的本地备注，QQ 官方没有对应数据，不回写 QQ

## [0.6.0] - 2026-12-12

### 新增

- `get_friend_msg_history`：私聊消息历史，与群历史对称（按 time 升序，`count` 默认 20 / 上限 100）
- `get_friend_list` / `get_group_member_list` 改为从缓存生成：
  - 好友列表取 `onebot_id_map` 中收到过 `FRIEND_ADD` 或私聊过的用户
  - 群成员列表取事件日志里在该群发过言的成员，资料来自 `onebot_id_map.extra`
- `onebot_events` 增加 `(bot, group_id, seq)` / `(bot, user_id, seq)` 索引，历史与成员查询不再全表扫描
- `onebot_id_map` 增加 `union_openid` 列并建索引：消息作者带该字段时落库，便于跨应用关联检索，不参与 id 映射

## [0.5.5] - 2026-11-28

### 新增

- `get_group_info` 附带机器人群内状态：`bot_role`（`owner` / `admin` / `member`）、`allow_proactive_msg`、`recv_msg_setting`
  - 无缓存或 `no_cache=true` 时调用 QQ `GET /v2/groups/{group_openid}/bot_state`，结果缓存进 `onebot_id_map.extra`
  - 该接口仅对白名单机器人开放，查不到时只记 debug 日志，字段留空

## [0.5.4] - 2026-11-28

### 新增

- **恢复被动回复**：发送时带 OneBot `reply` 段，服务端取该入站事件的 `msg_id` 作为
  QQ 被动回复凭证（5 分钟内有效），同时保留 `message_reference` 引用展示。
  主动消息被 QQ 拒绝（`40034105 主动消息失败, 无权限`）时，插件用 `reply` 段即可改为被动回复。
  `onebot_outbox` 新增 `passive_id` 列，重试/崩溃补发时复用。

## [0.5.3] - 2026-11-27

### 修复

- **网关重连按官方错误码分流**：`4009`（连接过期）保留会话并走 resume；
  只有 `4006`（无效 session）/ `4007`（seq 错误）才清 session 重新 identify
- `4010`–`4014`、`4914` / `4915`（分片 / intent / 版本 / 机器人封禁）视为不可恢复，
  停止重连并记录 Error，不再无限重试

### 变更

- op 7（服务端要求重连）保留 warn 日志，补充 `lived` / `session` / `seq` / `attempt`，
  便于区分正常轮换与异常频繁被踢
- 正常 op 7 立即重连；连接存活不足 1 分钟又被踢时退避 5s，避免打爆网关
- 普通网络错误的重连上限由 1s 调整为 30s（指数退避 + 抖动）
- 新增心跳 ACK 监控：连续 2 个心跳周期收不到 op 11 时主动断开重连；
  心跳写入失败也主动关闭连接，避免读循环永久阻塞

## [0.5.2] - 2026-11-16

### 变更

- **发送默认都走 Markdown**（`msg_type=2`）：纯文本、纯图片、图文混排统一用 markdown，
  多张图在同一条消息里发完，图片顺序按消息段排列
  - 只有语音 / 视频 / 文件（markdown 表达不了）才退回富媒体，一条消息一个媒体
  - 自动拼接的普通文本会做 markdown 转义，显式 `markdown` 段仍原样发送
  - 拼 markdown 发送的消息也写进事件日志，`get_msg` / 群历史不再为空

### 修复

- 单人 `at` 不再误报「仅支持 @全体」：号码映射得到 openid 时正常渲染 `<qqbot-at-user />`
- 网关重连日志不再记录 `time.Duration`，避免 json v2 序列化失败导致 `_logs` 写入报错

### 文档

- README 与实现同步：移除被动回复相关描述，补充群管理 / 单聊开关事件、中转媒体清理、
  `enabled` 与 HTTP 状态码说明；补充 ZeroBot 示例的 `ONEBOT_MODE=http` 用法

## [0.5.1] - 2026-11-16

### 变更

- **网关重连改用 `github.com/avast/retry-go/v5`**：移除手写的退避循环与 `backoffDelay`
  - 无限重试 + 指数退避 + 抖动，单次等待上限 1s（与 libredesk-qqbot 策略一致）
  - 重连日志改在 `OnRetry` 中记录 `attempt`，避免 `time.Duration` 无法被 json v2 序列化
  - ctx 主动取消时不再打印重连日志

## [0.5.0] - 2026-11-15

### 新增

- **互动按钮（内嵌键盘）**：新增 `keyboard` 消息段，把 QQ 的 `keyboard` 字段透传给服务端
  - 带按钮的消息自动改走 markdown（`msg_type=2`），`keyboard` 与 `markdown` 同时下发
  - `data.content` 支持完整键盘对象、按钮行数组（自动包 `content.rows`）、以及 `data.id` 模板键盘
  - `onebot_outbox` 新增 `keyboard` 字段（JSON），崩溃补发时按钮不会丢
  - 与 `record` / `video` / `file` 同发、或没有文本/图片可挂载时按钮被跳过并打 warning
  - 指令按钮（`action.type=2`）点击等同发 `@bot data` 消息，无需额外发事件订阅；
    回调按钮（`action.type=1`）依赖 `INTERACTION` 事件，本次未实现

## [0.4.1] - 2026-11-15

### 变更

- **中转媒体改为按「最近使用时间」清理**：`onebot_media` 新增 `last_used` 字段
  - 新记录写入时打点；markdown 图片命中来源缓存时刷新（1 小时内重复使用不重复写库）
  - 清理条件从 `created` 换成 `last_used`，长期被引用的老图不会因为上传得早被误删
  - 刷新走直接 SQL，只动 `last_used`；`updated` 仍表示「最后修改时间」
  - 升级时旧数据用 `updated` 回填 `last_used`，避免空值被当成超期立刻清理

## [0.4.0] - 2026-11-15

### 新增

- **群管理事件**：机器人进群 / 退群 / 群管理员开关通知
  - `GROUP_ADD_ROBOT` / `GROUP_DEL_ROBOT` → 群记录 `extra.state` = `joined` / `left`
  - `GROUP_MSG_RECEIVE` / `GROUP_MSG_REJECT` → `extra.state` = `notify_on` / `notify_off`
  - 同时记录操作人 `op_member` 与 `state_at`
- **单聊管理事件**：主动消息开关与好友关系
  - `C2C_MSG_RECEIVE` / `C2C_MSG_REJECT` → 用户记录 `extra.proactive` = `on` / `off`
  - `FRIEND_ADD` / `FRIEND_DEL` → `extra.friend` = `on` / `off`
- **群内状态探测**：群消息因无权限发送失败时，后台查一次
  `GET /v2/groups/{group_openid}/bot_state`
  - 记录 `allow_proactive_msg` / `member_role` / `recv_msg_setting`，
    并写入群记录 `extra`，用来区分「主动消息没开」还是其他原因
  - 接口只对白名单机器人开放（否则 `11253`），查不到只记日志，不阻塞发送响应

### 变更

- 未接入的 QQ 事件改为 debug 级别记录（含原始数据），便于排查
  `RESUMED` 显式忽略，不再落到 default 分支

## [0.3.13] - 2026-11-15

### 变更

- **移除被动回复机制**，所有发送一律走主动消息
  - 被动回复会让 QQ 把消息渲染成「回复 @某人」，推送场景不需要这种引用
  - 删除 `replyctx.go`（`replyCtx` / `replyWindow` / `replyMaxSeq`），
    `deliverOnce` 不再设置 `msg_id` / `msg_seq`

### 新增

- **引用回复**：OneBot 的 `reply` 段映射成 QQ 的 `message_reference`
  - 值取入站事件 `message_scene.ext` 里的 `msg_idx`（`REFIDX_...`），
    不是 `message_id`，也不是被动回复的 `msg_id`
  - `onebot_outbox` 新增 `reply_to` 列，入队时算好，重试复用
- **单人 @**：`at` 段（`qq` 非 `all`）渲染成 `<qqbot-at-user id="...">`
  - 群聊的 @用户只支持 markdown 消息，因此含单人 at 时强制走 markdown
  - 只能 @ `onebot_id_map` 里已有记录的用户（即该成员在群里发过言）
- `onebot_events` 新增 `raw` 字段，保存 QQ 下发的原始消息 JSON
  - 原 `event` 存的是转成 OneBot 格式后的事件，`message_scene` 等原始字段会丢
- `onebot_message_map.extra` 一并保存完整的 `message_scene` 与 `msg_idx`

## [0.3.12] - 2026-11-14

### 修复

- 机器人自己发出的消息回流成入站事件时直接跳过，不再重复记入 `onebot_events`、
  不再推给 OneBot 客户端，也不再污染被动回复上下文
  - 现象：发送报 `40034005 回复消息msg_id已过期`，因为 `replyCtx` 里存的是
    机器人自己消息的 `msg_id`，QQ 不认
  - 判定方式是查 `onebot_message_map` 里是否登记过该 `message_id`：
    QQ 的 `author` 没有 bot 标记，群里自己消息的 `member_openid` 与 READY
    拿到的 self openid 也不相同，这两条路都走不通

## [0.3.11] - 2026-11-14

### 变更

- `sendAtAllFallback` 改为继承调用方 `ctx`，不再用 `context.Background()`
- 备用端请求超时由 10 秒改为 1 分钟（与主端 `send_group_msg` 同一条响应链路，
  拖慢的只是这个 action 自己）
- README 新增「@全体 备用端」章节

### 文档

- 补充关键前提：**备用端必须屏蔽目标群的群消息接收**。
  备用端接收群消息与发送消息会争抢同一把内部锁，若它照常接收该群消息
  （尤其是主端刚发出的带图片的 markdown 消息），随后发 `@全体` 会失败，
  报 `Cannot read properties of null (reading 'flashTransferInfo')`

## [0.3.10] - 2026-11-14

### 修复

- `@全体` 备用端只发 `at` 段，不再附带空白文本
  - NapCat 对纯空白文本（`" "`）会报 `Cannot read properties of null
    (reading 'flashTransferInfo')` 导致发送失败；纯 `at` 段实测正常

## [0.3.9] - 2026-11-14

### 变更

- `@全体` 备用端改用 ZeroBot 的 `driver.HTTPCaller` 调用，不再手写 HTTP 与响应解析
  - 成功判定以 `status`（`ok` / `async`）为准，不再拿 `retcode` 当 HTTP 状态码；
    部分实现成功时也返回 `retcode=200`，旧逻辑会误报失败
  - 主模块新增 `github.com/wdvxdr1123/ZeroBot v1.8.2` 依赖

## [0.3.8] - 2026-11-14

### 新增

- `onebot_id_map` 与 `onebot_at_fallback` 增加 `name` 备注字段，便于在后台识别
  是哪个群 / 哪个人 / 哪个备用实例
  - 同时把字段顺序理顺：`name` 紧跟 `kind`，`at_fallback` 移到 `qq_number` 之后，
    备用端表的 `name` 放在最前

## [0.3.7] - 2026-11-14

### 新增

- **`@全体` 备用端**：主端（QQ 官方 API）因机器人无管理员权限或该群当日已达上限
  被拒时，去掉 `at` 段正常发出图文后，再由备用 OneBot 实现补发一条只有 `@全体` 的消息
  - 新表 `onebot_at_fallback`（`base_url` / `access_token`），在 `onebot_id_map`
    的群记录上用 `at_fallback` 字段选用，需该群已填 `qq_number` 才会触发
  - 新增 `internal/atall` 包，只做 `POST /send_group_msg` 这一件事

### 变更

- 日志改用 PocketBase 的 `app.Logger()`，写入 `_logs` 表供后台查看
  - `qqbot.Client` 新增可选 `Config.Logger`，未注入时退回 `slog.Default()`
  - 注意：`Debug` 级别是否落库取决于后台日志级别设置

## [0.3.6] - 2026-11-14

### 新增

- `@全体成员` 被 QQ 拒绝（机器人无管理员权限 / 该群当日已达上限）时，
  自动去掉 `at` 段重新构建消息并重发，不再整条失败

### 变更

- 移除本地「每群每天一次 @全体」冷却，改由 QQ 侧裁决；
  判定是否含 @全体 改为遍历消息段，不再只扫 `content`
  （markdown 消息的 `at` 段在 `segments` 里，原来查不出来）

## [0.3.5] - 2026-11-14

### 修复

- markdown 消息不再丢失 `@全体`：`markdownTextSegments` 保留 `at` 段，
  `markdownFromSegments` 将其渲染为 `<qqbot-at-everyone />`
  - 之前「文本 + 图片 + @全体」走 markdown 分支时，`at` 段被过滤，
    消息发出去群里没有 @ 到任何人

## [0.3.4] - 2026-11-14

### 修复

- PocketBase 后台字段展示顺序整理，按「身份 → 内容 → 媒体 → 状态」排列：
  - `onebot_outbox`：`content` / `markdown` / `segments` 提到 `media_*` 之前
  - `onebot_events`：`event`（大 JSON）移到末尾
  - `onebot_media`：`source` / `width` / `height` 紧跟 `kind`
  - `onebot_id_map`：`qq_number` 紧跟 `num`

### 回退

- 撤回 0.3.3 中「markdown 消息下 `onebot_events.content` 为空」的改动：
  该列恢复存 `raw_message`；纯媒体消息不再清空 `req.Content`，
  文本 + 视频消息的文本部分不再丢失

## [0.3.2] - 2026-11-14

### 修复

- markdown 图片按来源缓存在 `onebot_media`（新增 `source` / `width` / `height`）：
  同一来源只下载/转存一次，**跨消息复用**
  - 公网 URL 用链接本身做 key，本地文件 / base64 用内容 sha256
  - 命中缓存直接复用 URL 与尺寸，发送重试也不会重复下载

## [0.3.1] - 2026-11-14

### 修复

- markdown 模式下普通文本做转义：`*`、`_`、`#`、`[`、`]`、`~`、`|`、`` ` ``、`>`
  以及行首的 `-` / `+` 不再被当成格式渲染（实测 QQ 支持反斜杠转义）；
  显式 markdown 段仍原样发送

## [0.3.0] - 2026-11-14

### 新增

- 文本 + 图片的消息改用 QQ **Markdown 消息**（`msg_type=2`）发送：图片不再被
  强制排在文字前面，顺序完全按消息段排列；一条消息可含多张图，宽高从图片本身读取
  （QQ 要求 markdown 图片必须带尺寸，否则会退化成 `[alt]` 文本）
- 支持显式 markdown 段：`{"type":"markdown","data":{"content":"..."}}`

### 说明

- markdown 文本会按语法渲染，`*`、`_`、`#` 等会被当作格式
- 纯图片、以及含视频/语音/文件的消息仍走富媒体（markdown 不支持这些类型）

## [0.2.11] - 2026-11-14

### 变更

- 中转媒体（本地文件 / `base64://` / 内网 URL）**要求配置 S3**：未配置时直接返回
  `未配置 S3, 不支持发送图片等中转媒体`，不再先报 `not an auth collection record`
  这种难懂的错误（PocketBase 只允许 auth collection 签发文件访问 token）

## [0.2.10] - 2026-11-14

### 修复

- 参数兼容 OneBot 规范的宽松数字：`{"group_id": "123456789"}` 这类字符串形式
  不再报 `cannot unmarshal string into Go struct field ... of type int64`，
  覆盖 send / lookup / history / delete 的全部数字参数

## [0.2.9] - 2026-11-14

### 新增

- `qq_number` 从"仅群号"扩展为"真实号码"，私聊用户也可填写真实 QQ 号：
  - `send_private_msg` 支持传真实 QQ 号
  - 入站单聊事件与出站记录的 `user_id` 使用真实 QQ 号

## [0.2.8] - 2026-11-14

### 变更

- 真实群号改为直接填在 `onebot_id_map` 的群记录上（`qq_number` 字段），
  不再需要复制 openid 到独立的 `onebot_group_bind` 表；旧表已删除，已有数据自动迁移

## [0.2.7] - 2026-11-14

### 新增

- 群号绑定后**收发统一**用真实群号：入站事件、出站记录、`get_group_list`、`get_group_info`
  都返回真实群号；未绑定时维持原映射 id

## [0.2.6] - 2026-11-14

### 新增

- 支持用真实群号发消息：新增 `onebot_group_bind`(bot / qq_number / group_openid)，
  `send_group_msg` 传真实群号时先查绑定表拿 openid；映射 id 仍然可用
  （QQ 官方只给 openid，群号无法自动获取，需管理员手工绑定）

## [0.2.5] - 2026-11-14

### 变更

- 移除根路径形式 `/{action}`：PocketBase 的根路由会把任意深度路径的首段当成路径参数，
  导致所有未匹配请求被吞掉、正常的 404 变成 401/1404。HTTP 接口统一为
  `GET|POST /onebot/v11/{botId}/{action}`

## [0.2.4] - 2026-11-14

### 修复

- 完整路径 `/onebot/v11/{botId}/{action}` 支持 GET（之前只注册了 POST，
  GET 会落到根路径处理器并报 401 `缺少 access_token`）
- 根路径 `/{action}` 只接受单段路径：PocketBase 的根路由会把任意深度路径的首段当成
  路径参数，导致 `/foo/bar/baz` 这类未知路径被当成 action 返回 401/1404，现在返回 404

## [0.2.3] - 2026-11-14

### 新增

- 实现 OneBot v11 标准 HTTP 接口：`GET|POST /{action}`（含尾部斜杠），
  支持 query、urlencoded 表单、JSON 三种传参，字符串参数自动还原为数字/布尔
- 机器人按 `access_token` 反查，标准接口必须提供 token（在 `qq_bots.onebot_token` 配置）
- 状态码遵循规范：401 未提供 token、403 token 不符、404 action 不存在、其余 200

### 修复

- 配了 `onebot_token` 的机器人不再被"唯一启用"兜底命中，必须显式提供 token

## [0.2.2] - 2026-11-14

### 修复

- WebSocket action 改为并发处理：单个慢 action（如内网大文件转存）不再阻塞同一连接上的
  其它请求，单连接并发上限 16，满了背压等待而不丢请求
- 内网媒体下载超时从 30 秒调整为 3 分钟

## [0.2.1] - 2026-11-14

### 新增

- 内网媒体自动转存：URL 指向 `10/8`、`172.16/12`、`192.168/16`、`127/8`、`localhost`、
  `*.local` 或无点主机名时，先由服务端下载并存入 PocketBase，再用预签名 URL 发给 QQ
  （单文件 20MB 上限，30 秒下载超时）

### 变更

- `onebot_media` 删除从未使用的 `size` / `content_type` 字段（文件信息由 PocketBase 存储层管理）

## [0.2.0] - 2026-11-14

### 新增

- OneBot v11 HTTP API：`POST /onebot/v11/{botId}/{action}`，与 WebSocket 共用同一套 action 实现
- 认证支持 `Authorization: Bearer` 与 `?access_token=` 两种写法，WS 与 HTTP 统一校验
- `examples/zerobot` 支持 `ONEBOT_MODE=http` 切换到 HTTP driver

### 说明

- HTTP 通道只提供 action 接口，事件推送仍走 WebSocket。ZeroBot 的 HTTP driver 需要服务端
  主动 POST 事件到其监听地址，本项目暂未实现该上报，故 HTTP driver 只能握手与发消息

## [0.1.0] - 2026-11-14

首个可用版本：把 QQ 官方机器人包装成 OneBot v11 WebSocket 服务端，可直接接入 ZeroBot。

### 功能

- QQ 官方后端：AppID/AppSecret 鉴权、access token 自动刷新、网关 heartbeat / identify / resume
- OneBot v11 正向 WebSocket：握手帧 `{"self_id": <int64>}`、`echo` 原样返回、每个 bot 独立端点
- 消息
  - 私聊（C2C）与群聊（@ 消息 + 全量消息）
  - 真实昵称、群名片、群角色，入站附件（图片 / 语音 / 视频 / 文件）转对应消息段
  - 发送文本与富媒体，自动作为被动回复（msg_id + msg_seq，5 分钟 / 最多 5 条）
  - `@全体成员`：content 写 `<qqbot-at-everyone />`，需机器人为群管理员，每群每天 1 次
- 可靠性
  - 入站事件落库 `onebot_events`，客户端掉线后重连自动补发（30 分钟 / 2000 条）
  - 出站消息先写 `onebot_outbox` 再发送，网络抖动退避重试，进程崩溃后由定时任务补发
  - 网关 session / seq 持久化，重启走 resume 不丢消息
  - 事件表与中转媒体按 PocketBase `Settings → Logs → Max days` 定期清理
- API
  - `get_login_info` / `get_status` / `get_version_info`
  - `send_private_msg` / `send_group_msg` / `send_msg`
  - `get_msg` / `get_group_msg_history` / `delete_msg`
  - `get_stranger_info` / `get_group_member_info` / `get_group_info` / `get_group_list`
  - `get_friend_list` / `get_group_member_list` 返回空数组（官方无对应接口）
- 运维
  - PocketBase 后台管理机器人配置与全部数据表
  - `make build` / `make docker` / `make push`
  - `cmd/obtest` 冒烟测试客户端，`examples/zerobot` ZeroBot 接入示例

### 已知限制

- 单人 `@` 无官方标记格式，出站会跳过并告警
- 群名、群成员列表、成员入群时间、群管操作（禁言 / 踢人 / 改名片）、合并转发均无官方接口
- 图片、视频等媒体需公网可访问，QQ 侧会自行拉取
- 发送属 at-least-once：QQ 已收到但 HTTP 响应超时的情况下，补发可能重复
