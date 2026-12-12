package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/migrations"
	"github.com/shynome/err0"
	"github.com/shynome/err0/try"
	"github.com/shynome/go-onebots/db"
)

// onebot_id_map 增加 union_openid: QQ 的跨应用关联标识
// 只有特殊应用绑定后消息里才会带, 单独存一列便于后台按它检索
// 不参与 openid -> num 映射, 避免标识漂移影响已有用户 id
func init() {
	migrations.Register(func(app core.App) (err error) {
		defer err0.Then(&err, nil, nil)

		col := try.To1(app.FindCollectionByNameOrId(db.TableIDMap))
		if col.Fields.GetByName("union_openid") == nil {
			col.Fields.Add(&core.TextField{
				Name: "union_openid", Id: ID("union_openid"),
				Help: "QQ union_openid, 跨应用关联标识, 仅特殊应用返回",
			})
			try.To(app.Save(col))
		}

		col = try.To1(app.FindCollectionByNameOrId(db.TableIDMap))
		col.AddIndex("idx_idmap_union_openid", false, "bot,union_openid", "")
		try.To(app.Save(col))

		// 新字段默认追加在末尾, 按可读顺序重排
		try.To(reorderFields(app, db.TableIDMap, []string{
			"id", "bot", "kind", "name", "openid", "union_openid", "num", "qq_number", "at_fallback", "extra",
		}))

		return nil
	}, func(app core.App) error {
		return ErrNoRollback
	})
}
