package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// noReaderDecline is a decline of rootIssue's pod pod that no path can read, read at at through
// the architect by act, with the two notices the daemon writes for it: the architect's notice and
// the controller's, of kind workspace-no-reader, encoded as the daemon encodes them.
func noReaderDecline(t *testing.T, pod string, at time.Time, act PodReleaseAct) IdleReleaseDecline {
	t.Helper()
	return noReaderDeclineOf(t, rootIssue, pod, at, act)
}

// noReaderDeclineOf is noReaderDecline of issue's pod pod.
func noReaderDeclineOf(t *testing.T, issue, pod string, at time.Time, act PodReleaseAct) IdleReleaseDecline {
	t.Helper()
	reason := fmt.Sprintf("The daemon keeps the pod %s of %s. No path of the pod can read its workspace.", pod, issue)
	architect, err := record.NewOutboxRow(issue, record.Notice{Kind: record.WorkspaceNoReaderNotice, Role: claim.RoleArchitect, Reason: reason}, at)
	if err != nil {
		t.Fatalf("encode the architect's notice: %v", err)
	}
	controller, err := record.NewOutboxRow(issue, record.ControllerNotice{Kind: record.WorkspaceNoReaderNotice, Reason: reason}, at)
	if err != nil {
		t.Fatalf("encode the controller's notice: %v", err)
	}
	return IdleReleaseDecline{At: at, Role: claim.RoleArchitect, Reason: pods.DeclineWorkspaceNoReader, PodUID: pod,
		NoReader: &WorkspaceNoReader{Operation: act,
			Evidence:   []string{"architect: the shim refused workspace-work in a response frame", "launcher: it states no readsWorkspace"},
			Architect:  IdleReleaseRow{Kind: string(architect.Kind), Payload: architect.Payload},
			Controller: IdleReleaseRow{Kind: string(controller.Kind), Payload: controller.Payload}}}
}

// noReaderNotices is each queued row of rootIssue whose notice is of kind workspace-no-reader, as
// "<outbox kind> <role or ->", in the order the rows were queued.
func noReaderNotices(t *testing.T, st *Store) []string {
	t.Helper()
	return rowsAsText(t, st, `select kind || ' ' || coalesce(payload->>'role', '-') from outbox
		where issue = $1 and payload->>'kind' = 'workspace-no-reader' order by id`, rootIssue)
}

// releaseRecordsOf is rootIssue's records of its pods that no path could read, read as the routes
// read them.
func releaseRecordsOf(t *testing.T, st *Store) WorkspaceReleaseRecords {
	t.Helper()
	records, err := st.WorkspaceReleaseRecords(context.Background(), "legion", rootIssue)
	if err != nil {
		t.Fatalf("read the records of %s: %v", rootIssue, err)
	}
	return records
}

// observedPods is the pod of each observation of records, in the order the read answers them.
func observedPods(records WorkspaceReleaseRecords) []string {
	var observed []string
	for _, o := range records.Observations {
		observed = append(observed, o.PodUID)
	}
	return observed
}

