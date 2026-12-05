package record

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// conversionClaim records the claim of role on issue of the project whose claim token is project as
// a release left it: in tree, bound to that tree's epoch treeEpoch and to the issue's epoch
// issueEpoch, in state, running in the Sandbox pod pod ("" for no locator).
func conversionClaim(t *testing.T, st *store.Store, project, issue string, role claim.Role, tree string, treeEpoch, issueEpoch int,
	state, pod string) claim.Token {
	t.Helper()
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	var locator any
	if pod != "" {
		locator = fmt.Sprintf(`{"runtime":"sandbox","sandbox":{"podUid":%q}}`, pod)
	}
	if _, err := st.Pool().Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by, tree_epoch, issue_epoch, locator)
		values ($1, $2, $3, $4, $5, 1, $6, $7, $8, 0, 0, 0, 0, '', $9, $10, $11::jsonb)`,
		string(token), project, tree, issue, string(role), "ses-"+string(token), "/sessions/"+string(token)+".jsonl", state, treeEpoch,
		issueEpoch, locator); err != nil {
		t.Fatalf("record the claim %s: %v", token, err)
	}
	return token
}

// conversionRows is each row query answers on st, as text, in the query's order.
func conversionRows(t *testing.T, st *store.Store, query string) []string {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(), query)
	if err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	return lines
}

// A conversion run again after a rollback gives each issue whose claims the release before started
// in between the lifecycle a launch of them checks (OpenIssueLifecyclesOfLiveClaims, the daemon's
// step 8): that release writes no issue lifecycle and inserts its claims at issue_epoch 0, and the
// migration that opened them at the upgrade runs once. The store holds what the roll forward finds:
// LEGION-1, whose lifecycle this release opened and whose architect it bound before the rollback;
// LEGION-2, a root the release before started in between, its tree's lifecycle open and its
// architect working at epoch 0; LEGION-3, whose cleanup this release confirmed before the rollback
// and which the release before started again under its tree's next epoch, its architect still
// bound to the confirmed epoch; LEGION-6, whose cleanup this release reserved and had not
// confirmed, and which the release before started again, its architect bound to the reserved
// epoch; LEGION-4, working under a tree whose cleanup the release before reserved, which the
// conversion's step 5 decides; LEGION-7, working under an open tree with its implementer bound to
// a tree epoch whose cleanup the release before reserved, which that step decides too; and
// LEGION-5, whose one claim retired. Before the step a launch of LEGION-2's, LEGION-3's and
// LEGION-6's architects is refused: unbound, closed and reserved. After it, LEGION-2 stands at
// epoch one and LEGION-3 and LEGION-6 at their next epochs, each architect bound to it, each of
// those architects and LEGION-1's launches, LEGION-4's architect still does not, LEGION-4,
// LEGION-5 and LEGION-7 have no lifecycle, and a second run opens and binds nothing.
func TestARollForwardOpensTheLifecycleOfEachIssueTheReleaseBeforeStarted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	for what, statement := range map[string]string{
		"open the trees' lifecycles": `insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started) values
			('legion', 'LEGION-1', 1, 'workflow', false), ('legion', 'LEGION-2', 1, 'workflow', false),
			('legion', 'LEGION-3', 2, 'workflow', false), ('legion', 'LEGION-4', 1, 'workflow', true),
			('legion', 'LEGION-5', 1, 'workflow', false), ('legion', 'LEGION-6', 1, 'workflow', false),
			('legion', 'LEGION-7', 1, 'workflow', false), ('legion', 'LEGION-70', 1, 'workflow', true)`,
		"keep the issue lifecycles this release left": `insert into issue_lifecycles (project, issue, epoch, authority, cleanup_started,
			cleanup_confirmed_at) values ('legion', 'LEGION-1', 1, 'workflow', false, null), ('legion', 'LEGION-3', 1, 'workflow', true, now()),
			('legion', 'LEGION-6', 1, 'workflow', true, null)`,
	} {
		if _, err := st.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	kept := conversionClaim(t, st, "legion", "LEGION-1", claim.RoleArchitect, "LEGION-1", 1, 1, "working", "")
	started := conversionClaim(t, st, "legion", "LEGION-2", claim.RoleArchitect, "LEGION-2", 1, 0, "working", "")
	restarted := conversionClaim(t, st, "legion", "LEGION-3", claim.RoleArchitect, "LEGION-3", 2, 1, "working", "")
	reserved := conversionClaim(t, st, "legion", "LEGION-4", claim.RoleArchitect, "LEGION-4", 1, 0, "working", "")
	conversionClaim(t, st, "legion", "LEGION-5", claim.RoleArchitect, "LEGION-5", 1, 0, "retired", "")
	resumed := conversionClaim(t, st, "legion", "LEGION-6", claim.RoleArchitect, "LEGION-6", 1, 1, "working", "")
	conversionClaim(t, st, "legion", "LEGION-7", claim.RoleArchitect, "LEGION-7", 1, 0, "working", "")
	conversionClaim(t, st, "legion", "LEGION-7", claim.RoleImplementer, "LEGION-70", 1, 0, "suspended", "")

	// launches is the refusal of a launch of each claim not retired (the store's CheckLaunch), nil
	// for one that launches.
	launches := func() map[claim.Token]error {
		t.Helper()
		claims, err := st.Claims(ctx)
		if err != nil {
			t.Fatalf("read the claims: %v", err)
		}
		refusals := map[claim.Token]error{}
		for _, c := range claims {
			if c.State != supervise.StateRetired {
				refusals[c.Token] = st.CheckLaunch(ctx, c)
			}
		}
		return refusals
	}
	before := launches()
	for _, token := range []claim.Token{started, restarted, resumed} {
		if before[token] == nil {
			t.Fatalf("the claim %s launches before the step, want it refused: the case's premise", token)
		}
	}

	open := func() int64 {
		t.Helper()
		var opened int64
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			opened, err = OpenIssueLifecyclesOfLiveClaims(ctx, tx, "LEGION")
			must(t, err)
		})
		return opened
	}
	if opened := open(); opened != 3 {
		t.Fatalf("the step opened %d lifecycles, want 3: LEGION-2's first and LEGION-3's and LEGION-6's next", opened)
	}
	const lifecyclesRead = `select concat_ws(' ', issue, epoch, authority, cleanup_started, cleanup_confirmed_at is not null)
		from issue_lifecycles where project = 'legion' order by issue`
	const epochsRead = `select concat_ws(' ', issue, issue_epoch) from claims where project = 'legion' order by issue`
	lifecycles, epochs := conversionRows(t, st, lifecyclesRead), conversionRows(t, st, epochsRead)
	if want := []string{"LEGION-1 1 workflow f f", "LEGION-2 1 workflow f f", "LEGION-3 2 workflow f f", "LEGION-6 2 workflow f f"}; !slices.Equal(lifecycles, want) {
		t.Fatalf("the issue lifecycles read %q after the step (epoch, authority, reserved, confirmed), want %q", lifecycles, want)
	}
	if want := []string{"LEGION-1 1", "LEGION-2 1", "LEGION-3 2", "LEGION-4 0", "LEGION-5 0", "LEGION-6 2", "LEGION-7 0", "LEGION-7 0"}; !slices.Equal(epochs, want) {
		t.Fatalf("the claims are bound to %q after the step, want %q", epochs, want)
	}
	after := launches()
	for _, token := range []claim.Token{kept, started, restarted, resumed} {
		if err := after[token]; err != nil {
			t.Fatalf("a launch of %s after the step is refused: %v", token, err)
		}
	}
	if after[reserved] == nil {
		t.Fatalf("a launch of %s, under a tree whose cleanup the release before reserved, goes ahead after the step, want it left to step 5", reserved)
	}

	if opened := open(); opened != 0 {
		t.Fatalf("a second run opened %d lifecycles, want none", opened)
	}
	if again := conversionRows(t, st, lifecyclesRead); !slices.Equal(again, lifecycles) {
		t.Fatalf("a second run left the lifecycles %q, want %q", again, lifecycles)
	}
	if again := conversionRows(t, st, epochsRead); !slices.Equal(again, epochs) {
		t.Fatalf("a second run left the claims bound to %q, want %q", again, epochs)
	}
}

// A roll forward names the cleanup of each issue that this release reserved under the workflow's
// authority before the rollback and that nothing is left to finish (StrandedIssueCleanups, the
// daemon's step 8): the release before ran the reservation's issue_suspend row as its own
// suspension, which confirms nothing. LEGION-1 is such an issue. LEGION-2's reservation still has
// its issue_suspend row, which finishes it; LEGION-3's is the operator's, which the operator's
// close finishes; LEGION-4's cleanup confirmed; LEGION-5's lifecycle is open; and OTHER-1 is
// another project's. Only LEGION-1 is named.
func TestAStrandedIssueCleanupIsNamedToBeQueuedAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	for what, statement := range map[string]string{
		"keep the issue lifecycles this release left": `insert into issue_lifecycles (project, issue, epoch, authority, cleanup_started,
			cleanup_confirmed_at) values ('legion', 'LEGION-1', 1, 'workflow', true, null), ('legion', 'LEGION-2', 1, 'workflow', true, null),
			('legion', 'LEGION-3', 1, 'operator', true, null), ('legion', 'LEGION-4', 1, 'workflow', true, now()),
			('legion', 'LEGION-5', 1, 'workflow', false, null), ('other', 'OTHER-1', 1, 'workflow', true, null)`,
		"queue the cleanup that still stands": `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('issue_suspend', 'LEGION-2', '{"tree":"LEGION-2","generation":1,"treeGeneration":1}'::jsonb, 0, now(), '')`,
	} {
		if _, err := st.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	var stranded []ReservedIssue
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		stranded, err = StrandedIssueCleanups(ctx, tx, "LEGION")
		must(t, err)
	})
	if want := []ReservedIssue{{Issue: "LEGION-1", Authority: treelifecycle.AuthorityWorkflow}}; !slices.Equal(stranded, want) {
		t.Fatalf("the stranded cleanups are %+v, want %+v", stranded, want)
	}
}

// The conversion's first step moves the pod of each suspension and teardown the release before
// queued to readPodUid before it stamps the fence (StampReleaseBeforeFences): that release's podUid
// on these rows is the pod a launcher's clean read named, which this release reads as ReadPodUID,
// and podUid is the pod the row acts on, the fence's. LEGION-1 runs at generation 3 in the Sandbox
// pod pod-uid-1. Its suspension and its teardown queued after a launcher's read name pod-read-1 and
// pod-read-2; after the step each reads that pod as its read pod and pod-uid-1 as its pod, with the
// run and the entry its issue stands at. A suspension queued with no read pod takes the fence's pod
// alone; a suspension this release queued, whose podUid is its fence, is left as it is; and a row
// of another project is not touched. Negative control, run when this was written: with the move
// left out, the two rows read pod-read-1 and pod-read-2 as their pods and no read pod.
func TestTheFirstBootMovesAQueuedTeardownsReadPod(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-1")
	inTx(t, st, func(tx pgx.Tx) { must(t, records.PutIssue(ctx, tx, issue)) })
	conversionClaim(t, st, "legion", issue.Key, claim.RoleImplementer, issue.Key, 1, 1, "working", "pod-uid-1")
	queued := []struct {
		name, issue string
		kind        OutboxKind
		payload     string
		want        OutboxPayload
	}{
		{name: "a suspension a launcher's read let through", issue: issue.Key, kind: OutboxKindIssueSuspend,
			payload: `{"tree":"LEGION-1","generation":3,"treeGeneration":3,"podUid":"pod-read-1"}`,
			want:    IssueSuspend{Tree: "LEGION-1", Generation: 3, TreeGeneration: 3, Entry: 1, PodUID: "pod-uid-1", ReadPodUID: "pod-read-1"}},
		{name: "a teardown a launcher's read let through", issue: issue.Key, kind: OutboxKindIssueRelease,
			payload: `{"tree":"LEGION-1","generation":3,"treeGeneration":3,"podUid":"pod-read-2"}`,
			want:    IssueRelease{Tree: "LEGION-1", Generation: 3, TreeGeneration: 3, Entry: 1, PodUID: "pod-uid-1", ReadPodUID: "pod-read-2"}},
		{name: "a suspension with no read", issue: issue.Key, kind: OutboxKindIssueSuspend,
			payload: `{"tree":"LEGION-1","generation":3,"treeGeneration":3}`,
			want:    IssueSuspend{Tree: "LEGION-1", Generation: 3, TreeGeneration: 3, Entry: 1, PodUID: "pod-uid-1"}},
		{name: "this release's suspension", issue: issue.Key, kind: OutboxKindIssueSuspend,
			payload: `{"tree":"LEGION-1","generation":3,"treeGeneration":3,"entry":1,"podUid":"pod-uid-0"}`,
			want:    IssueSuspend{Tree: "LEGION-1", Generation: 3, TreeGeneration: 3, Entry: 1, PodUID: "pod-uid-0"}},
		{name: "another project's teardown", issue: "OTHER-1", kind: OutboxKindIssueRelease,
			payload: `{"tree":"OTHER-1","generation":1,"treeGeneration":1,"podUid":"pod-read-3"}`,
			want:    IssueRelease{Tree: "OTHER-1", Generation: 1, TreeGeneration: 1, PodUID: "pod-read-3"}},
	}
	ids := make([]int64, len(queued))
	for i, q := range queued {
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3::jsonb, 0, $4, '') returning id`, string(q.kind), q.issue, q.payload, time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)).Scan(&ids[i]); err != nil {
			t.Fatalf("queue %s: %v", q.name, err)
		}
	}

	inTx(t, st, func(tx pgx.Tx) {
		_, err := StampReleaseBeforeFences(ctx, tx, records, "LEGION")
		must(t, err)
	})

	for i, q := range queued {
		var payload []byte
		if err := st.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, ids[i]).Scan(&payload); err != nil {
			t.Fatalf("read %s: %v", q.name, err)
		}
		got, err := DecodeOutboxPayload(OutboxRow{ID: ids[i], Kind: q.kind, Issue: q.issue, Payload: json.RawMessage(payload)})
		if err != nil {
			t.Fatalf("decode %s after the step: %v", q.name, err)
		}
		if !reflect.DeepEqual(got, q.want) {
			t.Errorf("%s reads %+v after the step, want %+v: %s", q.name, got, q.want, payload)
		}
	}
}
