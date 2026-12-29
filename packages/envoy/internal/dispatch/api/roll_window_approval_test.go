package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func registerTwoBuilds(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into server_processes (instance, commit, schema_version, schema_creatable, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'the-release-before', $1, $2, now() + interval '1 hour', $5),
		       (gen_random_uuid(), 'this-release', $3, $4, now() + interval '1 hour', $5)
	`, pmdoctest.MarkdownAnswersSchemaVersion, pmdoctest.MarkdownAnswersSchemaCreatable, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol); err != nil {
		t.Fatalf("register a process of each of two builds: %v", err)
	}
}

func whileTheReleaseBeforeServes(t *testing.T, database *store.Store, write func()) {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, commit, schema_version, schema_creatable, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'the-release-before', $1, $2, now() + interval '1 hour', $3) returning instance::text
	`, pmdoctest.MarkdownAnswersSchemaVersion, pmdoctest.MarkdownAnswersSchemaCreatable, store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("register a process of the release before: %v", err)
	}
	write()
	if _, err := database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1::uuid`, instance); err != nil {
		t.Fatalf("remove the release before's process: %v", err)
	}
}

func requireCarriedTo(t *testing.T, handler http.Handler, artifactID string, from, number int, what string) {
	t.Helper()
	read := readApproval(t, handler, artifactID)
	if read.Approval == nil || read.Approval.State != "approved" || read.Approval.LatestVersion != number ||
		read.Approval.Version == nil || *read.Approval.Version != number || read.Approval.By == nil || read.Approval.By.ID != "alice" ||
		read.Approval.CarriesVersion == nil || *read.Approval.CarriesVersion != from {
		t.Fatalf("%s: the spec's approval = %s, want approved by alice at version %d, carrying version %d",
			what, describeApproval(read), number, from)
	}
}

func TestWhileTwoBuildsServeAnAnswerKeepsTheApprovalCurrent(t *testing.T) {
	t.Parallel()
	handler, database, documentService := settlingCarryDocuments(t, time.Hour)
	registerTwoBuilds(t, database)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "TEST", "An answer while two builds serve", reopenDecisionSpec)
	spec := issue.PrimaryArtifactID
	settle := func(what string) {
		t.Helper()
		if err := documentService.SettleIssueDocuments(ctx, issue.Key); err != nil {
			t.Fatalf("settle %s: %v", what, err)
		}
		awaitSettled(t, database, spec)
	}
	settle("the spec")
	awaitIndexedAskBlock(t, handler, spec, "reopen-decision", "Ship it?")
	settle("the spec's block written in step")
	approved := latestVersion(t, database, spec).Number
	reviewDocument(t, handler, spec, "alice", "approved", "")

	answerDecisionBlock(t, handler, requireBlockAsk(t, handler, issue.Key, spec, "reopen-decision"), "alice", []string{"Yes"}, "Now it is.", nil)
	settle("the answered spec")
	answered := latestVersion(t, database, spec).Number
	if _, written := documentTexts(t, handler, spec); answered != approved+1 || !strings.Contains(written, `state="answered" answered_by="alice"`) {
		t.Fatalf("the answered spec is at version %d reading:\n%s\nwant version %d holding the answer the roll window wrote", answered, written, approved+1)
	}
	requireCarriedTo(t, handler, spec, approved, answered, "after the answer")
}

func TestWhileTwoBuildsServeAReopenThatRestoresAnAskKeepsTheApprovalCurrent(t *testing.T) {
	t.Parallel()
	handler, database, documentService := settlingCarryDocuments(t, time.Hour)
	registerTwoBuilds(t, database)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "TEST", "A reopen while two builds serve", reopenDecisionSpec)
	spec := issue.PrimaryArtifactID
	settle := func(what string) {
		t.Helper()
		if err := documentService.SettleIssueDocuments(ctx, issue.Key); err != nil {
			t.Fatalf("settle %s: %v", what, err)
		}
		awaitSettled(t, database, spec)
	}
	settle("the spec")
	awaitIndexedAskBlock(t, handler, spec, "reopen-decision", "Ship it?")
	settle("the spec's block written in step")

	closeArtifactIssue(t, handler, issue.Key)
	settle("the closed issue's spec")
	closed := latestVersion(t, database, spec).Number
	if _, written := documentTexts(t, handler, spec); !strings.Contains(written, `#reopen-decision urgency="med" multiple="false" state="resolved"`) {
		t.Fatalf("the closed issue's spec at version %d reads:\n%s\nwant the withdrawn decision resolved", closed, written)
	}
	if reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if review := reviewDocument(t, handler, spec, "alice", "approved", ""); review.Version != closed {
		t.Fatalf("alice's approval reviews version %d, want %d, the closed issue's version", review.Version, closed)
	}
	settle("the reopened issue's spec")
	reopened := latestVersion(t, database, spec).Number
	if _, written := documentTexts(t, handler, spec); reopened != closed+1 || !strings.Contains(written, `#reopen-decision urgency="med" multiple="false" state="open"`) {
		t.Fatalf("the reopened issue's spec is at version %d reading:\n%s\nwant version %d showing the restored decision open", reopened, written, closed+1)
	}
	requireCarriedTo(t, handler, spec, closed, reopened, "after the reopen")
}
