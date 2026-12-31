package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/cipherclient"
)

const (
	doneByChecksBeforeCheck      = "c-before-merge"
	doneByChecksSecondPull       = 42
	doneByChecksSecondHead       = "ae7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f42"
	doneByChecksSecondMerge      = "3e46e00000000000000000000000000000000042"
	doneByChecksPassCommit       = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	doneByChecksSecondPassCommit = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	doneByChecksLateFailCommit   = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
	doneByChecksGadgetsPull      = 51
	doneByChecksGadgetsHead      = "be7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f51"
	doneByChecksGadgetsMerge     = "3e46e00000000000000000000000000000000051"
	doneByChecksSprocketPull     = 61
	doneByChecksSprocketHead     = "ce7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f61"
	doneByChecksSprocketMerge    = "3e46e00000000000000000000000000000000061"
	doneByChecksGearsPull        = 62
	doneByChecksGearsHead        = "de7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f62"
	doneByChecksGearsMerge       = "3e46e00000000000000000000000000000000062"
	doneByChecksPinsPull         = 71
	doneByChecksPinsHead         = "fe7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f71"
	doneByChecksPinsMerge        = "3e46e00000000000000000000000000000000071"
	doneByChecksOpenItems        = "open-items.md"
	doneByChecksOpenItemsCheck   = "c-open-items"
)

const doneByChecksBothChecks = "# Verification\n\n:::check{#" + doneByChecksBeforeCheck +
	` surface="cli" when="before_merge" run="go test ./internal/widgets/"}` + "\nThe widgets pass their tests at the pull request's head.\n:::\n\n" +
	":::check{#" + doneByChecksCheck + ` surface="cli" when="after_merge" run="go test ./internal/widgets/"}` +
	"\nThe widgets report their merge once it reaches main.\n:::\n"

const doneByChecksBeforeOnly = "# Verification\n\n:::check{#" + doneByChecksBeforeCheck +
	` surface="cli" when="before_merge" run="go test ./internal/widgets/"}` + "\nThe gadgets pass their tests at the pull request's head.\n:::\n"

const doneByChecksOpenItemsVerification = "# Verification\n\n:::check{#" + doneByChecksOpenItemsCheck +
	` surface="cli" when="after_merge" run="go test ./internal/widgets/"}` +
	"\nThe open items of this issue name each issue with its merged pull request.\n:::\n"

const (
	doneByChecksOpenItemsBefore = "# Open items\n\n- ACME-7: no merged pull request named\n"
	doneByChecksOpenItemsAfter  = "# Open items\n\n- ACME-7: merged as acme/widgets#7\n"
)

type laterBasisCase struct {
	before         bool
	missingPrimary bool
	fail           bool
}

func thirdSeeded(r *doneByChecksRig, third string) {
	t := r.t
	t.Helper()
	row := r.issueRow(third)
	switch {
	case row.Phase != phase.Reviewing || row.Generation != 1:
		t.Fatalf("%s stands in %s at generation %d after the boot, want reviewing at 1", third, row.Phase, row.Generation)
	case len(row.CloseWait) != 0 || row.CloseWaitSince != nil || row.ClosedOnChecksAt != nil || row.Merge.Merged() ||
		row.NextChange != 0 || row.NextChanges != 0 || row.MergerCompletionOwed || row.StandingToldAt != nil || row.TreeGeneration != row.Generation:
		t.Fatalf("%s's columns of this release after the boot are %+v, want each at its default", third, row)
	case r.runsTogetherOf(third):
		t.Fatalf("%s's stored steps run the tester and the reviewer together after the boot, want the release before's line, whose tester runs before its reviewer", third)
	}
	t.Logf("%s holds the record of the release before: reviewing at generation 1, each column of this release at its default, and no step joined", third)
}

type firstLook struct {
	opened         time.Time
	notices        int
	completion     int
	completionBody string
}

func thirdWaitsForTheFifth(r *doneByChecksRig, third, fifth string) {
	r.t.Helper()
	r.awaitIssue(third, "the fifth issue beneath it", func(issue api.Issue) error {
		if err := inVerifying(issue); err != nil {
			return err
		}
		if !slices.ContainsFunc(issue.CloseWait.Beneath, func(beneath api.CloseWaitIssueView) bool { return beneath.Key == fifth }) {
			return fmt.Errorf("its closeWait %+v names no %s beneath it", issue.CloseWait, fifth)
		}
		return nil
	})
}

