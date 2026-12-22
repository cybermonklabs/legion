package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// noReaderDecline is a decline of rootIssue's pod pod that no path can read, read at at through
// the architect by act, with the notice the daemon writes for it: the architect's notice of kind
// workspace-no-reader, encoded as the daemon encodes it.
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
	return IdleReleaseDecline{At: at, Role: claim.RoleArchitect, Reason: pods.DeclineWorkspaceNoReader, PodUID: pod,
		NoReader: &WorkspaceNoReader{Operation: act,
			Evidence:  []string{"architect: the shim refused workspace-work in a response frame", "launcher: it states no readsWorkspace"},
			Architect: IdleReleaseRow{Kind: string(architect.Kind), Payload: architect.Payload}}}
}

// earlierControllerCopy queues, for the observation of rootIssue's pod pod, the controller's copy
// of its notice as an earlier release queued it beside the architect's: a controller_notice row of
// kind workspace-no-reader that the observation names. It answers that row's id.
func earlierControllerCopy(t *testing.T, st *Store, pod string) int64 {
	t.Helper()
	var id int64
	if err := st.Pool().QueryRow(context.Background(), `with copied as (
			insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ('controller_notice', $1, $2, 0, now(), '', '') returning id)
		update workspace_no_reader_observations set controller_outbox_id = (select id from copied)
		where project = 'legion' and issue = $1 and pod_uid = $3 returning controller_outbox_id`,
		rootIssue, `{"kind": "workspace-no-reader", "reason": "No path of pod `+pod+` can read the workspace."}`, pod).Scan(&id); err != nil {
		t.Fatalf("queue the controller's copy of the notice of %s as an earlier release did: %v", pod, err)
	}
	return id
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

// A read of an issue's pod that no path can read writes its observation with the architect's
// notice that tells of it in one transaction, once for each pod, and queues nothing for the
// controller. The observation names the architect's row and no controller row. A second read of
// the same pod, made by another act after the decline's delete, queues nothing, and the
// observation outlives that delete. A caller's transaction that rolls back after the decline
// leaves neither the observation nor its row. Four declines of one pod at once make one notice
// between them. A new pod uid is a new observation, with its own notice. Each step fails on the
// violation it names: a controller's copy, a second notice, or an observation that the decline's
// delete took.
func TestNoReaderObservationQueuesTheArchitectsNoticeAlone(t *testing.T) {
	t.Parallel()
	if workspaceNoReaderKind != string(record.WorkspaceNoReaderNotice) {
		t.Fatalf("the store checks the notice's kind as %q and record writes %q", workspaceNoReaderKind, record.WorkspaceNoReaderNotice)
	}
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	at := time.Now().UTC().Truncate(time.Microsecond)
	notice := []string{"notice architect"}

	told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at, PodReleaseLeftPodClose))
	if err != nil || !told {
		t.Fatalf("the first read of pod-a = %t, %v; want its notice queued", told, err)
	}
	if got := noReaderNotices(t, st); !slices.Equal(got, notice) {
		t.Fatalf("the notices after the first read = %v, want the architect's alone: %v", got, notice)
	}
	records := releaseRecordsOf(t, st)
	if len(records.Observations) != 1 {
		t.Fatalf("the observations = %+v, want the one of pod-a", records.Observations)
	}
	observed := records.Observations[0]
	ids := rowsAsText(t, st, `select id::text from outbox where issue = $1 and payload->>'kind' = 'workspace-no-reader' order by id`, rootIssue)
	if observed.PodUID != "pod-a" || observed.Operation != PodReleaseLeftPodClose || !observed.ObservedAt.Equal(at) || len(observed.Evidence) != 2 ||
		fmt.Sprint(observed.Architect.OutboxID) != ids[0] || !observed.Architect.Queued || observed.Architect.Outcome != "" ||
		observed.Controller != (NoReaderDelivery{}) {
		t.Fatalf("the observation = %+v, want pod-a, its act, its moment, its evidence, the architect's queued row %v with no outcome and no controller row", observed, ids)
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
	if got := noReaderNotices(t, st); !slices.Equal(got, notice) {
		t.Fatalf("the notices after a second read of pod-a = %v, want the first notice alone", got)
	}

	errRolledBack := errors.New("the caller's transaction fails after the decline")
	err = TransactScoped(ctx, st.Pool(), "the caller's transaction", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-b", at.Add(2*time.Hour), PodReleaseLeftPodClose))
		if err != nil || !told {
			return fmt.Errorf("the read of pod-b in the caller's transaction = %t, %w", told, err)
		}
		return errRolledBack
	})
	if !errors.Is(err, errRolledBack) {
		t.Fatalf("the caller's transaction = %v, want its own failure", err)
	}
	if got := noReaderNotices(t, st); !slices.Equal(got, notice) {
		t.Fatalf("the notices after a rolled-back read of pod-b = %v, want the first notice alone", got)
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
	testwait.Returns(t, "the four concurrent declines to end", wg.Wait)
	if err := errors.Join(errs...); err != nil {
		t.Fatalf("the concurrent reads of pod-c: %v", err)
	}
	if n := len(slices.DeleteFunc(slices.Clone(tolds), func(told bool) bool { return !told })); n != 1 {
		t.Fatalf("the concurrent reads of pod-c queued %d notices (%v), want one", n, tolds)
	}
	if got := noReaderNotices(t, st); !slices.Equal(got, append(slices.Clone(notice), notice...)) {
		t.Fatalf("the notices after the concurrent reads of pod-c = %v, want two", got)
	}

	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-d", at.Add(4*time.Hour), PodReleaseIdleRelease)); err != nil || !told {
		t.Fatalf("the first read of the new pod pod-d = %t, %v; want its notice queued", told, err)
	}
	if got := observedPods(releaseRecordsOf(t, st)); !slices.Equal(got, []string{"pod-d", "pod-c", "pod-a"}) {
		t.Fatalf("the observations = %v, want pod-d, pod-c and pod-a, newest first", got)
	}
	if got := noReaderNotices(t, st); !slices.Equal(got, []string{"notice architect", "notice architect", "notice architect"}) {
		t.Fatalf("the notices = %v, want three architect's notices, one for each pod", got)
	}
}

