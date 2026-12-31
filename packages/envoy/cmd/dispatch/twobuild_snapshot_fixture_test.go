//go:build dispatchsnapshotfixture

package main

import (
	"os"
	"os/exec"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBuildTwoBuildSnapshot(t *testing.T) {
	dump := os.Getenv("DISPATCH_TEST_TWOBUILD_DUMP")
	if dump == "" {
		t.Fatal("the two-build snapshot builder needs a database dump path")
	}
	build := openPreviousBuild(t)
	database := laneDatabaseAfter(t, build, twoBuildCurrentBeside(t, build))
	requireEarlierBuildFirst(t, database, build.commit)
	ctx := testwait.Context(t)
	config := database.Pool.Config()
	dsn := config.ConnString()
	if os.Getenv(twoBuildSnapshotEnv) == "1" {
		changed, err := database.Pool.Exec(ctx, `update projects set name = name || ' (changed in restore)' where key = (select min(key) from projects)`)
		if err != nil || changed.RowsAffected() != 1 {
			t.Fatalf("change one restored project: %v", err)
		}
	}
	command := exec.CommandContext(ctx, "pg_dump", "--restrict-key=twobuild", "--file="+dump, dsn)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("dump the two-build template database: %v\n%s", err, output)
	}
	if os.Getenv(twoBuildSnapshotEnv) == "1" {
		return
	}
	testwait.Returns(t, "close the original template clone", database.Pool.Close)
	if err := storetest.WaitForNoClientSessions(t, dsn); err != nil {
		t.Fatalf("wait for the original template clone to close: %v", err)
	}
	admin, err := pgx.Connect(ctx, os.Getenv(storetest.DatabaseURLEnv))
	if err != nil {
		t.Fatalf("open the template builder's admin connection: %v", err)
	}
	defer admin.Close(ctx)
	name := pgx.Identifier{twoBuildSnapshotName}.Sanitize()
	source := pgx.Identifier{config.ConnConfig.Database}.Sanitize()
	if _, err := admin.Exec(ctx, "create database "+name+" template "+source+" strategy file_copy allow_connections false"); err != nil {
		t.Fatalf("copy the original two-build database into the snapshot: %v", err)
	}
}
