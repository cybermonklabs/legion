package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const listedOwner = "ses_root_architect"

// listedEvent is a Dispatch event of writeChild as Dispatch writes it: its actor, with Dispatch's proven mark, and the
// parent and linked pull requests its payload shows.
func listedEvent(t *testing.T, seq int64, typ, kind, actor, parent string, links []string, changed ...string) json.RawMessage {
	t.Helper()
	linked := make([]map[string]string, 0, len(links))
	for _, url := range links {
		linked = append(linked, map[string]string{"url": url})
	}
	raw, err := json.Marshal(map[string]any{"id": seq, "issue_key": writeChild, "seq": seq, "type": typ, "notify": true,
		"actor":   map[string]any{"kind": kind, "id": actor, "proven": true},
		"payload": map[string]any{"key": writeChild, "status": record.DoneStatus, "title": writeChild, "parent": parent, "external_links": linked, "changed": changed}})
	if err != nil {
		t.Fatalf("encode event %d of %s: %v", seq, writeChild, err)
	}
	return raw
}

func ownersDoneEvent(seq int64, proven bool) json.RawMessage {
	raw, err := json.Marshal(map[string]any{"id": seq, "issue_key": writeChild, "seq": seq, "type": "issue.closed", "notify": true,
		"actor":   map[string]any{"kind": "session", "id": listedOwner, "proven": proven},
		"payload": map[string]any{"key": writeChild, "status": record.DoneStatus, "title": writeChild, "parent": writeRoot, "external_links": []any{}, "changed": []string{"status", "closed_at"}}})
	if err != nil {
		panic(err)
	}
	return raw
}

