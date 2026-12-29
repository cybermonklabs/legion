package api

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/testwait"
)

const issueOpenNotifyChannel = "dispatch_issue_open_changed"

// TestAnIssueChangeHasOneSignalAfterItsCommit: each transaction that closes or reopens an issue
// sends one signal that names it, once that transaction has committed: a close, which writes
// closed_at twice, a reopen, and a reopen that takes the closed issues above it along. The trigger
// on issues.closed_at is the oracle: it names, once for each transaction, each issue whose
// closed_at changed. A write of done to a closed issue moves its closed_at and changes no
// admission, so the trigger names the issue again and no signal does. A close whose commit Postgres
// refuses sends nothing. The writes run in a subtest because the end of its server flushes the room
// bus: after it the recorder holds every signal.
func TestAnIssueChangeHasOneSignalAfterItsCommit(t *testing.T) {
	t.Parallel()
	rooms := docstest.NewSignalRecorder()
	names, want := map[string]string{}, map[string]int{}
	if !t.Run("the writes", func(t *testing.T) {
		handler, database, deps := newTestServer(t, testServerOptions{
			documentClock: clocktest.Held(), parentStatusRuleProjects: []string{ruleProject}, rooms: rooms,
		})
		createTestProject(t, handler, ruleProject)
		rig := ruleRig{handler: handler, database: database, deps: deps}
		notices := listenDocChannels(t, database)
		if _, err := notices.conn.Exec(testwait.Context(t), "listen "+issueOpenNotifyChannel); err != nil {
			t.Fatalf("listen %s: %v", issueOpenNotifyChannel, err)
		}
		file := func(title, status, parent string, signals int) string {
			key := rig.file(t, title, status, parent)
			names[key] = title
			if signals > 0 {
				want[key] = signals
			}
			return key
		}

		file("closed", "done", "", 1)
		setIssueStatus(t, handler, file("closed and reopened", "done", "", 2), "backlog")
		again := file("closed twice", "done", "", 1)
		setIssueStatus(t, handler, again, "done")

		upper := file("closed upper", "in_progress", file("open top", "in_progress", "", 0), 2)
		lower := file("closed lower", "in_progress", upper, 2)
		leaf := file("closed leaf", "done", lower, 2)
		setIssueStatus(t, handler, lower, "done")
		setIssueStatus(t, handler, upper, "done")
		setIssueStatus(t, handler, leaf, "backlog")

		refused := file("refused at its commit", "in_progress", "", 0)
		seedExec(t, database, "the refusal of a close at its commit", `
			create function refuse_close() returns trigger language plpgsql as $$
			begin
				if new.issue_key = '`+refused+`' then
					raise exception 'the test refuses this close at its commit';
				end if;
				return new;
			end $$;
			create constraint trigger refuse_close after insert on events
				deferrable initially deferred for each row execute function refuse_close();
		`)
		if response := rig.send(t, patchOf(refused, map[string]any{"status": "done"})); response.Code < http.StatusInternalServerError {
			t.Fatalf("the close refused at its commit answered %d %s, want a server error", response.Code, response.Body.String())
		}
		rig.requireIssue(t, refused, "in_progress", "")

		noticed := map[string]int{}
		for _, notice := range notices.collect(t) {
			if notice.channel == issueOpenNotifyChannel {
				noticed[notice.payload]++
			}
		}
		if noticed[again] != 2 {
			t.Fatalf("the trigger named the issue closed twice %d times, want 2", noticed[again])
		}
		noticed[again] = want[again]
		if !maps.Equal(noticed, want) {
			t.Fatalf("the trigger named %v, want %v; the issues are %v", noticed, want, names)
		}
	}) {
		return
	}

	signalled := map[string]int{}
	for _, signal := range rooms.Signals() {
		if signal.Change == roombus.ChangeIssue {
			signalled[signal.Issue]++
		}
	}
	if !maps.Equal(signalled, want) {
		t.Errorf("the bus named %v, want %v; the issues are %v", signalled, want, names)
	}
}

// TestACommittedRemovalOrRetirementHasOneSignal: a transaction that no document ledger knows sends
// its signal once its route has committed it. A removal that Postgres refuses at its commit and a
// conversion's dry run send nothing.
func TestACommittedRemovalOrRetirementHasOneSignal(t *testing.T) {
	t.Parallel()
	rooms := docstest.NewSignalRecorder()
	want := map[string][]roombus.Change{}
	removals := t.Run("removals", func(t *testing.T) {
		handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun, rooms: rooms})
		issue := createInteractionIssue(t, handler, "TEST", "Removed documents", "# Spec\n")
		removed := emptyDocument(t, handler, issue.Key, "Draft notes")
		refused := emptyDocument(t, handler, issue.Key, "Refused notes")
		seedExec(t, database, "the refusal of the second removal at its commit", `
			create function refuse_removal() returns trigger language plpgsql as $$
			begin
				if new.type = 'artifact.removed' and strpos(new.payload::text, '`+refused.ID+`') > 0 then
					raise exception 'the test refuses this removal at its commit';
				end if;
				return new;
			end $$;
			create constraint trigger refuse_removal after insert on events
				deferrable initially deferred for each row execute function refuse_removal();
		`)
		removedDocument(t, handler, removed.ID)
		if response := removeDocument(t, handler, refused.ID); response.Code < http.StatusInternalServerError {
			t.Fatalf("the removal refused at its commit answered %d %s, want a server error", response.Code, response.Body.String())
		}
		want[removed.ID] = []roombus.Change{roombus.ChangeRemoved}
	})
	retirement := t.Run("a retirement", func(t *testing.T) {
		rig := newPremortemRigOn(t, testServerOptions{rooms: rooms})
		awaitSettledDocuments(t, rig.database)
		for _, dryRun := range []bool{true, false} {
			response := dispatchRequest(t, rig.handler, http.MethodPost,
				"/api/v1/issues/"+rig.issue+"/artifacts/"+rig.slug+"/premortem-convert",
				map[string]any{"prevented_by": rig.premortemMap(), "dry_run": dryRun}, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("the conversion with dry_run %t: status=%d body=%s", dryRun, response.Code, response.Body.String())
			}
		}
		want[rig.documentID] = []roombus.Change{roombus.ChangeRetired}
	})
	if !removals || !retirement {
		return
	}

	got := map[string][]roombus.Change{}
	for _, signal := range rooms.Signals() {
		if signal.Change == roombus.ChangeRemoved || signal.Change == roombus.ChangeRetired {
			got[signal.Room] = append(got[signal.Room], signal.Change)
		}
	}
	if !maps.EqualFunc(got, want, slices.Equal[[]roombus.Change]) {
		t.Errorf("the bus carried the removals and retirements %v, want %v", got, want)
	}
}