// A later read of a pod an observation names, one that again finds no path that can read it,
// records itself on that observation as the pod's last read: its moment and its evidence, as the
// first read's are stored, beside the first read's moment, act and evidence, which stay. Its
// evidence differs from what the first notice carried, so it queues a second notice, though the
// first still waits (recordNoReader). A read that began before the last read on record, and commits
// after it, leaves that last read and tells nobody. The first read of a pod records no last read,
// and the first read of another pod is an observation of its own with none, which leaves the first
// pod's last read as it was. Each step fails where the last read is missing, moved by the wrong
// read, or told the wrong number of times.
func TestALaterNoReaderReadOfAnObservedPodIsItsLastRead(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	at := time.Now().UTC().Truncate(time.Microsecond)
	notice := []string{"notice architect"}
	observation := func(pod string) NoReaderObservation {
		t.Helper()
		records := releaseRecordsOf(t, st)
		for _, o := range records.Observations {
			if o.PodUID == pod {
				return o
			}
		}
		t.Fatalf("the observations = %+v, want one of %s", records.Observations, pod)
		return NoReaderObservation{}
	}
	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at, PodReleaseLeftPodClose)); err != nil || !told {
		t.Fatalf("the first read of pod-a = %t, %v; want its notice queued", told, err)
	}
	if first := observation("pod-a"); !first.LastReadAt.IsZero() || first.LastEvidence != nil {
		t.Fatalf("the observation after the first read of pod-a = %+v, want no last read", first)
	}

	lastAt := at.Add(time.Hour)
	later := noReaderDecline(t, "pod-a", lastAt, PodReleaseUpdateRound)
	later.NoReader.Evidence = []string{"implementer: the shim refused workspace-work in a response frame"}
	if told, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, later); err != nil || !told {
		t.Fatalf("the later read of pod-a = %t, %v; want its notice queued: its evidence is new", told, err)
	}
	two := append(slices.Clone(notice), notice...)
	if got := noReaderNotices(t, st); !slices.Equal(got, two) {
		t.Fatalf("the notices after the later read of pod-a = %v, want %v", got, two)
	}
	if got := observation("pod-a"); !got.LastReadAt.Equal(lastAt) || !slices.Equal(got.LastEvidence, later.NoReader.Evidence) ||
		!got.ObservedAt.Equal(at) || got.Operation != PodReleaseLeftPodClose || len(got.Evidence) != 2 {
		t.Fatalf("the observation after the later read of pod-a = %+v; want its last read at %s with that read's evidence %q, and the first read's moment, act and evidence kept",
			got, lastAt, later.NoReader.Evidence)
	}

	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at.Add(30*time.Minute), PodReleaseIdleRelease)); err != nil || told {
		t.Fatalf("a read of pod-a that began before its last read = %t, %v; want nothing queued", told, err)
	}
	if got := observation("pod-a"); !got.LastReadAt.Equal(lastAt) || !slices.Equal(got.LastEvidence, later.NoReader.Evidence) {
		t.Fatalf("the observation after a read of pod-a that began before its last read = %+v; want the last read at %s kept", got, lastAt)
	}

	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-b", at.Add(2*time.Hour), PodReleaseIdleRelease)); err != nil || !told {
		t.Fatalf("the first read of pod-b = %t, %v; want its notice queued", told, err)
	}
	if got := observation("pod-b"); !got.LastReadAt.IsZero() || got.LastEvidence != nil {
		t.Fatalf("the observation of pod-b = %+v, want no last read: it is a first read", got)
	}
	if got := observation("pod-a"); !got.LastReadAt.Equal(lastAt) || !slices.Equal(got.LastEvidence, later.NoReader.Evidence) {
		t.Fatalf("the observation of pod-a after the read of pod-b = %+v; want its last read at %s kept", got, lastAt)
	}
	if got, want := noReaderNotices(t, st), append(slices.Clone(two), notice...); !slices.Equal(got, want) {
		t.Fatalf("the notices after the read of pod-b = %v, want %v: two of pod-a and one of pod-b", got, want)
	}
}

