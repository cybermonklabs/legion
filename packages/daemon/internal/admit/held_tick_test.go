package admit

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/projection"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func registerControllerFor(t *testing.T, pool *pgxpool.Pool, project string) {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := st.MintController(ctx, token, []byte("capability"))
	if err != nil {
		t.Fatalf("mint the controller capability of %s: %v", project, err)
	}
	if ok, err := st.RegisterController(ctx, token, generation, "ses-"+project, []byte("secret"), time.Now(), 0); err != nil || !ok {
		t.Fatalf("register the controller of %s = %t, %v", project, ok, err)
	}
}

func tickNoticeOf(t *testing.T, pool *pgxpool.Pool, project string) (record.ControllerNotice, string) {
	t.Helper()
	var row record.OutboxRow
	err := pool.QueryRow(context.Background(),
		`select id, kind, issue, payload from outbox where kind = $1 and issue = $2 order by id`,
		string(record.OutboxKindControllerNotice), project).Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload)
	if err != nil {
		t.Fatalf("read the controller notice of %s: %v", project, err)
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("the controller notice of %s does not pass the validator: %v", project, err)
	}
	notice, ok := payload.(record.ControllerNotice)
	if !ok {
		t.Fatalf("the controller notice of %s decoded to %T, want a controller notice", project, payload)
	}
	if notice.Kind != record.TickNotice {
		t.Fatalf("the controller notice of %s is a %s, want the tick", project, notice.Kind)
	}
	return notice, string(row.Payload)
}

func TestTheTickNoticeCarriesTheHeldIssues(t *testing.T) {
	t.Parallel()
	const parked, parkedMember = "LEGION-PARKED", "LEGION-PARKED-MEMBER"
	const gated, gatedChild = "LEGION-GATED", "LEGION-GATED-CHILD"
	const triaged, triagedMember = "LEGION-TRIAGED", "LEGION-TRIAGED-MEMBER"
	const blockedRoot, blocker = "LEGION-BLOCKED", "LEGION-BLOCKER"
	const otherProject, otherRoot = "OPS", "OPS-1"

	pool := migratedPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	admission := newAdmission(t, 2, log)
	admission.ReportCapabilities(func() []string { return []string{"secrets"} })
	registerController(t, pool)

	member := func(key, tree string, at phase.Phase, status string) record.Issue {
		parent := tree
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testProject, Title: key, Tree: tree, Parent: &parent, Phase: at, Generation: 1,
			Status: status, Rank: "M", HandedOver: true}
	}

	putIssue(t, pool, record.Issue{Key: parked, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: parked, Tree: parked, Phase: phase.Admitted, Generation: 1,
		Status: "backlog", Rank: "A", HandedOver: true})
	seedLifecycle(t, pool, parked)
	putIssue(t, pool, member(parkedMember, parked, phase.Admitted, "todo"))
	seedSlotted(t, pool, gated, "B")
	putIssue(t, pool, member(gatedChild, gated, phase.Admitted, "todo"))
	approved := 1
	putIssue(t, pool, record.Issue{Key: triaged, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: triaged, Tree: triaged, Phase: phase.Done, Generation: 1,
		Status: "triage", Rank: "E", HandedOver: true})
	seedGate(t, pool, record.DesignGate{Issue: triaged, ArtifactID: "artifact-triaged", LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true})
	putIssue(t, pool, member(triagedMember, triaged, phase.Admitted, "todo"))
	seedWaiting(t, pool, blockedRoot, "D")
	seedMirror(t, pool, blockedRoot, "todo", blocker)
	seedMirror(t, pool, blocker, "in_progress")

	tick(t, pool, admission, "tick-held")

	notice, _ := tickNoticeOf(t, pool, testProject)
	notice.Slots = nil
	want := record.ControllerNotice{
		Kind:             record.TickNotice,
		OpenCapabilities: []string{"secrets"},
		Blocked:          []record.BlockedIssue{{Issue: blockedRoot, BlockedBy: []string{blocker}}},
		Held: []record.HeldIssue{
			{Issue: gatedChild, Reason: record.HeldDesignGate, HeldBy: []string{gated}},
			{Issue: parkedMember, Reason: record.HeldTreeParked, HeldBy: []string{parked}},
			{Issue: triagedMember, Reason: record.HeldUnclassified},
		},
	}
	if !reflect.DeepEqual(notice, want) {
		t.Fatalf("the tick notice = %#v, want %#v: one held row for each issue nothing starts, beside the open capabilities and the blocked rows", notice, want)
	}

	var held map[string]record.HeldReason
	inTx(t, pool, func(tx pgx.Tx) {
		state, err := projection.Project(context.Background(), projection.Inputs{
			Tx: tx, Store: record.NewStore(), Project: testProject,
			Steps: admission.engine.GatedSteps(), Now: fixedNow,
		})
		if err != nil {
			t.Fatalf("project the state: %v", err)
		}
		held = make(map[string]record.HeldReason, len(state.Admission.Held))
		for _, row := range state.Admission.Held {
			held[row.Issue] = row.Reason
		}
	})
	for _, row := range notice.Held {
		if got := held[row.Issue]; got != row.Reason {
			t.Fatalf("the state holds %s for %q and the tick for %q: one issue reads one word wherever it is read", row.Issue, got, row.Reason)
		}
	}

	other := newAdmissionForProject(t, otherProject, 1, nil, log)
	registerControllerFor(t, pool, otherProject)
	seedSlottedForProject(t, pool, otherProject, otherRoot, "A")

	tick(t, pool, other, "tick-other")

	otherNotice, otherPayload := tickNoticeOf(t, pool, otherProject)
	if len(otherNotice.Held) != 0 || len(otherNotice.Blocked) != 0 {
		t.Fatalf("the tick of a project holding nothing = %#v, want neither held nor blocked rows", otherNotice)
	}
	for _, field := range []string{`"held"`, `"blocked"`} {
		if strings.Contains(otherPayload, field) {
			t.Fatalf("the tick of a project holding nothing carries %s: %s", field, otherPayload)
		}
	}
}