func recordListedArchitect(t *testing.T, w *workflowRuntime, tree, issue, session string) {
	t.Helper()
	project, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatalf("project token: %v", err)
	}
	token, err := claim.NewToken(project, issue, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("the architect claim token of %s: %v", issue, err)
	}
	if _, err := w.pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $4, 'architect', 1, $5, '', 'working', 0, 0, 0, 0)`, string(token), project, tree, issue, session); err != nil {
		t.Fatalf("record the architect claim of %s: %v", issue, err)
	}
}

func TestABootListingsDoneByTheOwningArchitectsSessionClosesAWaitingChildOnlyWhenDispatchProvedTheSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		proven bool
	}{
		{name: "a session Dispatch marks unproven is set back"},
		{name: "control: a session Dispatch proved closes it", proven: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _, _ := writeBoard(t, noIdentity, "", record.DoneStatus, 2, []json.RawMessage{ownersDoneEvent(2, tc.proven)}, nil)
			recordListedArchitect(t, w, writeRoot, writeRoot, listedOwner)
			if before := readIssue(t, w.pool, writeChild); before == nil || !record.OnNextChange(*before) {
				t.Fatalf("premise: %s before the listing = %+v, want it waiting on its next change", writeChild, before)
			}

			if err := w.reconcile(context.Background()); err != nil {
				t.Fatalf("reconcile the listing's done: %v", err)
			}

			got := readIssue(t, w.pool, writeChild)
			if tc.proven {
				if got.Phase != phase.Done || got.Status != record.DoneStatus || got.NextChange != 0 {
					t.Fatalf("%s after the listing's done by its owning architect's proven session = phase %s, status %s, change %d; want done with no change open",
						writeChild, got.Phase, got.Status, got.NextChange)
				}
				return
			}
			if got.Phase != phase.Planning || got.Status != "in_progress" || got.NextChange != 2 {
				t.Fatalf("%s after the listing's done by an unproven session = phase %s, status %s, change %d; want it kept planning at in_progress on change 2",
					writeChild, got.Phase, got.Status, got.NextChange)
			}
			setBack := record.ReassertStatusWrite("in_progress", record.DoneStatus, 2)
			if writes := writeReasserts(t, w.pool); !slices.Contains(writes, setBack) {
				t.Fatalf("the re-assert rows of %s = %+v, want the set-back %+v among them", writeChild, writes, setBack)
			}
		})
	}
}

// At boot the links of an issue are taken after the listing is reconciled. The owning architect's done the listing
// reads is judged with the pull requests its own event links, as intake judges that event: one the record has not
// read yet holds the close.
func TestABootListingsDoneByTheOwningArchitectIsHeldByAPullRequestItsEventLinksThatTheRecordHasNotRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		links []string
	}{
		{name: "a pull request the done's event links, which the record has not read, holds it", links: []string{"https://github.com/acme/widgets/pull/92"}},
		{name: "control: a done whose event links no pull request closes it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			done := listedEvent(t, 2, "issue.closed", "session", listedOwner, writeRoot, tc.links, "status", "closed_at")
			decoded, _, err := intake.DecodeDispatchEvent("CAPTURE", writeChild, done)
			if fact, ok := decoded.(intake.DispatchIssue); err != nil || !ok || !fact.LinksKnown || len(fact.Links) != len(tc.links) || fact.ActorSession != listedOwner {
				t.Fatalf("premise: the done event decodes as %+v, %v; want %d linked pull requests and the writer %s", decoded, err, len(tc.links), listedOwner)
			}
			w, _, _ := writeBoard(t, noIdentity, "", record.DoneStatus, 2, []json.RawMessage{done}, nil)
			recordListedArchitect(t, w, writeRoot, writeRoot, listedOwner)
			if before := readIssue(t, w.pool, writeChild); before == nil || before.Phase != phase.Planning || !record.OnNextChange(*before) {
				t.Fatalf("premise: %s before the listing = %+v, want it planning on its next change", writeChild, before)
			}

			if err := w.reconcile(context.Background()); err != nil {
				t.Fatalf("reconcile the listing's done: %v", err)
			}

			got := readIssue(t, w.pool, writeChild)
			if len(tc.links) == 0 {
				if got.Phase != phase.Done || got.NextChange != 0 {
					t.Fatalf("%s after the listing's done by its owning architect, whose event links nothing = phase %s, change %d; want done with no change open",
						writeChild, got.Phase, got.NextChange)
				}
				return
			}
			if got.Phase != phase.Planning || got.NextChange != 2 {
				t.Fatalf("%s after the listing's done while its event links %v, which the record has not read = phase %s, status %s, change %d; want it kept planning on change 2",
					writeChild, tc.links, got.Phase, got.Status, got.NextChange)
			}
		})
	}
}

// The listing shows an issue's newest parent, and the status write it reads can be an earlier event. The owning
// architect's done is judged under the parent its own event gave the issue, as intake judges that event.
func TestABootListingJudgesTheOwningArchitectsDoneUnderTheParentOfItsOwnEvent(t *testing.T) {
	t.Parallel()
	const subArchitect = "CAPTURE-872"
	const session = "ses_sub_architect"
	for _, tc := range []struct {
		name, doneParent string
		closes           bool
	}{
		{name: "a done that moved it out from under its architect, which a later edit moved back, is set back", doneParent: writeRoot},
		{name: "control: a done that kept it under its architect closes it", doneParent: subArchitect, closes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			done := listedEvent(t, 2, "issue.closed", "session", session, tc.doneParent, nil, "status", "closed_at", "parent")
			later := listedEvent(t, 3, "issue.updated", "user", "a-person", subArchitect, nil, "parent")
			for i, raw := range []json.RawMessage{done, later} {
				decoded, _, err := intake.DecodeDispatchEvent("CAPTURE", writeChild, raw)
				fact, ok := decoded.(intake.DispatchIssue)
				if err != nil || !ok || i == 0 && (fact.Parent != tc.doneParent || !fact.SessionProven || !fact.StatusChanged) ||
					i == 1 && (fact.Parent != subArchitect || fact.StatusChanged) {
					t.Fatalf("premise: event %d decodes as %+v, %v", i, decoded, err)
				}
			}
			w, client, _ := writeBoard(t, noIdentity, "", record.DoneStatus, 3, []json.RawMessage{done, later}, nil)
			rootParent, childParent := writeRoot, subArchitect
			putOutboxIssue(t, w.pool, w.records, record.Issue{Key: subArchitect, Tree: writeRoot, Project: "CAPTURE", Title: subArchitect, Parent: &rootParent,
				Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "BA", LastDispatchSeq: 1,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
			child := readIssue(t, w.pool, writeChild)
			child.Parent = &childParent
			putOutboxIssue(t, w.pool, w.records, *child)
			client.listed[1].Parent = &childParent
			client.listed = append(client.listed, dispatch.IssueSummary{Key: subArchitect, Parent: &rootParent, ResolvedRepo: "acme/widgets", Title: subArchitect,
				Status: "in_progress", Rank: "BA", LastSeq: 1})
			recordListedArchitect(t, w, writeRoot, subArchitect, session)
			if before := readIssue(t, w.pool, writeChild); before.Parent == nil || *before.Parent != subArchitect || before.Phase != phase.Planning || !record.OnNextChange(*before) {
				t.Fatalf("premise: %s before the listing = %+v, want it under %s, planning on its next change", writeChild, before, subArchitect)
			}

			if err := w.reconcile(context.Background()); err != nil {
				t.Fatalf("reconcile the listing's done: %v", err)
			}

			got := readIssue(t, w.pool, writeChild)
			if tc.closes {
				if got.Phase != phase.Done {
					t.Fatalf("%s after the done of %s's architect that kept it under %s = phase %s; want done", writeChild, subArchitect, subArchitect, got.Phase)
				}
				return
			}
			if got.Phase != phase.Planning || got.NextChange != 2 {
				t.Fatalf("%s after the done of %s's architect that moved it under %s = phase %s, status %s, change %d; want it kept planning on change 2",
					writeChild, subArchitect, tc.doneParent, got.Phase, got.Status, got.NextChange)
			}
		})
	}
}

// seedChildsPullRequest records a pull request of writeChild on acme/widgets, as an earlier daemon left it: its row, whether
// the record links it, and whether it ended while the child worked on another repository.
func seedChildsPullRequest(t *testing.T, w *workflowRuntime, number int, state record.PullRequestState, linked, endedWhileLeft bool) string {
	t.Helper()
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: writeChild, Repo: "acme/widgets", Number: number,
			Branch: fmt.Sprintf("feature/%d", number), Base: "main", HeadSHA: fmt.Sprintf("head-%d", number), State: state, Failing: []string{}}); err != nil {
			return err
		}
		if linked {
			if err := records.ReplacePullRequestLinks(ctx, tx, writeChild, []record.PullRequestLink{{Issue: writeChild, Repo: "acme/widgets", Number: number}}); err != nil {
				return err
			}
		}
		if endedWhileLeft {
			return records.MarkPullRequestEndedWhileLeft(ctx, tx, "acme/widgets", number)
		}
		return nil
	})
	return fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number)
}

func ownersListedDoneLeaves(t *testing.T, w *workflowRuntime, closes bool, why string) {
	t.Helper()
	if before := readIssue(t, w.pool, writeChild); before == nil || before.Phase != phase.Planning || !record.OnNextChange(*before) {
		t.Fatalf("premise: %s before the listing = %+v, want it planning on its next change", writeChild, before)
	}
	if err := w.reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile the listing's done: %v", err)
	}
	got := readIssue(t, w.pool, writeChild)
	if closes {
		if got.Phase != phase.Done || got.NextChange != 0 {
			t.Fatalf("%s after the listing's done by its owning architect, %s = phase %s, status %s, change %d; want done with no change open",
				writeChild, why, got.Phase, got.Status, got.NextChange)
		}
		return
	}
	if got.Phase != phase.Planning || got.NextChange != 2 {
		t.Fatalf("%s after the listing's done by its owning architect, %s = phase %s, status %s, change %d; want it kept planning on change 2",
			writeChild, why, got.Phase, got.Status, got.NextChange)
	}
}

// Intake takes the links of the done's event before it judges the close, and taking a link again opens a pull request
// of the issue that ended while the issue worked on another repository (linkAdded). So that pull request holds the
// owning architect's done, and a boot listing judges the done as intake does.
func TestABootListingsOwnerDoneIsHeldByAPullRequestItsEventLinksAgainThatEndedWhileTheChildWasLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		endedWhileLeft bool
	}{
		{name: "a closed pull request that ended while the child was left, which the done links again, holds it", endedWhileLeft: true},
		{name: "control: a closed pull request that the done links again, which ended while the child was on its repository, does not hold it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, client, _ := writeBoard(t, noIdentity, "", record.DoneStatus, 2, nil, nil)
			url := seedChildsPullRequest(t, w, 93, record.PullRequestClosed, false, tc.endedWhileLeft)
			client.logs[writeChild] = []json.RawMessage{listedEvent(t, 2, "issue.closed", "session", listedOwner, writeRoot, []string{url}, "status", "closed_at", "external_links")}
			recordListedArchitect(t, w, writeRoot, writeRoot, listedOwner)
			ownersListedDoneLeaves(t, w, !tc.endedWhileLeft, fmt.Sprintf("whose event links %s again (ended while left: %t)", url, tc.endedWhileLeft))
		})
	}
}

// Intake takes the links of the done's event before it judges the close, so a link the done removes no longer holds it.
// A boot listing judges the done on the links of its event too, not on a link the record still mirrors.
func TestABootListingsOwnerDoneIsJudgedWithoutALinkItsEventRemoved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		kept bool
	}{
		{name: "an open pull request whose link the done removed, which the record still mirrors, does not hold it"},
		{name: "control: an open pull request whose link the done keeps holds it", kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, client, _ := writeBoard(t, noIdentity, "", record.DoneStatus, 2, nil, nil)
			url := seedChildsPullRequest(t, w, 94, record.PullRequestOpen, true, false)
			var links []string
			if tc.kept {
				links = []string{url}
			}
			client.logs[writeChild] = []json.RawMessage{listedEvent(t, 2, "issue.closed", "session", listedOwner, writeRoot, links, "status", "closed_at", "external_links")}
			recordListedArchitect(t, w, writeRoot, writeRoot, listedOwner)
			ownersListedDoneLeaves(t, w, !tc.kept, fmt.Sprintf("whose event links %v while the record links %s", links, url))
		})
	}
}

// When the done links a pull request that another issue links, and that issue's row of it stands only for that link,
// intake's takeLinks moves the link and removes the other issue's row (linkRemoved): the pull request is then unread
// and holds the done. A boot listing judges the done after the same move.
func TestABootListingsOwnerDoneIsHeldByAPullRequestWhoseLinkItsEventMovesFromAnotherIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		linked bool
	}{
		{name: "a pull request another issue links, whose link the done moves to the child, holds it", linked: true},
		{name: "control: a pull request of another issue that no issue links stays that issue's and does not hold it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, client, _ := writeBoard(t, noIdentity, "", record.DoneStatus, 2, nil, nil)
			seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: writeRoot, Repo: "acme/widgets", Number: 95,
					Branch: "feature/95", Base: "main", HeadSHA: "head-95", State: record.PullRequestOpen, Failing: []string{}}); err != nil {
					return err
				}
				if !tc.linked {
					return nil
				}
				return records.ReplacePullRequestLinks(ctx, tx, writeRoot, []record.PullRequestLink{{Issue: writeRoot, Repo: "acme/widgets", Number: 95}})
			})
			url := "https://github.com/acme/widgets/pull/95"
			client.logs[writeChild] = []json.RawMessage{listedEvent(t, 2, "issue.closed", "session", listedOwner, writeRoot, []string{url}, "status", "closed_at", "external_links")}
			recordListedArchitect(t, w, writeRoot, writeRoot, listedOwner)
			ownersListedDoneLeaves(t, w, !tc.linked, fmt.Sprintf("whose event links %s, which %s holds (linked by %s: %t)", url, writeRoot, writeRoot, tc.linked))
		})
	}
}