// A read of an observed pod that began before the read the observation records, and that commits
// after it, as two acts that read one pod at once can, is no later read of that pod: the
// observation keeps no last read, so its lastReadAt never names a moment before its observedAt,
// which the records print as a read again before the first.
func TestAReadThatBeganBeforeAnObservedPodsFirstReadIsNotItsLastRead(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	at := time.Now().UTC().Truncate(time.Microsecond)
	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at, PodReleaseIdleRelease)); err != nil || !told {
		t.Fatalf("the first read of pod-a = %t, %v; want its notices queued", told, err)
	}
	earlier := noReaderDecline(t, "pod-a", at.Add(-30*time.Minute), PodReleaseUpdateRound)
	earlier.NoReader.Evidence = []string{"implementer: a read that began before the first read"}
	if told, err := st.DeclinePodReplacement(ctx, "legion", rootIssue, earlier); err != nil || told {
		t.Fatalf("a read of pod-a that began before its first read = %t, %v; want nothing queued", told, err)
	}
	for _, o := range releaseRecordsOf(t, st).Observations {
		if o.PodUID != "pod-a" {
			continue
		}
		if !o.LastReadAt.IsZero() || o.LastEvidence != nil {
			t.Fatalf("the observation of pod-a = %+v; want no last read: the read that began at %s, before the first read at %s, is no later read",
				o, earlier.At, o.ObservedAt)
		}
		return
	}
	t.Fatal("the records hold no observation of pod-a")
}

