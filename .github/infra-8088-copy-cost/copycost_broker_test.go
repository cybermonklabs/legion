package storetest

// TestCopyCost runs with COPYCOST_MODE set, against the server BROKER_TEST_DATABASE_URL names, on
// the broker's template as template() builds it:
//
//	template  build the template and record the server, its settings and the template's size
//	          (template.json);
//	series    a series (copycost_common_test.go) of copies of the template, labelled
//	          broker-<COPYCOST_SERIES>;
//	writers   the writers, in databases copied from the template.

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestCopyCost(t *testing.T) {
	mode := os.Getenv("COPYCOST_MODE")
	if mode == "" {
		t.Skip("COPYCOST_MODE is unset")
	}
	out := os.Getenv("COPYCOST_OUT")
	if out == "" {
		t.Fatal("COPYCOST_OUT is unset")
	}
	raw := serverURL(t)
	began := time.Now()
	name := template(t, raw)
	took := time.Since(began)
	server, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, testdb.DatabaseURL(*server, lockDatabase))
	if err != nil {
		t.Fatalf("connect to the %s database: %v", lockDatabase, err)
	}
	defer admin.Close(ctx)
	switch mode {
	case "template":
		result := copyCostServer(ctx, t, admin, out)
		result["template_info"] = copyCostTemplateInfo(ctx, t, admin, out, name)
		result["template_seconds"] = took.Seconds()
		copyCostReport(t, out, "broker template: template() took "+took.String())
		copyCostWriteJSON(t, filepath.Join(out, "template.json"), result)
	case "series":
		series := os.Getenv("COPYCOST_SERIES")
		if series == "" {
			t.Fatal("COPYCOST_SERIES is unset")
		}
		copyCostSeries(ctx, t, admin, name, "broker-"+series, out, nil)
	case "writers":
		copyCostWriters(ctx, t, admin, server, name, out)
	default:
		t.Fatalf("COPYCOST_MODE=%q is none of template, series and writers", mode)
	}
}
