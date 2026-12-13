package main

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCensusWithoutStoreRefusesBeforeReadingTheDatabase(t *testing.T) {
	t.Parallel()
	for _, url := range []string{"", "not a PostgreSQL URL"} {
		var out, errOut strings.Builder
		code := census(context.Background(), nil, url, &out, &errOut)
		if code != 2 || out.Len() != 0 {
			t.Errorf("census with DATABASE_URL %q = %d, stdout %q; want 2 and no report", url, code, out.String())
		}
		for _, says := range []string{"census was removed", "--store is the graph store census"} {
			if !strings.Contains(errOut.String(), says) {
				t.Errorf("census with DATABASE_URL %q wrote stderr %q; want it to say %q", url, errOut.String(), says)
			}
		}
	}
}

func TestStoreCensusReportsKeywordCountOrItsReadError(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{false, true} {
		name := "keyword table present"
		if missing {
			name = "keyword table missing"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			if missing {
				if _, err := database.Pool.Exec(t.Context(), `alter table public.search_text_versions rename to census_hidden_keyword_versions`); err != nil {
					t.Fatalf("hide the keyword table: %v", err)
				}
			}
			var out, errOut strings.Builder
			code := census(t.Context(), []string{"--store"}, database.Pool.Config().ConnString(), &out, &errOut)
			if missing {
				if code != 2 || out.Len() != 0 {
					t.Fatalf("census with the keyword table missing exited %d, stdout %q; want 2 and no report", code, out.String())
				}
				for _, want := range []string{"census: keyword fill: count the cut first bodies revision 1 proves:", "SQLSTATE 42P01"} {
					if !strings.Contains(errOut.String(), want) {
						t.Errorf("census with the keyword table missing wrote stderr %q; want %q", errOut.String(), want)
					}
				}
				return
			}
			if code != 1 || errOut.Len() != 0 {
				t.Fatalf("census over an empty migrated store exited %d, stderr %q; want 1 for its empty kinds and no read error", code, errOut.String())
			}
			if !strings.Contains(out.String(), "census: store keyword_cut_first_bodies=0 ") {
				t.Errorf("census over an empty migrated store printed no zero keyword count:\n%s", out.String())
			}
		})
	}
}

func TestStoreCensusOmitsKeywordCountWhenStoreAbsent(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name, prepare, reason string
	}{
		{"graph store absent", `drop table graph_nodes cascade`, "graph_nodes does not exist"},
		{"migration unapplied", `delete from schema_migrations`, "is not applied"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			if _, err := database.Pool.Exec(t.Context(), fixture.prepare); err != nil {
				t.Fatalf("prepare %s: %v", fixture.name, err)
			}
			if _, err := database.Pool.Exec(t.Context(), `alter table public.search_text_versions rename to census_hidden_keyword_versions`); err != nil {
				t.Fatalf("hide the keyword table: %v", err)
			}
			var out, errOut strings.Builder
			code := census(t.Context(), []string{"--store"}, database.Pool.Config().ConnString(), &out, &errOut)
			if code != 1 || errOut.Len() != 0 {
				t.Fatalf("census with %s exited %d, stderr %q; want 1 for the absent store and no read error", fixture.name, code, errOut.String())
			}
			for _, want := range []string{"census: store absent (", fixture.reason, "census: store REFUSED ("} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("census with %s printed no %q:\n%s", fixture.name, want, out.String())
				}
			}
			if strings.Contains(out.String(), "keyword_cut_first_bodies=") {
				t.Errorf("census with %s printed a keyword count:\n%s", fixture.name, out.String())
			}
		})
	}
}