// A person's confirmation that the workspace of a pod no path can read may go is recorded only for
// such a pod, and holds only while nothing of the issue has moved since. It is refused for a pod no
// read found unreadable, for a pod whose decline on record is an ordinary failed read or a read
// that found work, for another pod than the decline names, for a controller's request with no
// person or no reference, for one with no reason or no pod, and for an issue of another project,
// each by its own error, and none of them writes a record. The operator's request that names no
// person records `operator`. The same request twice, and the controller's at the same fence, answer
// the first record, its person and moment kept. The record holds over the pod in the idle view and
// at an act's read; a later turn of a claim, and a later start, end its authority and keep the
// record, and a confirmation given after the turn holds and records its use. The records read
// answers them all after the decline is deleted.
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
		if confirmed, err := st.ConfirmPodRelease(ctx, "legion", request); !errors.Is(err, want) {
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

	firstResult, err := st.ConfirmPodRelease(ctx, "legion", operator("pod-b"))
	first, recorded := firstResult.Confirmation, firstResult.Recorded
	if err != nil || !recorded {
		t.Fatalf("the operator's confirmation of pod-b recorded %t, %v; want it recorded", recorded, err)
	}
	if first.ID == 0 || first.PodUID != "pod-b" || first.By != (PauseActor{Kind: PauseByOperator}) || first.ConfirmedBy != "operator" ||
		first.ConfirmedAt.IsZero() || first.StartedRow != 3 || !first.TurnStart.Equal(turn) ||
		!first.UsedAt.IsZero() || first.UsedAct != "" {
		t.Fatalf("the operator's confirmation = %+v, want pod-b, recorded as the operator's at start row 3 and turn %s, unused", first, turn)
	}
	for name, request := range map[string]PodReleaseRequest{"the same request again": operator("pod-b"), "the controller's at the same fence": controller} {
		againResult, err := st.ConfirmPodRelease(ctx, "legion", request)
		again, recorded := againResult.Confirmation, againResult.Recorded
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

	secondResult, err := st.ConfirmPodRelease(ctx, "legion", controller)
	second, recorded := secondResult.Confirmation, secondResult.Recorded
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

// The read of the records of a whole project, which the state takes for every issue it shows, is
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
	result, err := st.ConfirmPodRelease(ctx, "legion", PodReleaseRequest{Issue: rootIssue, PodUID: "pod-b", By: PauseActor{Kind: PauseByOperator},
		Reason: "The person read the reader evidence and lets the workspace go."})
	if err != nil {
		t.Fatalf("confirm pod-b: %v", err)
	}
	confirmed := result.Confirmation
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

// declineRow is the reason, head and count of commits of rootIssue's decline row.
func declineRow(t *testing.T, st *Store) (reason, head string, commits int) {
	t.Helper()
	if err := st.Pool().QueryRow(context.Background(), `select reason, head, commits from idle_release_declines where issue = $1`,
		rootIssue).Scan(&reason, &head, &commits); err != nil {
		t.Fatalf("read the decline of %s: %v", rootIssue, err)
	}
	return reason, head, commits
}

// Work that a read of a pod found survives a later read of the same pod that found no path that
// can read it, so no person's word deletes it. The sequence: a role's shim reads pod-a and finds
// commit C, so the decline is unpushed_work with one commit; a turn of the role, which pushes
// nothing, ends that work hold; a read through the pod's launcher then finds no reader. That
// decline keeps C, one commit, and holds the pod for it as a decline of unpushed work does
// (pods.IdleDecline.HoldsUnpushedWork), whose next turn ends the hold again. The decline's own read
// answers C for pod-a and nothing for another pod. A confirmation is refused
// (ErrPodReleaseNotNoReader) and records nothing, and a confirmation already on file at the same
// fence holds for no act and ends no decline. The control: once a read finds the work gone (the
// decline's delete) and the next read finds no reader, the confirmation is recorded.
func TestAWorkFoundBeforeANoReaderReadOfThePodSurvivesIt(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	implementer := claim.Token("legion-legion-legion-208-implementer")
	if err := st.PutClaim(ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateFailed}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	const commitC = "3f2a9c41d0b7e6a85c1f4d2e9b0a7c6d5e4f3a2b"
	view := func() pods.IdleView {
		t.Helper()
		v := idleViewOf(t, st, rootIssue)
		v.PodUID = "pod-a"
		return v
	}
	turn := func(start time.Time) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `update claims set last_turn_start = $2 where token = $1`, string(implementer), start); err != nil {
			t.Fatal(err)
		}
	}
	operator := PodReleaseRequest{Issue: rootIssue, PodUID: "pod-a", By: PauseActor{Kind: PauseByOperator},
		Reason: "The person read the reader evidence and lets the workspace go."}

	if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, IdleReleaseDecline{At: at, Role: claim.RoleImplementer,
		Reason: pods.DeclineUnpushedWork, Head: commitC, Commits: 1, PodUID: "pod-a"}); err != nil {
		t.Fatalf("the shim's read that found C: %v", err)
	}
	if reason, _, commits := declineRow(t, st); reason != pods.DeclineUnpushedWork || commits != 1 {
		t.Fatalf("the decline after the shim's read = %s with %d commits, want %s with one", reason, commits, pods.DeclineUnpushedWork)
	}
	turn(at.Add(time.Minute))
	if v := view(); v.Declined.HoldsUnpushedWork(v) {
		t.Fatal("the work hold stands after a turn since the read, want the turn to end it")
	}

	if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at.Add(2*time.Minute), PodReleaseIdleRelease)); err != nil {
		t.Fatalf("the launcher's read that found no reader: %v", err)
	}
	if reason, head, commits := declineRow(t, st); reason != pods.DeclineWorkspaceNoReader || head != commitC || commits != 1 {
		t.Fatalf("the decline after the read that found no reader = %s, head %q, %d commits; want %s keeping C and one commit",
			reason, head, commits, pods.DeclineWorkspaceNoReader)
	}
	if v := view(); !v.Declined.Work || !v.Declined.HoldsUnpushedWork(v) {
		t.Fatalf("the idle view's decline = %+v, want it to hold the pod for C", v.Declined)
	}
	if work, err := st.DeclinedWorkOf(ctx, "legion", rootIssue, "pod-a"); err != nil || work != (DeclinedWork{Head: commitC, Commits: 1}) {
		t.Fatalf("the work the decline names for pod-a = %+v, %v; want C and one commit", work, err)
	}
	if work, err := st.DeclinedWorkOf(ctx, "legion", rootIssue, "pod-b"); err != nil || work.Holds() {
		t.Fatalf("the work the decline names for pod-b = %+v, %v; want none: C was found on pod-a", work, err)
	}
	if confirmed, err := st.ConfirmPodRelease(ctx, "legion", operator); !errors.Is(err, ErrPodReleaseNotNoReader) {
		t.Fatalf("the confirmation of pod-a = %+v, %v; want it refused with %v while the decline keeps C", confirmed, err, ErrPodReleaseNotNoReader)
	}
	if got := releaseRecordsOf(t, st).Confirmations; len(got) != 0 {
		t.Fatalf("the confirmations after the refusal = %+v, want none", got)
	}

	// A confirmation on file at the fence the claims stand on now, as one taken before C was found.
	var onFile int64
	if err := st.Pool().QueryRow(ctx, `insert into workspace_release_confirmations
		(project, issue, pod_uid, caller_kind, caller_session, confirmed_by, source, reason, confirmed_at, started_row, turn_start)
		select 'legion', $1, 'pod-a', 'operator', '', 'operator', '', 'on file', now(), coalesce(max(last_start_row), 0), max(last_turn_start)
		from claims where issue = $1 returning id`, rootIssue).Scan(&onFile); err != nil {
		t.Fatalf("record a confirmation on file: %v", err)
	}
	if _, holds, err := st.PodReleaseConfirmationNow(ctx, "legion", rootIssue, "pod-a"); err != nil || holds {
		t.Fatalf("the confirmation an act over pod-a reads holds = %t, %v; want none while the decline keeps C", holds, err)
	}
	if used, err := st.UsePodReleaseConfirmation(ctx, "legion", rootIssue, "pod-a", onFile, PodReleaseIdleRelease, at.Add(time.Hour)); err != nil || used {
		t.Fatalf("the use of the confirmation on file = %t, %v; want none while the decline keeps C", used, err)
	}
	if v := view(); v.Declined.Confirmed(v) || !v.Declined.Stands(v, at.Add(time.Hour)) {
		t.Fatalf("the idle view's decline = %+v, want no confirmation to end it while it keeps C", v.Declined)
	}
	turn(at.Add(3 * time.Minute))
	if v := view(); v.Declined.HoldsUnpushedWork(v) {
		t.Fatal("the hold of C stands after a turn since the read that found no reader, want the turn to end it until the next read")
	}

	if err := st.ForgetIdleDecline(ctx, "legion", rootIssue); err != nil {
		t.Fatalf("a read that finds C gone forgets the decline: %v", err)
	}
	if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at.Add(4*time.Minute), PodReleaseIdleRelease)); err != nil {
		t.Fatalf("the next read that found no reader: %v", err)
	}
	if result, err := st.ConfirmPodRelease(ctx, "legion", operator); err != nil || !result.Recorded {
		t.Fatalf("control: the confirmation once no decline keeps work = %+v, %v; want it recorded", result, err)
	}
}

