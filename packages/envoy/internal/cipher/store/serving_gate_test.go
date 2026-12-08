package store

import (
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestServingVersionCheckRequiresTheEmbeddedSubset(t *testing.T) {
	incompatible := errors.New("version 2 records incompatible applied text")
	for _, tc := range []struct {
		name  string
		check pgmigrate.VersionCheck
		want  string
	}{
		{name: "compatible", check: pgmigrate.VersionCheck{Recorded: 2, Matching: 2}},
		{name: "additional versions", check: pgmigrate.VersionCheck{Recorded: 3, Matching: 2, NoFile: []int{3}}},
		{name: "nameless", check: pgmigrate.VersionCheck{Recorded: 2, Backfills: []pgmigrate.Fix{{Version: 1}}}},
		{name: "accepted replacement", check: pgmigrate.VersionCheck{Recorded: 2, Replaced: []pgmigrate.Recorded{{Version: 1}}}},
		{name: "missing numbered id", check: pgmigrate.VersionCheck{Pending: []string{"0002_first.up.sql", "0010_later.up.sql"}}, want: "missing required migration 2 (0002_first.up.sql)"},
		{name: "missing timestamp id", check: pgmigrate.VersionCheck{Pending: []string{"20261201000000_index.up.sql"}}, want: "missing required migration 20261201000000 (20261201000000_index.up.sql)"},
		{name: "incompatible", check: pgmigrate.VersionCheck{Recorded: 2, Refusals: []error{incompatible}}, want: incompatible.Error()},
		{name: "pending precedes incompatibility", check: pgmigrate.VersionCheck{Pending: []string{"0001_first.up.sql"}, Refusals: []error{incompatible}}, want: "missing required migration 1 (0001_first.up.sql)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckServingVersions(&tc.check)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("compatible embedded subset: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("serving decision = %v, want %q", err, tc.want)
			}
			if len(tc.check.Pending) != 0 {
				if !strings.Contains(err.Error(), "envoy-broker migrate") || errors.Is(err, incompatible) {
					t.Fatalf("pending diagnosis must instruct explicit migration before reporting incompatibility: %v", err)
				}
			} else if !errors.Is(err, incompatible) {
				t.Fatalf("serving decision lost its migration refusal: %v", err)
			}
		})
	}
}

// checkServingSet uses the same read-only classification and serving predicate as
// the embedded path, with an explicit fixture set rather than a production switch.
func checkServingSet(t *testing.T, s *Store, set fs.FS) error {
	t.Helper()
	migrations, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	check, err := pgmigrate.CheckVersions(ctx, conn.Conn(), migrations, versionTable)
	if err != nil {
		return err
	}
	return CheckServingVersions(check)
}