// A read of an issue's pod that no path can read writes its observation with the two notices that
// tell of it in one transaction, once for each pod (dispatch://INFRA-6764 R1: "tells the issue's
// architect and the project's controller once"). The first read queues one row for the architect
// and one for the controller, and the observation names both. A second read of the same pod, made
// by another act after the decline's delete, queues nothing, and the observation outlives that
// delete. A caller's transaction that rolls back after the decline leaves neither the observation
// nor its rows. Four declines of one pod at once make one pair between them. A new pod uid is a new
// observation, with its own pair. Each step fails on the violation it names: a notice to one
// recipient alone, a second notice, or an observation that the decline's delete took.
func TestNoReaderObservationQueuesEachRecipientAtomically(t *testing.T) {
	t.Parallel()
	if workspaceNoReaderKind != string(record.WorkspaceNoReaderNotice) {
		t.Fatalf("the store checks the notices' kind as %q and record writes %q", workspaceNoReaderKind, record.WorkspaceNoReaderNotice)
	}
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	at := time.Now().UTC().Truncate(time.Microsecond)
	pair := []string{"notice architect", "controller_notice -"}

	told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at, PodReleaseLeftPodClose))
	if err != nil || !told {
		t.Fatalf("the first read of pod-a = %t, %v; want its notices queued", told, err)
	}
	if got := noReaderNotices(t, st); !slices.Equal(got, pair) {
		t.Fatalf("the notices after the first read = %v, want one for each recipient: %v", got, pair)
	}
	records := releaseRecordsOf(t, st)
	if len(records.Observations) != 1 {
		t.Fatalf("the observations = %+v, want the one of pod-a", records.Observations)
	}
	observed := records.Observations[0]
	ids := rowsAsText(t, st, `select id::text from outbox where issue = $1 and payload->>'kind' = 'workspace-no-reader' order by id`, rootIssue)
	if observed.PodUID != "pod-a" || observed.Operation != PodReleaseLeftPodClose || !observed.ObservedAt.Equal(at) || len(observed.Evidence) != 2 ||
		fmt.Sprint(observed.Architect.OutboxID) != ids[0] || fmt.Sprint(observed.Controller.OutboxID) != ids[1] ||
		!observed.Architect.Queued || !observed.Controller.Queued || observed.Architect.Outcome != "" || observed.Controller.Outcome != "" {
		t.Fatalf("the observation = %+v, want pod-a, its act, its moment, its evidence and both queued rows %v with no outcome", observed, ids)
	}
	if got := rowsAsText(t, st, `select reason || ' ' || pod_uid || ' ' || commits::text || ' ' || changed::text
		from idle_release_declines where issue = $1`, rootIssue); !slices.Equal(got, []string{"workspace_no_reader pod-a 0 false"}) {
		t.Fatalf("the decline = %v, want the no-reader decline of pod-a with no work", got)
	}

	if err := st.ForgetIdleDecline(ctx, "legion", rootIssue); err != nil {
		t.Fatalf("forget the decline: %v", err)
	}
	if got := observedPods(releaseRecordsOf(t, st)); !slices.Equal(got, []string{"pod-a"}) {
		t.Fatalf("the observations after the decline's delete = %v, want pod-a's still", got)
	}
	if told, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at.Add(time.Hour), PodReleaseUpdateRound)); err != nil || told {
		t.Fatalf("a second read of pod-a after the decline's delete = %t, %v; want nothing queued", told, err)
	}
	if got := noReaderNotices(t, st); !slices.Equal(got, pair) {
		t.Fatalf("the notices after a second read of pod-a = %v, want the first pair alone", got)
	}

	errRolledBack := errors.New("the caller's transaction fails after the decline")
	err = Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-b", at.Add(2*time.Hour), PodReleaseLeftPodClose))
		if err != nil || !told {
			return fmt.Errorf("the read of pod-b in the caller's transaction = %t, %w", told, err)
		}
		return errRolledBack
	})
	if !errors.Is(err, errRolledBack) {
		t.Fatalf("the caller's transaction = %v, want its own failure", err)
	}
	if got := noReaderNotices(t, st); !slices.Equal(got, pair) {
		t.Fatalf("the notices after a rolled-back read of pod-b = %v, want the first pair alone", got)
	}
	if got := observedPods(releaseRecordsOf(t, st)); !slices.Equal(got, []string{"pod-a"}) {
		t.Fatalf("the observations after a rolled-back read of pod-b = %v, want pod-a's alone", got)
	}

	const declines = 4
	var wg sync.WaitGroup
	start := make(chan struct{})
	tolds := make([]bool, declines)
	errs := make([]error, declines)
	podC := noReaderDecline(t, "pod-c", at.Add(3*time.Hour), PodReleaseLeftPodClose)
	for i := range declines {
		wg.Go(func() {
			<-start
			tolds[i], errs[i] = st.DeclineLeftPodClose(ctx, "legion", rootIssue, podC)
		})
	}
	close(start)
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatalf("the concurrent reads of pod-c: %v", err)
	}
	if n := len(slices.DeleteFunc(slices.Clone(tolds), func(told bool) bool { return !told })); n != 1 {
		t.Fatalf("the concurrent reads of pod-c queued %d pairs (%v), want one", n, tolds)
	}
	if got := noReaderNotices(t, st); !slices.Equal(got, append(slices.Clone(pair), pair...)) {
		t.Fatalf("the notices after the concurrent reads of pod-c = %v, want two pairs", got)
	}

	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-d", at.Add(4*time.Hour), PodReleaseIdleRelease)); err != nil || !told {
		t.Fatalf("the first read of the new pod pod-d = %t, %v; want its notices queued", told, err)
	}
	if got := observedPods(releaseRecordsOf(t, st)); !slices.Equal(got, []string{"pod-d", "pod-c", "pod-a"}) {
		t.Fatalf("the observations = %v, want pod-d, pod-c and pod-a, newest first", got)
	}
	if got := noReaderNotices(t, st); len(got) != 6 {
		t.Fatalf("the notices = %v, want three pairs, one for each pod", got)
	}
}

