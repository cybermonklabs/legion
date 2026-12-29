//go:build testhooks

package main

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // each command installs pmdoc's process-wide block schema (openUnmigrated).
func TestDecisionDryRunCommandsLeaveDocumentStorageUnchanged(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	documents := seedDryRunIssue(t, database)
	if _, err := database.Pool.Exec(ctx, `update doc_updates set created_at = now() - interval '1 hour'`); err != nil {
		t.Fatalf("age the documents' rows: %v", err)
	}
	for _, document := range documents {
		var rows int
		if err := database.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = $1`, document).Scan(&rows); err != nil || rows < 2 {
			t.Fatalf("document %s holds %d rows (%v), want more than one", document, rows, err)
		}
	}
	before := storetest.DocumentStorage(t, database)
	run := decisionsStepCommand(t, database)
	for _, command := range []string{"restore-answered-asks", "convert-decisions"} {
		code, stdout, stderr := run(command, "--project", "DRY", "--dry-run")
		touched := command + ": issue=DRY-1 restored=1 moved=1 "
		if code != 0 || !strings.HasPrefix(stdout, touched) || !strings.HasSuffix(stdout, " dry_run=true\n") || strings.Count(stdout, "\n") != 1 {
			t.Fatalf("%s --project DRY --dry-run exited %d and printed %q (stderr %q); want exit 0 and one line, starting %q and ending dry_run=true",
				command, code, stdout, stderr, touched)
		}
		t.Logf("%s --project DRY --dry-run exited 0 and printed %s", command, stdout)
		storetest.RequireDocumentStorageAsStored(t, database, before, command+" --project DRY --dry-run")
	}
}