func (r *doneByChecksRig) mergeStatusShown() {
	t := r.t
	t.Helper()
	var shown string
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, "Dispatch's status of "+r.key+" after its merge", func() bool {
		var err error
		shown, err = r.dispatchStatus(r.key)
		return err == nil && shown != "" && shown != "retro"
	})
	t.Logf("Dispatch shows %s %s after its merge", r.key, shown)
}

func editOpenItems(r *doneByChecksRig, c *stepClaimant) {
	t := r.t
	t.Helper()
	if status, body := r.editDocument(r.key, c, doneByChecksOpenItems, doneByChecksOpenItemsAfter); status != http.StatusCreated {
		t.Fatalf("%s's edit of %s of %s = %d %s, want 201: the issue waits in verifying", c.token, doneByChecksOpenItems, r.key, status, body)
	}
	var versions int
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, "the edit's version of "+doneByChecksOpenItems, func() bool {
		versions = r.documentVersions(r.key, strings.ReplaceAll(doneByChecksOpenItems, ".", "-"))
		return versions == 2
	})
	t.Logf("Dispatch took %s's edit of %s of %s: version %d", c.token, doneByChecksOpenItems, r.key, versions)
}

func closesOnPassOf(r *doneByChecksRig, check, commit string) {
	t := r.t
	t.Helper()
	passed := r.awaitResultFact(r.recordCheck(check, "pass", commit))
	r.awaitCloseReadApplied(r.key, "the pass of "+check, passed, eachPasses(check))
	r.awaitIssue(r.key, "the read after the pass", inPhase(phase.Done))
	r.closeAsAPerson(r.key)
	var status string
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, "Dispatch's status of "+r.key+" done", func() bool {
		var err error
		status, err = r.dispatchStatus(r.key)
		return err == nil && status == record.DoneStatus
	})
	t.Logf("%s closed at the read after the pass of %s: Dispatch shows it %s", r.key, check, status)
}

func openItemsRefused(r *doneByChecksRig, c *stepClaimant) {
	t := r.t
	t.Helper()
	status, body := r.editDocument(r.key, c, doneByChecksOpenItems, doneByChecksOpenItemsAfter+"- ACME-8: merged as acme/widgets#8\n")
	if status != http.StatusConflict || !strings.Contains(string(body), `"ISSUE_CLOSED"`) {
		t.Fatalf("%s's edit of %s of the closed %s = %d %s, want 409 ISSUE_CLOSED", c.token, doneByChecksOpenItems, r.key, status, body)
	}
	t.Logf("the same edit on the closed %s: %d %s", r.key, status, body)
}