// A confirmation is refused while a claim of the issue that records a process is in a turn, by the
// idle rule's own test of a claim (claimInTurn: a live claim in no state the idle rule releases a
// pod in), since that turn can write to the disk after the person's word and a turn that started
// before the confirmation does not end it. A working architect with a process in pod-a and one
// whose launch is not yet known are each refused ErrPodReleaseInTurn, and nothing is recorded. A
// claim that records no process blocks nothing, since it cannot write to the disk now: here an
// implementer whose launch waits for the update round over pod-a, and a retired and a failed
// claim whose last turns started and never recorded their ends. Once the architect is idle, the
// confirmation is recorded beside the launching implementer, and the implementer's start of a
// process after it moves its start row past the confirmation's fence, so the confirmation no
// longer holds for an act (pods.ReleaseConfirmation.Holds).
func TestAConfirmationIsRefusedWhileARoleOfTheIssueIsInATurn(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	at := time.Now().UTC().Truncate(time.Microsecond)
	architect := claim.Token("legion-legion-legion-208-architect")
	implementer := claim.Token("legion-legion-legion-208-implementer")
	inPod := &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: architect, Incarnation: "pod-a/1",
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-208", PodUID: "pod-a", Container: "roles", Generation: 1}}
	for _, c := range []supervise.Claim{
		{Token: architect, Role: claim.RoleArchitect, State: supervise.StateIdle, Locator: inPod},
		{Token: implementer, Role: claim.RoleImplementer, State: supervise.StateLaunching},
		{Token: "legion-legion-legion-208-tester", Role: claim.RoleTester, State: supervise.StateRetired},
		{Token: "legion-legion-legion-208-planner", Role: claim.RolePlanner, State: supervise.StateFailed},
	} {
		c.Project, c.Tree, c.Issue, c.TreeEpoch, c.Generation = "legion", rootIssue, rootIssue, 1, 1
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Pool().Exec(ctx, `update claims set last_turn_start = $2, last_turn_end = null where issue = $1 and state in ('retired', 'failed')`,
		rootIssue, at.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at, PodReleaseIdleRelease)); err != nil {
		t.Fatal(err)
	}
	operator := PodReleaseRequest{Issue: rootIssue, PodUID: "pod-a", By: PauseActor{Kind: PauseByOperator},
		Reason: "The person read the reader evidence and lets the workspace go."}
	state := func(s supervise.ClaimState) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `update claims set state = $2 where token = $1`, string(architect), string(s)); err != nil {
			t.Fatal(err)
		}
	}

	for _, inTurn := range []supervise.ClaimState{supervise.StateWorking, supervise.StateLaunchUncertain} {
		state(inTurn)
		confirmed, err := st.ConfirmPodRelease(ctx, "legion", operator)
		if !errors.Is(err, ErrPodReleaseInTurn) {
			t.Fatalf("the confirmation while the architect is %s = %+v, %v; want it refused with %v", inTurn, confirmed, err, ErrPodReleaseInTurn)
		}
		if want := string(architect) + " (" + string(inTurn) + ")"; !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal while the architect is %s says %q, want it to name %s", inTurn, err, want)
		}
		if strings.Contains(err.Error(), string(implementer)) {
			t.Errorf("the refusal while the architect is %s says %q, which names the implementer that records no process", inTurn, err)
		}
	}
	if got := releaseRecordsOf(t, st).Confirmations; len(got) != 0 {
		t.Fatalf("the confirmations after the refusals = %+v, want none", got)
	}
	state(supervise.StateIdle)
	result, err := st.ConfirmPodRelease(ctx, "legion", operator)
	confirmed, recorded := result.Confirmation, result.Recorded
	if err != nil || !recorded {
		t.Fatalf("the confirmation once the architect is idle recorded %t, %v; want it recorded beside the launching implementer with no process and the retired and failed claims' open turns", recorded, err)
	}
	if _, holds, err := st.PodReleaseConfirmationNow(ctx, "legion", rootIssue, "pod-a"); err != nil || !holds {
		t.Fatalf("the confirmation an act reads holds = %t, %v; want it to hold", holds, err)
	}

	// The implementer's launch starts its process in pod-a after the confirmation.
	if _, err := st.Pool().Exec(ctx, `update claims set state = 'ready', locator = (select locator from claims where token = $2),
		last_start_row = (select max(last_start_row) from claims where issue = $3) + 1 where token = $1`,
		string(implementer), string(architect), rootIssue); err != nil {
		t.Fatal(err)
	}
	if _, holds, err := st.PodReleaseConfirmationNow(ctx, "legion", rootIssue, "pod-a"); err != nil || holds {
		t.Fatalf("the confirmation %d after the implementer's start holds = %t, %v; want it ended by the start", confirmed.ID, holds, err)
	}
}

