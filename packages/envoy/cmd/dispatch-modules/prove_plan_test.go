package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func TestAPackageBelowANestedInternalIsNoTargetOfTheProof(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		dir, parent string
		barred      bool
	}{
		{dir: tables.EnvoyTree + "/internal/dispatch/store/internal/sqlclass", parent: tables.EnvoyTree + "/internal/dispatch/store", barred: true},
		{dir: tables.EnvoyTree + "/internal/dispatch/store/internal/sqlclass/internal/x", parent: tables.EnvoyTree + "/internal/dispatch/store/internal/sqlclass", barred: true},
		{dir: tables.EnvoyTree + "/internal/dispatch/api"},
		{dir: tables.EnvoyTree + "/internal/dispatch/internal/shared"},
		{dir: tables.EnvoyTree + "/dispatchwire/events"},
	} {
		parent, barred := internalTo(tc.dir)
		if parent != tc.parent || barred != tc.barred {
			t.Errorf("internalTo(%q) = %q, %v; want %q, %v", tc.dir, parent, barred, tc.parent, tc.barred)
		}
	}
}