func (r *doneByChecksRig) fileChild(c *stepClaimant, title string) string {
	t := r.t
	t.Helper()
	r.awaitHolds(c)
	code, body := r.agent(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": r.cfg.Project, "title": title, "parent": r.key, "actor": map[string]string{"kind": "session", "id": c.session},
	})
	if code != http.StatusCreated {
		t.Fatalf("%s's child of %s = %d %s, want 201", c.token, r.key, code, body)
	}
	var filed struct {
		Key    string `json:"key"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &filed); err != nil || filed.Key == "" {
		t.Fatalf("decode %s's child of %s %s: %v", c.token, r.key, body, err)
	}
	if filed.Status != "backlog" {
		r.sessionStatus(filed.Key, c, "backlog")
	}
	t.Logf("%s filed %s under %s after the boot, in backlog", c.token, filed.Key, r.key)
	return filed.Key
}

func (r *doneByChecksRig) documentVersions(issue, slug string) int {
	r.t.Helper()
	_, numbers, err := r.documentListing(issue, slug)
	if err != nil {
		r.t.Fatalf("read the documents of %s: %v", issue, err)
	}
	return len(numbers)
}

func namesMerge(check, merge string) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		block, held := read.check(check)
		if !held {
			return fmt.Errorf("the read holds no check %s", check)
		}
		if got := mainMergeCommit(block); got != merge {
			return fmt.Errorf("%s's branch basis of main names merge_commit %q, want %s", check, got, merge)
		}
		return nil
	}
}

func passesAt(check, head string) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		block, held := read.check(check)
		if !held {
			return fmt.Errorf("the read holds no check %s", check)
		}
		if subject, named := subjectAt(block.PassStands.Subjects, head); !named || subject.Answer != dispatch.PassStandsYes {
			return fmt.Errorf("%s's subject at %s is %+v (named %t), want a pass there", check, head, subject, named)
		}
		return nil
	}
}

func eachPasses(checks ...string) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		for _, check := range checks {
			if block, held := read.check(check); !held || block.PassStands.Answer != dispatch.PassStandsYes {
				return fmt.Errorf("%s answers %+v, want yes", check, block.PassStands)
			}
		}
		return nil
	}
}

func noResultAtMerge(check, merge string) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		block, held := read.check(check)
		switch {
		case !held || mainMergeCommit(block) != merge:
			return fmt.Errorf("%s's branch basis of main names merge_commit %q, want %s", check, mainMergeCommit(block), merge)
		case block.PassStands.Answer != dispatch.PassStandsNo || block.PassStands.Reason != dispatch.PassStandsReasonNoResult:
			return fmt.Errorf("%s answers %+v, want no for reason no_result: its pass does not hold the second merge", check, block.PassStands)
		}
		return nil
	}
}

func subjectNamed(head string) func(doneByChecksAnswer) error {
	return func(answer doneByChecksAnswer) error {
		if _, named := subjectAt(answer.PassStands.Subjects, head); !named {
			return fmt.Errorf("pass_stands names no subject at %s", head)
		}
		return nil
	}
}

func inPhase(want phase.Phase) func(api.Issue) error {
	return func(issue api.Issue) error {
		if issue.Phase != want {
			return fmt.Errorf("it stands in %s, want %s", issue.Phase, want)
		}
		return nil
	}
}

func inVerifying(issue api.Issue) error {
	if issue.Phase != phase.Verifying || issue.Status != "in_progress" || issue.CloseWait == nil {
		return fmt.Errorf("it stands in %s with status %s and closeWait %+v, want verifying with status in_progress", issue.Phase, issue.Status, issue.CloseWait)
	}
	return nil
}

func productionOf(issue api.Issue) *api.CloseWaitProductionView {
	if issue.CloseWait == nil {
		return nil
	}
	return issue.CloseWait.Production
}

func (r *doneByChecksRig) awaitCloseMessage(issue string) {
	t := r.t
	t.Helper()
	opening := fmt.Sprintf("A person closed %s before the checks of its goal closed it.", issue)
	var why error
	if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
		var queued int
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2`,
			issue, string(record.OutboxKindDispatchMessage)).Scan(&queued); err != nil {
			why = err
			return false
		}
		if queued != 0 {
			why = fmt.Errorf("the outbox still holds %d notice rows of %s", queued, issue)
			return false
		}
		notices, err := r.daemonNotices(issue)
		if err != nil {
			why = err
			return false
		}
		if slices.ContainsFunc(notices, func(body string) bool { return strings.HasPrefix(body, opening) }) {
			return true
		}
		why = fmt.Errorf("Dispatch holds %d notices of the daemon on %s, none of them the close's", len(notices), issue)
		return false
	}) {
		t.Fatalf("the notice of the person's close of %s: %v", issue, why)
	}
	t.Logf("Dispatch holds the notice of the person's close of %s, and the outbox holds no notice row of it", issue)
}

