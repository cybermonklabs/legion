package sessionpath

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestOnlyAPositivelyStoredLegacyPathIsExcludedFromAProjectCut(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	for _, row := range []struct {
		session string
		path    Path
	}{{"legacy", Legacy}, {"native", Native}} {
		admitted, refused, err := s.Admit(t.Context(), offered, Login{Session: row.session, Holder: owner, Told: Told{Path: row.path}, Programs: both})
		if err != nil || refused != nil || admitted.Path != row.path {
			t.Fatalf("admit %s: %+v, %+v, %v", row.session, admitted, refused, err)
		}
	}
	tx, err := s.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	paths, err := s.ReadLegacy(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0].Session != "legacy" || paths[0].ID == "" {
		t.Fatalf("positive-old-path: got %+v, want the stored legacy link alone", paths)
	}
	exec(t, s, `update session_paths set path = 'native', link = 'new-link' where session = 'legacy'`)
	again, err := s.ReadLegacy(t.Context(), tx)
	if err != nil || !reflect.DeepEqual(again, paths) {
		t.Fatalf("snapshot-old-path: got %+v, %v; want %+v from the original snapshot", again, err, paths)
	}
}
