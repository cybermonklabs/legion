package storetest

// TestCopyCostDispatch runs with COPYCOST_MODE set, against the server COPYCOST_DISPATCH_URL names,
// on Open's template as findOrMakeOpen builds it. It sets DISPATCH_TEST_DATABASE_URL itself, so the
// run leaves it unset and TestMain (Main) builds no template and takes no slots before the test:
//
//	prebuilt  find or make the template, CHECKPOINT, then a series (copycost_common_test.go) of
//	          copies of it, labelled dispatch-prebuilt-<COPYCOST_SERIES>;
//	fresh     COPYCOST_BUILDS (12) builds for each strategy, the order alternating as a series's: each
//	          drops the template, builds it again and copies it at once, then drops the copy and
//	          pauses COPYCOST_GAP (100ms); labelled dispatch-fresh-<COPYCOST_SERIES>.

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCopyCostDispatch(t *testing.T) {
	mode := os.Getenv("COPYCOST_MODE")
	if mode == "" {
		t.Skip("COPYCOST_MODE is unset")
	}
	out, raw, series := os.Getenv("COPYCOST_OUT"), os.Getenv("COPYCOST_DISPATCH_URL"), os.Getenv("COPYCOST_SERIES")
	if out == "" || raw == "" || series == "" {
		t.Fatal("COPYCOST_OUT, COPYCOST_DISPATCH_URL and COPYCOST_SERIES must be set")
	}
	t.Setenv(DatabaseURLEnv, raw)
	server, err := url.Parse(raw)
	if err != nil {
		t.Fatal("COPYCOST_DISPATCH_URL does not parse")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, testdb.DatabaseURL(*server, "postgres"))
	if err != nil {
		t.Fatalf("connect to the postgres database: %v", err)
	}
	defer admin.Close(ctx)
	end, bounded := testwait.MainGiveUpAt()
	build := func() (string, bool, time.Duration) {
		began := time.Now()
		name, made, _, err := findOrMakeOpen(end, bounded)
		took := time.Since(began)
		if err != nil {
			t.Fatalf("Open's template: %v", err)
		}
		return name, made, took
	}
	switch mode {
	case "prebuilt":
		name, made, took := build()
		copyCostReport(t, out, fmt.Sprintf("dispatch template %s: findOrMakeOpen took %s, made=%t", name, took, made))
		if _, err := admin.Exec(ctx, "checkpoint"); err != nil {
			t.Fatalf("checkpoint: %v", err)
		}
		info := copyCostTemplateInfo(ctx, t, admin, out, name)
		copyCostSeries(ctx, t, admin, name, "dispatch-prebuilt-"+series, out, map[string]any{
			"template_info": info, "made": made, "find_or_make_seconds": took.Seconds(),
		})
	case "fresh":
		builds := copyCostInt(t, "COPYCOST_BUILDS", 12)
		gap := copyCostDuration(t, "COPYCOST_GAP", 100*time.Millisecond)
		name, _, _ := build()
		info := copyCostTemplateInfo(ctx, t, admin, out, name)
		drop := "drop database if exists " + pgx.Identifier{name}.Sanitize() + " with (force)"
		copyCostMeasure(ctx, t, admin, out, "dispatch-fresh-"+series, name, map[string]any{
			"builds_per_strategy": builds, "gap": gap.String(), "template_info": info,
		}, func() []copyCostOp {
			var ops []copyCostOp
			for i := range builds {
				for _, strategy := range copyCostOrder(i) {
					if _, err := admin.Exec(ctx, drop); err != nil {
						t.Fatalf("%s: %v", drop, err)
					}
					op := copyCostOp{Iteration: i, BuildStart: time.Now()}
					built, made, _ := build()
					op.build = time.Since(op.BuildStart)
					if !made || built != name {
						t.Fatalf("findOrMakeOpen answered %s, made=%t, after %s was dropped", built, made, name)
					}
					op.BuildMS = copyCostMS(op.build)
					copyCostCopy(ctx, t, admin, name, strategy, &op)
					ops = append(ops, op)
					time.Sleep(gap)
				}
			}
			return ops
		})
	default:
		t.Fatalf("COPYCOST_MODE=%q is neither prebuilt nor fresh", mode)
	}
}
