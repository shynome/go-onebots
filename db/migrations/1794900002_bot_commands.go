package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/migrations"
	"github.com/shynome/err0"
	"github.com/shynome/err0/try"
	"github.com/shynome/go-onebots/db"
)

// qq_bots 增加指令 webhook 配置
// webhook 为空时不启用; commands 是允许触发的指令名数组, 如 ["ping","help"]
func init() {
	migrations.Register(func(app core.App) (err error) {
		defer err0.Then(&err, nil, nil)

		bots := try.To1(app.FindCollectionByNameOrId(db.TableQQBots))
		bots.Fields.Add(
			&core.URLField{
				Name: "webhook", Id: ID("webhook"), System: true,
				Required: false,
				Help:     "指令 webhook 地址, 留空则不启用",
			},
			&core.JSONField{
				Name: "commands", Id: ID("commands"), System: true,
				Required: false, MaxSize: 65536,
				Help: `允许触发的指令名, 如 ["ping","help"], 匹配 /ping 与 /help`,
			},
		)
		try.To(app.Save(bots))

		return nil
	}, func(app core.App) error {
		return ErrNoRollback
	})
}