// A person's confirmation that the workspace of a pod no path can read may go is recorded only for
// such a pod, and holds only while nothing of the issue has moved since (dispatch://INFRA-6764 R1:
// "keeps the pod only until an operator or a person confirms ... and it records who confirmed and
// when"). It is refused for a pod no read found unreadable, for a pod whose decline on record is an
// ordinary failed read or a read that found work, for another pod than the decline names, for a
// controller's request with no person or no reference, for one with no reason or no pod, and for
// an issue of another project, each by its own error, and none of them writes a record. The
// operator's request that names no person records `operator`. The same request twice, and the
// controller's at the same fence, answer the first record, its person and moment kept. The record
// holds over the pod in the idle view and at an act's read; a later turn of a claim, and a later
// start, end its authority and keep the record, and a confirmation given after the turn holds and
// records its use. The records read answers them all after the decline is deleted.
func TestWorkspaceReleaseConsentIsFencedAndSurvivesItsPod(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	architect := claim.Token("legion-legion-legion-208-architect")
	if err := st.PutClaim(ctx, supervise.Claim{Token: architect, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	turn := at.Add(-time.Hour)
	claimMoved := func(startRow int64, turnStart time.Time) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `update claims set last_start_row = $2, last_turn_start = $3 where token = $1`,
			string(architect), startRow, turnStart); err != nil {
			t.Fatal(err)
		}
	}
	claimMoved(3, turn)
	operator := func(pod string) PodReleaseRequest {
		return PodReleaseRequest{Issue: rootIssue, PodUID: pod, By: PauseActor{Kind: PauseByOperator},
			Reason: "The person read the reader evidence and lets the workspace go."}
	}
	refused := func(name string, request PodReleaseRequest, want error) {
		t.Helper()
		if confirmed, _, err := st.ConfirmPodRelease(ctx, "legion", request); !errors.Is(err, want) {
			t.Fatalf("%s: the confirmation = %+v, %v; want it refused with %v", name, confirmed, err, want)
		}
	}
	decline := func(name string, d IdleReleaseDecline) {
		t.Helper()
		if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, d); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}

	refused("no read of the pod found that no path can read it", operator("pod-a"), ErrPodReleaseNotNoReader)
	decline("the read of pod-a that no path can read", noReaderDecline(t, "pod-a", at, PodReleaseIdleRelease))
	decline("an ordinary failed read of pod-a since", IdleReleaseDecline{At: at.Add(time.Minute), Role: claim.RoleArchitect,
		Reason: pods.DeclineWorkspaceUnread, PodUID: "pod-a"})
	refused("the decline on record is an ordinary failed read", operator("pod-a"), ErrPodReleaseNotNoReader)
	decline("a read of pod-a that found work", IdleReleaseDecline{At: at.Add(2 * time.Minute), Role: claim.RoleArchitect,
		Reason: pods.DeclineUnpushedWork, Head: "abc", Commits: 1, PodUID: "pod-a"})
	refused("the decline on record is a read that found work", operator("pod-a"), ErrPodReleaseNotNoReader)
	decline("the read of pod-b that no path can read", noReaderDecline(t, "pod-b", at.Add(3*time.Minute), PodReleaseIdleRelease))
	refused("the decline names another pod", operator("pod-a"), ErrPodReleasePodMismatch)
	controller := PodReleaseRequest{Issue: rootIssue, PodUID: "pod-b", By: PauseActor{Kind: PauseByController, Session: "ses_controller"},
		ConfirmedBy: "a person", Source: "dispatch://ACME-1115/ask/7", Reason: "The person answered the ask and lets the workspace go."}
	noPerson := controller
	noPerson.ConfirmedBy = ""
	refused("the controller names no person", noPerson, ErrPodReleaseConsentMissing)
	noSource := controller
	noSource.Source = " "
	refused("the controller names no reference to the person's word", noSource, ErrPodReleaseConsentMissing)
	noReason := operator("pod-b")
	noReason.Reason = ""
	refused("the request gives no reason", noReason, ErrPodReleaseConsentMissing)
	refused("the request names no pod", operator(""), ErrPodReleaseConsentMissing)
	noCaller := operator("pod-b")
	noCaller.By = PauseActor{}
	refused("the request names no caller", noCaller, ErrPodReleaseConsentMissing)
	otherProject := operator("pod-b")
	otherProject.Issue = "OTHER-1"
	refused("the issue is another project's", otherProject, ErrPodReleaseOtherProject)
	refused("the issue is another project's, as the outbox refuses it", otherProject, claim.ErrKeyOfAnotherProject)
	if got := releaseRecordsOf(t, st).Confirmations; len(got) != 0 {
		t.Fatalf("the confirmations after the refusals = %+v, want none", got)
	}

	first, recorded, err := st.ConfirmPodRelease(ctx, "legion", operator("pod-b"))
	if err != nil || !recorded {
		t.Fatalf("the operator's confirmation of pod-b recorded %t, %v; want it recorded", recorded, err)
	}
	if first.ID == 0 || first.PodUID != "pod-b" || first.By != (PauseActor{Kind: PauseByOperator}) || first.ConfirmedBy != "operator" ||
		first.ConfirmedAt.IsZero() || first.StartedRow != 3 || !first.TurnStart.Equal(turn) ||
		!first.UsedAt.IsZero() || first.UsedAct != "" {
		t.Fatalf("the operator's confirmation = %+v, want pod-b, recorded as the operator's at start row 3 and turn %s, unused", first, turn)
	}
	for name, request := range map[string]PodReleaseRequest{"the same request again": operator("pod-b"), "the controller's at the same fence": controller} {
		again, recorded, err := st.ConfirmPodRelease(ctx, "legion", request)
		if err != nil || recorded || again.ID != first.ID || again.ConfirmedBy != "operator" || !again.ConfirmedAt.Equal(first.ConfirmedAt) || again.By != first.By {
			t.Fatalf("%s = %+v, recorded %t, %v; want the first record unchanged and nothing recorded: %+v", name, again, recorded, err, first)
		}
	}

	if now, holds, err := st.PodReleaseConfirmationNow(ctx, "legion", rootIssue, "pod-b"); err != nil || !holds || now.ID != first.ID {
		t.Fatalf("the confirmation an act over pod-b reads = %+v, %t, %v; want the first, holding", now, holds, err)
	}
	if _, holds, err := st.PodReleaseConfirmationNow(ctx, "legion", rootIssue, "pod-a"); err != nil || holds {
		t.Fatalf("the confirmation an act over pod-a reads holds = %t, %v; want none: it confirms pod-b", holds, err)
	}
	view := idleViewOf(t, st, rootIssue)
	view.PodUID = "pod-b"
	if view.Declined.Confirmation.ID != first.ID || !view.Declined.Confirmed(view) || view.Declined.Stands(view, at.Add(time.Hour)) {
		t.Fatalf("the idle view's decline = %+v, want it to carry the confirmation, confirmed and no longer standing", view.Declined)
	}

	claimMoved(3, at.Add(time.Minute))
	if _, holds, err := st.PodReleaseConfirmationNow(ctx, "legion", rootIssue, "pod-b"); err != nil || holds {
		t.Fatalf("the confirmation after a later turn holds = %t, %v; want it expired", holds, err)
	}
	if used, err := st.UsePodReleaseConfirmation(ctx, "legion", rootIssue, "pod-b", first.ID, PodReleaseIdleRelease, at.Add(time.Hour)); err != nil || used {
		t.Fatalf("the use of the confirmation after a later turn = %t, %v; want none", used, err)
	}
	view = idleViewOf(t, st, rootIssue)
	view.PodUID = "pod-b"
	if view.Declined.Confirmed(view) {
		t.Fatalf("the idle view's decline after a later turn = %+v, want the confirmation expired", view.Declined)
	}
	if got := releaseRecordsOf(t, st).Confirmations; len(got) != 1 || got[0].ID != first.ID || !got[0].UsedAt.IsZero() {
		t.Fatalf("the confirmations after a later turn = %+v, want the first kept and unused", got)
	}

	second, recorded, err := st.ConfirmPodRelease(ctx, "legion", controller)
	if err != nil || !recorded || second.ID == first.ID || second.ConfirmedBy != "a person" || second.Source != controller.Source ||
		second.By != (PauseActor{Kind: PauseByController, Session: "ses_controller"}) || !second.TurnStart.Equal(at.Add(time.Minute)) {
		t.Fatalf("the controller's confirmation after the turn = %+v, recorded %t, %v; want a new record at the new fence", second, recorded, err)
	}
	usedAt := at.Add(2 * time.Hour)
	if used, err := st.UsePodReleaseConfirmation(ctx, "legion", rootIssue, "pod-b", second.ID, PodReleaseIdleRelease, usedAt); err != nil || !used {
		t.Fatalf("the use of the second confirmation = %t, %v; want it used", used, err)
	}
	claimMoved(4, at.Add(time.Minute))
	if _, holds, err := st.PodReleaseConfirmationNow(ctx, "legion", rootIssue, "pod-b"); err != nil || holds {
		t.Fatalf("the confirmation after a later start holds = %t, %v; want it expired", holds, err)
	}

	if err := st.ForgetIdleDecline(ctx, "legion", rootIssue); err != nil {
		t.Fatalf("forget the decline: %v", err)
	}
	records := releaseRecordsOf(t, st)
	if got := observedPods(records); !slices.Equal(got, []string{"pod-b", "pod-a"}) {
		t.Fatalf("the observations after the decline's delete = %v, want pod-b and pod-a", got)
	}
	if got := records.Confirmations; len(got) != 2 || got[0].ID != second.ID || got[1].ID != first.ID ||
		!got[0].UsedAt.Equal(usedAt) || got[0].UsedAct != PodReleaseIdleRelease || got[1].ConfirmedBy != "operator" {
		t.Fatalf("the confirmations after the decline's delete = %+v, want the second, used, then the first, the operator's", got)
	}
}

