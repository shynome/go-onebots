package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/migrations"
	"github.com/shynome/err0"
	"github.com/shynome/err0/try"
	"github.com/shynome/go-onebots/db"
)

// 事件表补历史查询索引
// get_group_msg_history / get_friend_msg_history / get_group_member_list
// 都按 bot + group_id|user_id + seq 过滤, 否则事件量上来后要全表扫描
func init() {
	migrations.Register(func(app core.App) (err error) {
		defer err0.Then(&err, nil, nil)

		events := try.To1(app.FindCollectionByNameOrId(db.TableEvents))
		events.AddIndex("idx_events_group_history", false, "bot,group_id,seq", "")
		events.AddIndex("idx_events_user_history", false, "bot,user_id,seq", "")
		try.To(app.Save(events))

		return nil
	}, func(app core.App) error {
		return ErrNoRollback
	})
}
