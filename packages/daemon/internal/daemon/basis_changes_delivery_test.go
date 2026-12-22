package daemon

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A person's changes request on the version of an ancestor's document that a step of a root
// stands open on is told to the root's architect and, keyed by the ancestor, to the ancestor's
// architect (workflow's tellBasisChanges, dispatch://INFRA-3320 R3), and the ancestor's copy is
// told only while it is still the person's word (dispatch://INFRA-3136/spec R2). That copy names
// the ancestor's own document and carries Dispatch's mark of the review and the document reviewed,
// so the workflow asks it of the ancestor's gates before it queues it, and the delivery asks again
// of the gates as they stand when it runs (readNoticeTree's stillOwed). The root's copy names the
// document of another issue than the root, which no gate of the root holds, so it stands however
// the person's word on the ancestor's document has moved, and it is told.
//
// LEGION-208's spec step stands open on the person's approval of version 3 of LEGION-100's
// document, which LEGION-100's own spec gate holds, and both trees run. A copy Envoy has already
// kept cannot be withdrawn by the daemon. A later approval stops new sends of that copy; if no
// session takes it by its original bound, the fallback reports supersession, not the old request.
// An approval before the ancestor copy's first attempt or before it is queued needs no fallback.
func TestTheAncestorsCopyOfABasisChangesRequestIsToldOnlyWhileItStands(t *testing.T) {
	t.Parallel()
	asked := basisSeedApprovedAt.Add(time.Hour)
	changes := intake.DispatchArtifact{Key: basisSeedAncestor, ArtifactID: basisSeedDoc, Kind: intake.DispatchArtifactChangesRequested, Version: 3,
		Reason: "name the rollback path", Actor: basisSeedPerson, Mark: record.EventMark{Seq: 45, At: asked}}
	newer := intake.DispatchArtifact{Key: basisSeedAncestor, ArtifactID: basisSeedDoc, Kind: intake.DispatchArtifactVersion, Version: 4,
		Mark: record.EventMark{Seq: 50, At: asked.Add(time.Hour)}}
	approved := intake.DispatchArtifact{Key: basisSeedAncestor, ArtifactID: basisSeedDoc, Kind: intake.DispatchArtifactApproved, Version: 4,
		Actor: basisSeedPerson, Mark: record.EventMark{Seq: 51, At: asked.Add(2 * time.Hour)}}
	// Every copy names version 3 of the ancestor's document, the person, the review's mark and the
	// document reviewed; the reason, which names the root's step, is other tests' to read.
	want := record.Notice{Kind: "basis-changes-requested", Role: claim.RoleArchitect, Version: 3, Actor: "user:alice",
		Ref: "dispatch://LEGION-100/spec", Review: changes.Mark, Artifact: basisSeedDoc}
	const supersededAtDelivery = "outbox changes request finished without publishing: the person's approval followed it"
	const supersededAtQueue = "workflow: the person's approval followed the changes request on the ancestor's document, so its architect is not told it"
	for _, tc := range []struct {
		name string
		// waited facts follow the first attempt at the root's copy. deferAncestor leaves the
		// ancestor's copy unraised during that attempt.
		queued, waited                  []intake.Fact
		queuedOnAncestor, deferAncestor bool
		toldAncestor                    bool
	}{
		{name: "the person approved a later version while the ancestor's copy waited",
			queued: []intake.Fact{changes}, waited: []intake.Fact{newer, approved}, queuedOnAncestor: true},
		{name: "the person approved after queueing but before the ancestor's first attempt",
			queued: []intake.Fact{changes}, waited: []intake.Fact{newer, approved}, queuedOnAncestor: true, deferAncestor: true},
		{name: "the person's approval of a later version reached the daemon before the changes request",
			queued: []intake.Fact{newer, approved, changes}},
		{name: "no approval followed the request",
			queued: []intake.Fact{changes}, queuedOnAncestor: true, toldAncestor: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newBasisSeedRig(t)
			rig.openOnBasis(basisSeedRoot, basisSeedRootDoc)
			putOutboxGate(t, rig.pool, rig.records, record.DesignGate{Issue: basisSeedAncestor, Step: record.DesignStepSpec, ArtifactID: basisSeedDoc,
				LatestVersion: 3, ApprovedVersion: new(3), ApprovedMark: basisSeedBasis(3).Approval, EverOpened: true})
			steps := config.DesignGateRootIssues.Steps()
			var workflowLog bytes.Buffer
			engine := workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps},
				slog.New(slog.NewTextHandler(&workflowLog, nil)), workflowtest.Core)
			applyFacts(t, rig.pool, engine, tc.queued)

			root, ancestor := basisChangesRows(t, rig.pool, basisSeedRoot), basisChangesRows(t, rig.pool, basisSeedAncestor)
			if len(root) != 1 {
				t.Fatalf("%d basis-changes-requested rows queued on the root, want one", len(root))
			}
			wantOnAncestor := 0
			if tc.queuedOnAncestor {
				wantOnAncestor = 1
			}
			if len(ancestor) != wantOnAncestor {
				t.Fatalf("%d basis-changes-requested rows queued on the ancestor, want %d", len(ancestor), wantOnAncestor)
			}
			queued := slices.Concat(root, ancestor)
			for _, row := range queued {
				got := row.notice
				got.Reason = ""
				if !reflect.DeepEqual(got, want) {
					t.Errorf("the workflow queued row %d naming version %d, actor %q, ref %q, review %+v and document %q, want %d, %q, %q, %+v and %q",
						row.id, got.Version, got.Actor, got.Ref, got.Review, got.Artifact, want.Version, want.Actor, want.Ref, want.Review, want.Artifact)
				}
			}
			refused := textLines(workflowLog.String(), supersededAtQueue)
			switch {
			case tc.queuedOnAncestor && len(refused) != 0:
				t.Fatalf("the workflow logged %q, want no such line: it queued the ancestor's copy", refused)
			case !tc.queuedOnAncestor && (len(refused) != 1 || !strings.Contains(refused[0], "issue=LEGION-208") ||
				!strings.Contains(refused[0], "ancestor=LEGION-100") || !strings.Contains(refused[0], "version=3 approved=4")):
				t.Fatalf("the workflow logged %q, want one line naming the root, the ancestor, the version reviewed and the version approved", refused)
			}

			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			for _, key := range []string{basisSeedRoot, basisSeedAncestor} {
				if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: mustClaimToken(t, key, claim.RoleArchitect), Project: "legion", Tree: key, Issue: key,
					Role: claim.RoleArchitect, State: supervise.StateWorking}, ""); err != nil {
					t.Fatalf("create the architect claim of %s: %v", key, err)
				}
			}
			publisher := &holderPublisher{}
			registerProjectControllerAs(t, rig.pool.Config().ConnString(), "legion", "ses-controller")
			publisher.holds(legionController, "ses-controller")
			rootTopic, ancestorTopic := architectTopic(t, basisSeedRoot), architectTopic(t, basisSeedAncestor)
			publisher.setAbsent(rootTopic, ancestorTopic)
			var logged bytes.Buffer
			clock := time.Now().UTC().Truncate(time.Millisecond).Add(time.Millisecond)
			raisedAt := clock
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: rig.pool, dispatchProject: "LEGION", records: rig.records,
				notices: publisher, supervisor: sup, trees: outboxTreeStore(t, rig.pool), project: "legion", gatedSteps: steps, now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
			outputs := captureNoticeOutputs(t, runner)
			type copyTo struct {
				issue, topic string
				queuedRow
				takes bool
			}
			copies := []copyTo{{issue: basisSeedRoot, topic: rootTopic, queuedRow: root[0], takes: true}}
			if tc.queuedOnAncestor && !tc.deferAncestor {
				copies = append(copies, copyTo{issue: basisSeedAncestor, topic: ancestorTopic, queuedRow: ancestor[0], takes: tc.toldAncestor})
			}
			run := func(row record.OutboxRow) {
				t.Helper()
				if err := runner.runRow(ctx, row); err != nil {
					t.Fatalf("run notice %d of %s: %v", row.ID, row.Issue, err)
				}
			}
			pass := func() {
				t.Helper()
				due, err := runner.listDue(ctx, "", []record.OutboxKind{record.OutboxKindNotice}, clock)
				if err != nil {
					t.Fatalf("list due notices: %v", err)
				}
				for _, row := range due {
					run(row)
				}
			}
			for _, copy := range copies {
				run(record.OutboxRow{ID: copy.id, Issue: copy.issue, Kind: record.OutboxKindNotice})
				if _, held := outboxRowOf(t, rig.pool, copy.id); !held {
					t.Fatalf("the notice %d for %s finished before its architect took it", copy.id, copy.issue)
				}
			}
			kept := publisher.keptCopies()
			if _, published := publisher.snapshot(); len(published) != 0 || len(kept) != len(copies) {
				t.Fatalf("with neither architect holding its role, Envoy stored %+v and kept %+v; want the %d held copies only", published, kept, len(copies))
			}
			for i, copy := range copies {
				p := kept[i]
				if key := rowKey(t, rig.pool, copy.id); p.topic != copy.topic || p.key != key || !reflect.DeepEqual(p.payload, copy.notice) {
					t.Fatalf("Envoy kept %+v, want notice %d under %s for %s with the queued review", p, copy.id, key, copy.topic)
				}
			}

			applyFacts(t, rig.pool, engine, tc.waited)
			if gate := rig.gate(); !gate.OnBasis() || gate.ArtifactID != basisSeedRootDoc ||
				gate.LatestVersion != 4 || gate.Basis.Version != 3 || gate.Basis.Issue != basisSeedAncestor {
				t.Fatalf("the root's step = %+v, want it still open on its own version 4 and the ancestor's approval of version 3", gate)
			}
			publisher.setAbsent()
			clock = clock.Add(time.Minute)
			pass()
			if got := publisher.keptCopies(); len(got) != len(kept) {
				t.Fatalf("Envoy kept another copy: %+v, want only the original %+v", got, kept)
			}
			_, delivered := publisher.snapshot()
			for _, published := range delivered {
				notice, ok := published.payload.(record.Notice)
				if published.topic != ancestorTopic || !ok || notice.Kind == want.Kind {
					t.Fatalf("Envoy stored %+v after the wait; want only other notices to the ancestor, no new basis copy or relay", published)
				}
				takePublishedNotice(t, runner, published, clock)
			}
			for i, copy := range copies {
				if copy.takes {
					takePublishedNotice(t, runner, kept[i], clock)
				}
			}
			pass()
			for _, copy := range copies {
				if _, held := outboxRowOf(t, rig.pool, copy.id); held == copy.takes {
					t.Fatalf("notice %d of %s is held %t after take=%t, want only the untaken copy held", copy.id, copy.issue, held, copy.takes)
				}
			}
			outputs.requireCount(t, basisSeedAncestor, 0)
			if posts := outputs.board.postsOn(basisSeedRoot); len(posts) != 0 {
				t.Fatalf("the root's notice was written on its issue instead of taken: %q", posts)
			}

			if tc.queuedOnAncestor && !tc.deferAncestor && !tc.toldAncestor {
				id := ancestor[0].id
				alertKey := fmt.Sprintf("legion/LEGION/outbox/%d/%d", id, rowCreatedAt(t, rig.pool, id).UnixMicro())
				clock = raisedAt.Add(noticeBound)
				pass()
				posts := outputs.requireCount(t, basisSeedAncestor, 1)
				const superseded = "The changes request for version 3 was superseded by approval of version 4."
				neutral := func(text string) bool {
					return strings.Contains(text, superseded) && !strings.Contains(text, "requested changes on version 3") &&
						!strings.Contains(text, changes.Reason)
				}
				_, alerts := outputs.alerts.state()
				if !strings.Contains(posts[0], record.MessageMarker(id)) || !neutral(posts[0]) ||
					alertsKeyed(outputs.alerts, id) != 1 || alerts[0]["key"] != alertKey || !neutral(alerts[0]["instructions"]) {
					t.Fatalf("expired ancestor copy: issue post %q, alerts %+v; want one neutral supersession report in each and alert key %s", posts, alerts, alertKey)
				}
			}
			if _, stored := publisher.snapshot(); len(stored) != len(delivered) || len(publisher.keptCopies()) != len(kept) {
				t.Fatalf("the receipt or expiry caused a new publish: started with stored %+v, kept %+v; now stored %+v, kept %+v", delivered, kept, stored, publisher.keptCopies())
			}
			left := func() int {
				return outboxRowsOfKind(t, rig.pool, basisSeedRoot, record.OutboxKindNotice) +
					outboxRowsOfKind(t, rig.pool, basisSeedAncestor, record.OutboxKindNotice)
			}
			if rows := left(); rows != 0 {
				t.Fatalf("%d notice rows of the root and the ancestor left, want every row finished; log %s", rows, logged.String())
			}
			if rows := outboxRowsOfKindAnywhere(t, rig.pool, record.OutboxKindControllerNotice); rows != 0 {
				t.Fatalf("%d controller notices queued, want no relay of a basis changes request", rows)
			}
			dropped := textLines(logged.String(), supersededAtDelivery)
			var basisDropped []string
			for _, line := range dropped {
				for _, row := range queued {
					if strings.Contains(line, fmt.Sprintf("row=%d ", row.id)) {
						basisDropped = append(basisDropped, line)
					}
				}
			}
			if !tc.deferAncestor {
				if len(basisDropped) != 0 {
					t.Fatalf("logged %q, want no basis-changes-requested row finished without publishing", basisDropped)
				}
				return
			}
			line := fmt.Sprintf("row=%d issue=LEGION-100 version=3 approved=4", ancestor[0].id)
			if len(basisDropped) != 1 || !strings.Contains(basisDropped[0], line) || !strings.Contains(basisDropped[0], "level=INFO") {
				t.Fatalf("logged %q, want one Info line naming %s", basisDropped, line)
			}
		})
	}
}

// basisChangesRows is every basis-changes-requested notice row the outbox holds keyed by issue,
// oldest first: its id and the notice it carries.
func basisChangesRows(t *testing.T, pool *store.Pool, issue string) []queuedRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, kind, issue, payload from outbox
		where kind = $1 and issue = $2 and payload->>'kind' = 'basis-changes-requested' order by id`, string(record.OutboxKindNotice), issue)
	if err != nil {
		t.Fatalf("read the basis-changes-requested rows of %s: %v", issue, err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var out record.OutboxRow
		return out, row.Scan(&out.ID, &out.Kind, &out.Issue, &out.Payload)
	})
	if err != nil {
		t.Fatalf("scan the basis-changes-requested rows of %s: %v", issue, err)
	}
	var notices []queuedRow
	for _, row := range queued {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode notice row %d: %v", row.ID, err)
		}
		notice, ok := payload.(record.Notice)
		if !ok {
			t.Fatalf("notice row %d carries %T, want a record.Notice", row.ID, payload)
		}
		notices = append(notices, queuedRow{id: row.ID, notice: notice})
	}
	return notices
}