// The read of the records of a whole project, which the state takes for every issue it shows
// (dispatch://INFRA-6764: the issue in `GET /legion/v1/state` gains its podReleaseRecords), is
// each issue's own: for each issue that holds a record it answers what the read of that issue alone
// answers, its observations and its confirmations newest first, and it answers no entry for an
// issue that holds none and none for a record of another project.
func TestWorkspaceReleaseRecordsOfAProjectAreEachIssuesOwn(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	at := time.Now().UTC().Truncate(time.Microsecond)
	for _, read := range []struct {
		issue, pod string
		at         time.Time
	}{{rootIssue, "pod-a", at}, {rootIssue, "pod-b", at.Add(time.Minute)}, {childIssue, "pod-c", at.Add(2 * time.Minute)}} {
		if _, err := st.DeclineLeftPodClose(ctx, "legion", read.issue, noReaderDeclineOf(t, read.issue, read.pod, read.at, PodReleaseLeftPodClose)); err != nil {
			t.Fatalf("the read of %s's %s: %v", read.issue, read.pod, err)
		}
	}
	confirmed, _, err := st.ConfirmPodRelease(ctx, "legion", PodReleaseRequest{Issue: rootIssue, PodUID: "pod-b", By: PauseActor{Kind: PauseByOperator},
		Reason: "The person read the reader evidence and lets the workspace go."})
	if err != nil {
		t.Fatalf("confirm pod-b: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into workspace_no_reader_observations
		(project, issue, pod_uid, operation, observed_at, architect_outbox_id, controller_outbox_id)
		values ('other', 'OTHER-1', 'pod-x', 'idle_release', now(), 900001, 900002)`); err != nil {
		t.Fatalf("seed another project's observation: %v", err)
	}

	byIssue, err := ReadOnly(ctx, st.Pool(), "read the project's records",
		func(ctx context.Context, tx pgx.Tx) (map[string]WorkspaceReleaseRecords, error) {
			return WorkspaceReleaseRecordsOfProjectTx(ctx, tx, "legion")
		})
	if err != nil {
		t.Fatalf("read the project's records: %v", err)
	}
	if got := slices.Sorted(maps.Keys(byIssue)); !slices.Equal(got, []string{rootIssue, childIssue}) {
		t.Fatalf("the project's records are of %v, want %s and %s alone", got, rootIssue, childIssue)
	}
	root, child := byIssue[rootIssue], byIssue[childIssue]
	if got := observedPods(root); !slices.Equal(got, []string{"pod-b", "pod-a"}) || len(root.Confirmations) != 1 || root.Confirmations[0].ID != confirmed.ID {
		t.Fatalf("%s's records = %+v, want pod-b then pod-a and the one confirmation %d", rootIssue, root, confirmed.ID)
	}
	if got := observedPods(child); !slices.Equal(got, []string{"pod-c"}) || len(child.Confirmations) != 0 {
		t.Fatalf("%s's records = %+v, want pod-c and no confirmation", childIssue, child)
	}
	for _, issue := range []string{rootIssue, childIssue} {
		alone, err := st.WorkspaceReleaseRecords(ctx, "legion", issue)
		if err != nil {
			t.Fatalf("read %s's records: %v", issue, err)
		}
		if !reflect.DeepEqual(alone, byIssue[issue]) {
			t.Errorf("%s's records read alone = %+v, and read with the project's = %+v; want one record", issue, alone, byIssue[issue])
		}
	}
}