func (r *doneByChecksRig) awaitNoRoleHolders(issue string) {
	t := r.t
	t.Helper()
	began := time.Now()
	var why error
	if !testwait.Holds(stepRecordsWait, 200*time.Millisecond, func() bool {
		var holders []record.RoleHolder
		if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			holders, err = r.records.RoleHolders(ctx, tx, issue)
			return err
		}); err != nil {
			why = err
			return false
		}
		if len(holders) != 0 {
			why = fmt.Errorf("the daemon's record names the role holders %+v of %s", holders, issue)
			return false
		}
		var queued int
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2`,
			issue, string(record.OutboxKindRoleHoldersPublish)).Scan(&queued); err != nil {
			why = err
			return false
		}
		if queued != 0 {
			why = fmt.Errorf("the outbox still holds %d role-holders rows of %s", queued, issue)
			return false
		}
		var held struct {
			Holders []dispatch.RoleHolder `json:"holders"`
		}
		if err := r.personRead("/api/v1/issues/"+issue+"/role-holders", &held); err != nil {
			why = err
			return false
		}
		if len(held.Holders) != 0 {
			why = fmt.Errorf("Dispatch names the role holders %+v of %s", held.Holders, issue)
			return false
		}
		return true
	}) {
		t.Fatalf("the role holders of %s after a person's done: %v", issue, why)
	}
	t.Logf("Dispatch names no role holder of %s, and the daemon publishes none, %s after the wait began", issue, time.Since(began).Round(time.Millisecond))
}

func (r *doneByChecksRig) forgetMerge(issue string) map[record.DesignStep]record.DesignGate {
	t := r.t
	t.Helper()
	var gates map[record.DesignStep]record.DesignGate
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update issues set merge_number = null, merge_head = null, merge_sha = null, merge_base = null,
			merge_repo = null, merged_at = null where key = $1`, issue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from pull_requests where issue = $1`, issue); err != nil {
			return err
		}
		var err error
		gates, err = record.NewStore().GatesOf(ctx, tx, issue)
		return err
	}); err != nil {
		t.Fatalf("take the merge snapshot and the pull request of %s out of the store: %v", issue, err)
	}
	history := r.mergeHistoryOf(issue)
	evidence := history.Evidence
	if history.Class != record.MergeHistoryAnswered || evidence.Snapshot || evidence.MergedRow || evidence.PullRequest != nil || !evidence.MergeOnlyCheck ||
		evidence.Merge.Number != doneByChecksPull || evidence.Merge.SHA != doneByChecksMergeCommit {
		t.Fatalf("%s's merge history with no snapshot and no pull request is %s from %+v, want ANSWERED by its production check of #%d alone",
			issue, history.Class, evidence, doneByChecksPull)
	}
	if spec, held := gates[record.DesignStepSpec]; !held || spec.ApprovedVersion == nil {
		t.Fatalf("%s's gates after its close are %+v, want its spec gate approved", issue, gates)
	}
	t.Logf("%s holds no merge snapshot and no pull request: its merge history is %s by its production check of #%d at %s, and its spec gate stands at %+v",
		issue, history.Class, evidence.Merge.Number, evidence.Merge.SHA, gates[record.DesignStepSpec])
	return gates
}

func (r *doneByChecksRig) mergeHistoryOf(issue string) record.MergeHistoryRow {
	r.t.Helper()
	var history record.MergeHistoryRow
	if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		history, err = record.NewStore().MergeHistoryOf(ctx, tx, issue)
		return err
	}); err != nil {
		r.t.Fatalf("read the merge history of %s: %v", issue, err)
	}
	return history
}

func (r *doneByChecksRig) gatesOf(issue string) map[record.DesignStep]record.DesignGate {
	r.t.Helper()
	var gates map[record.DesignStep]record.DesignGate
	if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		gates, err = record.NewStore().GatesOf(ctx, tx, issue)
		return err
	}); err != nil {
		r.t.Fatalf("read the gates of %s: %v", issue, err)
	}
	return gates
}

func (r *doneByChecksRig) openRequest(issue string) (record.Defect, bool) {
	r.t.Helper()
	var open []record.Defect
	if err := store.TransactWith(context.Background(), r.st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		open, err = r.records.OpenDefects(ctx, tx, issue)
		return err
	}); err != nil {
		r.t.Fatalf("read the open reasons of %s: %v", issue, err)
	}
	for _, defect := range open {
		if defect.Kind == record.DefectKindRequest {
			return defect, true
		}
	}
	return record.Defect{}, false
}

func (r *doneByChecksRig) controllerRequest(issue string) int {
	t := r.t
	t.Helper()
	session := r.controllerSession
	r.dispatch.stop()
	r.dispatch.env = append(r.dispatch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+r.cfg.Project)
	r.dispatch.start()
	broker := sharedScratchBroker()
	identity := broker.withDaemonIdentity(nil)
	cfg := config.Config{Project: r.cfg.Project, DispatchURL: r.dispatch.base, DispatchTokenBroker: true}
	transport, err := settledDispatch(t.Context(), cfg, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the test's controller publisher: %v", err)
	}
	daemon := daemonDispatchClient(cfg, transport, "")
	binding, err := daemon.PutProjectController(t.Context(), r.cfg.Project, dispatch.ProjectControllerPublication{
		StatusSession: &session, Revision: 1,
	})
	if err != nil || binding.StatusSession == nil || *binding.StatusSession != session {
		t.Fatalf("publish the controller status binding: %+v, %v", binding, err)
	}
	if code, posted := r.agent(http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body":  "Reopened after an early close: the widgets report no merge on main. The early-close table of this project records it.",
		"actor": map[string]string{"kind": "session", "id": session},
	}); code != http.StatusCreated {
		t.Fatalf("the controller's comment on %s = %d %s, want 201", issue, code, posted)
	}
	reading := scratchIssueOf(t, r.dispatch.base, issue)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := broker.mint(session, r.cfg.Project, false, keyThumbprint(t, key))
	client := &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	_, from := r.standIn.requestsSince(0)
	status, body := dispatchAnswerWithClient(t, client, r.dispatch.base, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"status": "todo", "expected_sequence": reading.LastSeq}, func(request *http.Request) {
			request.Header.Set("Authorization", "DPoP "+token)
		})
	var written scratchIssue
	if err := json.Unmarshal(body, &written); err != nil || status != http.StatusOK || written.Status != "todo" || written.LastSeq <= reading.LastSeq {
		t.Fatalf("the controller's Dispatch todo on %s = %d %s (%v), want todo after %d", issue, status, body, err, reading.LastSeq)
	}
	r.awaitApplied("the controller's Dispatch todo", issue, func(event doneByChecksEvent) bool {
		return event.Seq == written.LastSeq && event.Type == "issue.updated"
	})
	return from
}

func requestTaken(r *doneByChecksRig, issue string, gates map[record.DesignStep]record.DesignGate, sent int) {
	t := r.t
	t.Helper()
	r.awaitIssue(issue, "the controller's request", func(got api.Issue) error {
		if got.Generation < 2 {
			return fmt.Errorf("it stands in %s at generation %d, want the request's generation 2", got.Phase, got.Generation)
		}
		return nil
	})
	row := r.issueRow(issue)
	if row.Merge.Number != doneByChecksPull || row.Merge.SHA != doneByChecksMergeCommit || row.Merge.Repo != liveRepo {
		t.Fatalf("the request on %s saved no snapshot of its merge: its row names %+v, want #%d at %s of %s, which its production check's row knows",
			issue, row.Merge, doneByChecksPull, doneByChecksMergeCommit, liveRepo)
	}
	if spec, kept := r.gatesOf(issue)[record.DesignStepSpec], gates[record.DesignStepSpec]; spec.ArtifactID != kept.ArtifactID ||
		spec.ApprovedVersion == nil || *spec.ApprovedVersion != *kept.ApprovedVersion {
		t.Fatalf("the request on %s cleared its gate: its spec gate is %+v, want %+v as it stood", issue, spec, kept)
	}
	if history := r.mergeHistoryOf(issue); history.Class != record.MergeHistoryAnswered || !history.Evidence.Snapshot {
		t.Fatalf("%s's merge history after the request is %s from %+v, want ANSWERED by its saved snapshot", issue, history.Class, history.Evidence)
	}
	after, _ := r.standIn.requestsSince(sent)
	if candidate := slices.IndexFunc(after, func(request string) bool {
		return strings.HasPrefix(request, "daemon GET /repos/"+liveRepo+"/commits/") && strings.HasSuffix(request, "/pulls")
	}); candidate >= 0 {
		t.Fatalf("the daemon read a candidate of %s's merge after the request (%s), want none: an ANSWERED history reads no candidate", issue, after[candidate])
	}
	if row.Generation != 2 || row.NextChange != 2 || row.NextChanges != 1 {
		t.Fatalf("%s after the request stands at generation %d with next change %d of %d started, want generation 2, its first next change",
			issue, row.Generation, row.NextChange, row.NextChanges)
	}
	if request, held := r.openRequest(issue); !held || request.Role != claim.RoleController || request.CarriedBy != 2 {
		t.Fatalf("%s's open request after the controller's todo is %+v (held %t), want the controller's, carried by generation 2", issue, request, held)
	}
	t.Logf("the request on %s saved #%d at %s as its snapshot, read no candidate, kept its gate, and started generation 2 in %s",
		issue, row.Merge.Number, row.Merge.SHA, row.Phase)
}

func changeStarted(r *doneByChecksRig, issue string, sent int) {
	t := r.t
	t.Helper()
	planner := r.worker(claim.RolePlanner)
	if task := r.taskOf(planner); strings.Contains(task.Message, "working-copy --branch ") {
		t.Fatalf("the first task of %s offers branch preparation: %q", planner.token, task.Message)
	}
	after, _ := r.standIn.requestsSince(sent)
	read := fmt.Sprintf("daemon GET /repos/%s/pulls/%d", liveRepo, doneByChecksPull)
	if row := r.issueRow(issue); !slices.Contains(after, read) || row.NextChangeStart.Head != stepRecordsHead || row.NextChangeStart.Number != doneByChecksPull {
		t.Fatalf("%s's next-change start at the planner's first task is %+v after %v, want #%d's head %s from %s",
			issue, row.NextChangeStart, after, doneByChecksPull, stepRecordsHead, read)
	}
	planner.endTurn()
	t.Logf("the change of %s started: %s confirmed the previous head, and the planner got no branch preparation", issue, read)
}

func endedOnTheOwnersWithdrawal(r *doneByChecksRig, issue string) {
	t := r.t
	t.Helper()
	request, held := r.openRequest(issue)
	if !held {
		t.Fatalf("%s holds no open request to withdraw", issue)
	}
	architect := r.worker(claim.RoleArchitect)
	if lastLaunch(t, r.rt, architect.token).BootToken != architect.bootToken {
		r.relaunched(architect)
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/defects/withdraw", api.DefectWithdrawRequest{GrantID: architect.grant(), Issue: issue,
		Defect: strconv.FormatInt(request.ID, 10), Reason: "The widgets report their merge on main: the check after the merge passes there."}, false)
	var withdrawn api.DefectWithdrawResponse
	if status != http.StatusOK || json.Unmarshal(body, &withdrawn) != nil || withdrawn.State != "withdrawn" {
		t.Fatalf("the owner's withdrawal of request %d of %s = %d %s, want 200 withdrawn", request.ID, issue, status, body)
	}
	r.awaitIssue(issue, "the request's withdrawal", func(got api.Issue) error {
		if err := inVerifying(got); err != nil {
			return err
		}
		if got.Generation != 2 {
			return fmt.Errorf("it stands at generation %d, want the change's 2", got.Generation)
		}
		return nil
	})
	if ended := r.storedWait(issue).Ended; ended == nil || ended.Generation != 2 || ended.PullRequest != 0 {
		t.Fatalf("%s's stored wait after the withdrawal names the end %+v, want change 2 ended with no pull request", issue, ended)
	}
}

func closesOnTheNewAssessment(r *doneByChecksRig, issue string, first record.ProductionCheck) {
	t := r.t
	t.Helper()
	passed := r.awaitResultFact(r.record("pass", r.standIn.commitOnMain(doneByChecksLaterCommit)))
	r.awaitCloseRead(issue, "the pass of the check after the merge", passed, func(read doneByChecksRead) error {
		if block, held := read.check(doneByChecksCheck); !held || block.PassStands.Answer != dispatch.PassStandsYes {
			return fmt.Errorf("%s answers %+v, want yes", doneByChecksCheck, block.PassStands)
		}
		return nil
	})
	r.awaitIssue(issue, "each check passing before the new production check's pass", func(got api.Issue) error {
		if got.Phase == phase.Done {
			return fmt.Errorf("it closed at generation %d before its new production check's pass", got.Generation)
		}
		if production := productionOf(got); got.Phase != phase.Verifying || production == nil || production.State != record.ProductionOpen || production.Generation != 2 {
			return fmt.Errorf("it stands in %s with its production term %+v, want verifying with generation 2's check open", got.Phase, production)
		}
		return nil
	})
	if check := readProductionCheck(t, r.st.Pool(), r.records, issue); !check.Open() || check.Generation != 2 || check.MergeSHA != doneByChecksMergeCommit ||
		check.OpenedAt.Equal(first.OpenedAt) {
		t.Fatalf("%s's production check after the change's end is %+v, want generation 2's own open at %s in place of generation 1's", issue, check, doneByChecksMergeCommit)
	}
	tester := r.worker(claim.RoleTester)
	opened, lookID, _ := r.lookOf(tester, 1, stepRecordsWait)
	reported := r.reportLook(tester, opened, 1, lookID, "pass", nil)
	tester.endTurn()
	r.awaitCloseReadApplied(issue, "the new production check's pass", reported, passesAt(doneByChecksBeforeCheck, stepRecordsHead))
	r.awaitIssue(issue, "the new production check's pass", inPhase(phase.Done))
	if row := r.issueRow(issue); row.ClosedOnChecksAt == nil {
		t.Fatalf("%s closed with no closed_on_checks_at", issue)
	}
}

func (g *doneByChecksGitHub) prepareRepairBranch(branch string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	base := g.refs["main"]
	g.refs[branch] = base
	return base
}
