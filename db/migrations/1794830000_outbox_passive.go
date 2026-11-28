package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/migrations"
	"github.com/shynome/err0"
	"github.com/shynome/err0/try"
	"github.com/shynome/go-onebots/db"
)

// 出站队列支持被动回复:
// 带 reply 段发送时记录入站事件的 msg_id, 发送时映射成 QQ 的 msg_id(5 分钟内有效)
func init() {
	migrations.Register(func(app core.App) (err error) {
		defer err0.Then(&err, nil, nil)

		col := try.To1(app.FindCollectionByNameOrId(db.TableOutbox))
		if col.Fields.GetByName("passive_id") == nil {
			col.Fields.Add(&core.TextField{
				Name: "passive_id", Id: ID("passive_id"), Max: 256,
				Help: "被动回复对应入站事件的 msg_id, 空表示主动消息",
			})
			try.To(app.Save(col))
		}
		return nil
	}, func(app core.App) error {
		return ErrNoRollback
	})
}
