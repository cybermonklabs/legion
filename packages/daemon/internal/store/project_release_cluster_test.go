package store

import (
	"reflect"
	"testing"
	"time"
)

func TestAReleaseRecordsTheClusterItRanIn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	at := func() time.Time { return time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC) }
	first, _, err := st.StartProjectReleaseIn(ctx, "LEGION", "crd-a/legion", at, time.Minute)
	if err != nil || first.Cluster != "crd-a/legion" {
		t.Fatalf("the release started in crd-a/legion = %+v, %v; want it to name that cluster", first, err)
	}
	second, _, err := st.StartProjectRelease(ctx, "LEGION", at, time.Minute)
	if err != nil || second.Cluster != "" {
		t.Fatalf("the release started with no cluster = %+v, %v; want it to name none", second, err)
	}
	if read, found, err := st.ReadProjectRelease(ctx, "legion"); err != nil || !found || read.ID != second.ID || read.Cluster != "" {
		t.Fatalf("the newest release reads %+v (found %t, %v), want release %d with no cluster", read, found, err, second.ID)
	}
	if got := rowsAsText(t, st, `select coalesce(cluster, 'null') from project_releases order by id`); !reflect.DeepEqual(got,
		[]string{"crd-a/legion", "null"}) {
		t.Fatalf("the recorded clusters = %q, want crd-a/legion and a null where the daemon read none", got)
	}
}
