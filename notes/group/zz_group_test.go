package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestZZTheGroupOverTheBaseline(t *testing.T) {
	ctx := context.Background()
	server, without := os.Getenv("ZZ_SERVER"), os.Getenv("ZZ_WITHOUT")
	head, err := embeddedHead()
	if err != nil {
		t.Fatal(err)
	}
	make := func(files string) string {
		database, err := testdb.CreateScratch(ctx, server, "template0", "zz_group")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { dropScratch(context.Background(), os.Stderr, server, database) })
		if files != "" {
			if _, err := replay(ctx, database.URL(), os.DirFS(files)); err != nil {
				t.Fatalf("over %s: %v", files, err)
			}
		}
		return database.URL()
	}
	migrate := func(url string) {
		opened, err := store.Open(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		defer opened.Pool.Close()
		if err := opened.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	over := make(without)
	c0, _, err := readC0(ctx, over)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("@@ the database of the baseline and the files before the group records %d versions", len(c0.versions))
	migrate(over)
	fresh1, fresh2 := make(""), make("")
	migrate(fresh1)
	migrate(fresh2)
	for _, name := range strings.Fields(os.Getenv("ZZ_GROUP")) {
		for label, url := range map[string]string{"over the baseline": over, "new": fresh1} {
			conn, err := testdb.Connect(ctx, urlFlag, url)
			if err != nil {
				t.Fatal(err)
			}
			var answer string
			err = conn.QueryRow(ctx, `select case when m.applied_at > b.applied_at then 'ran after the baseline' else 'did not run after the baseline' end || case when m.version < b.version then ', its number is lower' else '' end
				|| case when m.version < 20270102052241 then ', and lower than the newest covered file' else '' end
				from schema_migrations m, (select * from schema_migrations where name like '%\_baseline.up.sql' order by version desc limit 1) b where m.name = $1`, name).Scan(&answer)
			_ = conn.Close(ctx)
			if err != nil {
				t.Errorf("@@ %s, %s: %v", name, label, err)
				continue
			}
			t.Logf("@@ %s, %s: %s", name, label, answer)
		}
	}
	o, err := compareUpgrade(ctx, &testLog{t: t}, over, c0, nil, fresh1, fresh2, head.migrations)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("@@ findings between the two databases: %d %s", len(o.findings), findingsOf(o.findings))
	if len(o.findings) > 0 {
		t.Fail()
	}
}
