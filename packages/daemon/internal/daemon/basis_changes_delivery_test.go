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

func TestTheAncestorsCopyOfABasisChangesRequestIsToldOnlyWhileItStands(t *testing.T) {
	t.Parallel()
	asked := basisSeedApprovedAt.Add(time.Hour)
	changes := intake.DispatchArtifact{Key: basisSeedAncestor, ArtifactID: basisSeedDoc, Kind: intake.DispatchArtifactChangesRequested, Version: 3,
		Reason: "name the rollback path", Actor: basisSeedPerson, Mark: record.EventMark{Seq: 45, At: asked}}
	newer := intake.DispatchArtifact{Key: basisSeedAncestor, ArtifactID: basisSeedDoc, Kind: intake.DispatchArtifactVersion, Version: 4,
		Mark: record.EventMark{Seq: 50, At: asked.Add(time.Hour)}}
	approved := intake.DispatchArtifact{Key: basisSeedAncestor, ArtifactID: basisSeedDoc, Kind: intake.DispatchArtifactApproved, Version: 4,
		Actor: basisSeedPerson, Mark: record.EventMark{Seq: 51, At: asked.Add(2 * time.Hour)}}

	want := record.Notice{Kind: "basis-changes-requested", Role: claim.RoleArchitect, Version: 3, Actor: "user:alice",
		Ref: "dispatch://LEGION-100/spec", Review: changes.Mark, Artifact: basisSeedDoc}
	const supersededAtDelivery = "outbox changes request finished without publishing: the person's approval followed it"
	const supersededAtQueue = "workflow: the person's approval followed the changes request on the ancestor's document, so its architect is not told it"
	for _, tc := range []struct {
		name                            string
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
				clock = raisedAt.Add(noticeBound)
				pass()
				posts := outputs.requireCount(t, basisSeedAncestor, 1)
				const superseded = "The changes request for version 3 was superseded by approval of version 4."
				if !strings.Contains(posts[0], string(ancestor[0].notice.Kind)+": "+superseded) ||
					!strings.Contains(posts[0], record.MessageMarker(id)) ||
					strings.Contains(posts[0], "requested changes on version 3") || strings.Contains(posts[0], changes.Reason) {
					t.Fatalf("expired ancestor copy: issue post %q, want a neutral supersession report for the ancestor's architect from row %d", posts[0], id)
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