// A recorded pause stop that covers the pod adds warning metadata while the workflow or a retro
// keeps it live, without refusing valid consent. No workflow rule reads the issue as still in
// the workflow. Another pod's stop and no stop do not warn. A decline that keeps work still
// refuses consent and returns no warning or confirmation.
func TestAConfirmationOfAPodAPauseStopCoversRecordsConsentWithWarningMetadata(t *testing.T) {
	t.Parallel()
	const commitC = "3f2a9c41d0b7e6a85c1f4d2e9b0a7c6d5e4f3a2b"
	naming := func(pod string) *string { return &pod }
	for _, tc := range []struct {
		name string
		// stop is the pod the recorded stop names, "" for a row written with no pod known, and nil
		// for no stop.
		stop   *string
		noRule bool
		left   bool
		retro  bool
		kept   bool
		warn   bool
		want   error
	}{
		{name: "a_stop_names_the_pod", stop: naming("pod-a"), warn: true},
		{name: "a_stop_names_no_pod", stop: naming(""), warn: true},
		{name: "a_request_that_names_no_rule", stop: naming("pod-a"), noRule: true, left: true, warn: true},
		{name: "the_issue_left_the_workflow", stop: naming("pod-a"), left: true},
		{name: "a_retro_keeps_the_left_pod_live", stop: naming("pod-a"), left: true, retro: true, warn: true},
		{name: "control:_a_stop_names_another_pod", stop: naming("pod-b")},
		{name: "control:_no_stop"},
		{name: "the_decline_keeps_work", stop: naming("pod-a"), kept: true, want: ErrPodReleaseNotNoReader},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			at := time.Now().UTC().Truncate(time.Microsecond)
			if tc.kept {
				if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, IdleReleaseDecline{At: at.Add(-time.Minute), Role: claim.RoleImplementer,
					Reason: pods.DeclineUnpushedWork, Head: commitC, Commits: 1, PodUID: "pod-a"}); err != nil {
					t.Fatalf("the shim's read that found C: %v", err)
				}
			}
			if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at, PodReleaseIdleRelease)); err != nil {
				t.Fatalf("the read of pod-a that found no reader: %v", err)
			}
			if tc.stop != nil {
				stoppedAt := at.Add(-time.Hour)
				pause, _ := pauseLegion(t, st, stoppedAt)
				recordStopIn(t, st, pause, PauseStopClaim{Claim: "legion-legion-legion-208-implementer", Tree: rootIssue, Issue: rootIssue,
					Role: claim.RoleImplementer}, *tc.stop, stoppedAt)
				endPause(t, st, pause.ID, stoppedAt.Add(time.Minute))
			}
			if tc.left {
				if _, err := st.Pool().Exec(ctx, `update issues set status = 'done' where key = $1`, rootIssue); err != nil {
					t.Fatalf("take %s out of the workflow: %v", rootIssue, err)
				}
			}
			if tc.retro {
				if _, err := st.Pool().Exec(ctx, `insert into run_retros
					(issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent)
					values ($1, 1, $1, now() - interval '2 hours', now() - interval '1 hour',
						now() - interval '1 hour', now() + interval '23 hours', 'legion-legion-legion-208-implementer')`, rootIssue); err != nil {
					t.Fatalf("open the retro that keeps %s's pod live: %v", rootIssue, err)
				}
			}
			request := PodReleaseRequest{Issue: rootIssue, PodUID: "pod-a", By: PauseActor{Kind: PauseByOperator},
				Reason: "The person read the reader evidence and lets the workspace go.", OutOfWorkflow: record.OutOfWorkflow}
			if tc.noRule {
				request.OutOfWorkflow = nil
			}
			result, err := st.ConfirmPodRelease(ctx, "legion", request)
			if tc.want == nil {
				if err != nil || !result.Recorded || result.Confirmation.PodUID != "pod-a" || result.PauseStopped != tc.warn {
					t.Fatalf("the confirmation of pod-a = %+v, %v; want it recorded with pause-stop warning %t", result, err, tc.warn)
				}
				again, err := st.ConfirmPodRelease(ctx, "legion", request)
				if err != nil || again.Recorded || again.PauseStopped != tc.warn || !reflect.DeepEqual(again.Confirmation, result.Confirmation) {
					t.Fatalf("the repeat = %+v, %v; want the original confirmation %+v with warning %t", again, err, result.Confirmation, tc.warn)
				}
				return
			}
			if !errors.Is(err, tc.want) || result != (PodReleaseConfirmationResult{}) {
				t.Fatalf("the confirmation of pod-a = %+v, %v; want no result and refusal %v", result, err, tc.want)
			}
			if got := releaseRecordsOf(t, st).Confirmations; len(got) != 0 {
				t.Fatalf("the confirmations after the refusal = %+v, want none", got)
			}
		})
	}
}

