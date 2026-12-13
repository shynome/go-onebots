package migrations

import (
	"fmt"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/migrations"
	"github.com/shynome/err0"
	"github.com/shynome/err0/try"
	"github.com/shynome/go-onebots/db"
)

// onebot_media.file 显式设置单文件上限
// FileField 不设 MaxSize 时 PocketBase 默认只允许 5MB, 超过的媒体(视频等)存不进去
func init() {
	migrations.Register(func(app core.App) (err error) {
		defer err0.Then(&err, nil, nil)

		col := try.To1(app.FindCollectionByNameOrId(db.TableMedia))
		field := col.Fields.GetByName("file")
		if field == nil {
			return fmt.Errorf("onebot_media 缺少 file 字段")
		}
		file, ok := field.(*core.FileField)
		if !ok {
			return fmt.Errorf("onebot_media.file 不是文件字段")
		}
		if file.MaxSize == db.MediaMaxSize {
			return nil
		}
		file.MaxSize = db.MediaMaxSize
		try.To(app.Save(col))

		return nil
	}, func(app core.App) error {
		return ErrNoRollback
	})
}
