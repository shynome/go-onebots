package idmap

import (
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tests"
	"github.com/shynome/go-onebots/db"
	_ "github.com/shynome/go-onebots/db/migrations"
)

func TestSetUnionOpenID(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	col, err := app.FindCollectionByNameOrId(db.TableQQBots)
	if err != nil {
		t.Fatal(err)
	}
	bot := core.NewRecord(col)
	bot.Set("name", "test")
	bot.Set("app_id", "1")
	bot.Set("app_secret", "secret")
	if err := app.Save(bot); err != nil {
		t.Fatal(err)
	}

	m := New(app, bot.Id)
	num, err := m.Num(KindUser, "openid-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetUnionOpenID(KindUser, "openid-1", "union-1"); err != nil {
		t.Fatal(err)
	}

	recs, err := app.FindRecordsByFilter(db.TableIDMap,
		"bot = {:bot} && union_openid = {:union}",
		"", 0, 0, dbx.Params{"bot": bot.Id, "union": "union-1"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("期望按 union_openid 查到 1 条, 实际 %d 条", len(recs))
	}
	if int64(recs[0].GetFloat("num")) != num || recs[0].GetString("openid") != "openid-1" {
		t.Fatalf("查到的映射不对: %+v", recs[0])
	}

	// 空值不能把已有 union_openid 冲掉
	if err := m.SetUnionOpenID(KindUser, "openid-1", ""); err != nil {
		t.Fatal(err)
	}
	rec, err := app.FindRecordById(db.TableIDMap, recs[0].Id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.GetString("union_openid") != "union-1" {
		t.Fatalf("空值覆盖了已有 union_openid: %q", rec.GetString("union_openid"))
	}
}