// A turn that starts while a confirmation is taken, committed between the confirmation's read of
// the issue's claims and its record (afterConfirmationClaims), on a connection of its own as a
// claim's turn start is written, with no serializer, is a turn after the confirmation's fence. The
// claims in a turn and the fence come from that one read, so the record takes the turn start the
// read found, T0, and the turn's start at T1 ends its authority for an act's read and its use, in
// the turn and after it ends. Two reads, the claims in a turn and then the fence, would record T1
// as the fence, and the confirmation would hold over the turn's work.
func TestATurnThatStartsAsAConfirmationIsTakenEndsIt(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	at := time.Now().UTC().Truncate(time.Microsecond)
	architect := claim.Token("legion-legion-legion-208-architect")
	inPod := &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: architect, Incarnation: "pod-a/1",
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-208", PodUID: "pod-a", Container: "roles", Generation: 1}}
	if err := st.PutClaim(ctx, supervise.Claim{Token: architect, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle, Locator: inPod}); err != nil {
		t.Fatal(err)
	}
	t0, t1 := at.Add(-time.Hour), at.Add(time.Minute)
	if _, err := st.Pool().Exec(ctx, `update claims set last_turn_start = $2, last_turn_end = $3 where token = $1`,
		string(architect), t0, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at, PodReleaseIdleRelease)); err != nil {
		t.Fatal(err)
	}
	turnStarted := false
	st.afterConfirmationClaims = func(context.Context) {
		turnStarted = true
		if _, err := st.Pool().Exec(context.Background(), `update claims set state = 'working', last_turn_start = $2 where token = $1`,
			string(architect), t1); err != nil {
			t.Errorf("start the architect's turn as the confirmation is taken: %v", err)
		}
	}
	result, err := st.ConfirmPodRelease(ctx, "legion", PodReleaseRequest{Issue: rootIssue, PodUID: "pod-a",
		By: PauseActor{Kind: PauseByOperator}, Reason: "The person read the reader evidence and lets the workspace go."})
	confirmed, recorded := result.Confirmation, result.Recorded
	if err != nil || !recorded || !turnStarted {
		t.Fatalf("the confirmation recorded %t, %v, with the turn started between its read of the claims and its record %t; want it recorded after that read found the architect idle",
			recorded, err, turnStarted)
	}
	if !confirmed.TurnStart.Equal(t0) {
		t.Errorf("the confirmation's fence is the turn start %s, want %s, the one its read of the claims found: the turn that started at %s after that read is past the fence",
			confirmed.TurnStart, t0, t1)
	}
	holdsNone := func(when string) {
		t.Helper()
		if now, holds, err := st.PodReleaseConfirmationNow(ctx, "legion", rootIssue, "pod-a"); err != nil || holds {
			t.Errorf("%s: the confirmation an act over pod-a reads = %+v, holds %t, %v; want none to hold: the turn that started as it was taken ends it", when, now, holds, err)
		}
		if used, err := st.UsePodReleaseConfirmation(ctx, "legion", rootIssue, "pod-a", confirmed.ID, PodReleaseIdleRelease, at.Add(time.Hour)); err != nil || used {
			t.Errorf("%s: the use of confirmation %d = %t, %v; want none", when, confirmed.ID, used, err)
		}
	}
	holdsNone("in the turn")
	if _, err := st.Pool().Exec(ctx, `update claims set state = 'idle', last_turn_end = $2 where token = $1`, string(architect), t1.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	holdsNone("after the turn")
}
