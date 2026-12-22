package record

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testoutbox"
)

func TestEveryInsertOfAnOutboxRowStoresItsLane(t *testing.T) {
	t.Parallel()
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Dir(filepath.Dir(testcheckout.Runfile(file)))
	insert := regexp.MustCompile(`(?i)\binsert\s+into\s+outbox\s*\(`)
	// Each entry names the writer exercised below; EnqueueID uses enqueueOutboxSQL for plain
	// inserts and as the prefix of the gateway-class upsert.
	writers := map[string]int{
		"record/store_outbox_queue.go:EnqueueGatedSteps":        1,
		"record/store_outbox_queue.go:EnqueueProjectController": 1,
		"record/store_outbox_queue.go:EnqueueDesignGates":       1,
		"record/store_outbox_queue.go:EnqueueID":                1,
		"record/store_outbox_queue.go:EnqueueStart":             2,
		"store/idle.go:insertOutboxRow":                         1,
		"store/left_sessions.go:enqueueLeftSessionRelease":      1,
		"store/role_holders.go:EnqueueRoleHolders":              1,
	}
	seen := make(map[string]int)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			ast.Inspect(decl, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				text, err := strconv.Unquote(lit.Value)
				if err != nil {
					return true
				}
				lower := strings.ToLower(text)
				for loc := insert.FindStringIndex(lower); loc != nil; loc = insert.FindStringIndex(lower) {
					lower = lower[loc[1]:]
					end := strings.IndexByte(lower, ')')
					if end < 0 {
						t.Errorf("%s: incomplete outbox insert", fset.Position(lit.Pos()))
						break
					}
					site := strings.TrimPrefix(testoutbox.StatementOwner("internal/"+filepath.ToSlash(rel), decl, lit), "internal/")
					seen[site]++
					if _, ok := writers[site]; !ok {
						t.Errorf("%s: outbox writer has no behavior case", site)
					}
					found := false
					for _, col := range strings.Split(lower[:end], ",") {
						if strings.TrimSpace(col) == "lane" {
							found = true
						}
					}
					if !found {
						t.Errorf("%s: outbox insert omits lane", fset.Position(lit.Pos()))
					}
					lower = lower[end+1:]
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for site, want := range writers {
		if seen[site] != want {
			t.Errorf("%s: found %d inserts, want %d", site, seen[site], want)
		}
	}

	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	now := time.Now().UTC()
	row := func(issue string) OutboxRow {
		r, err := NewOutboxRow(issue, ClaimRelease{Session: "session"}, now)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	assert := func(issue string, kind OutboxKind) {
		t.Helper()
		var lane *string
		if err := st.Pool().QueryRow(ctx, `select lane from outbox where issue = $1 and kind = $2 order by id desc limit 1`, issue, string(kind)).Scan(&lane); err != nil {
			t.Fatal(err)
		}
		if lane == nil || *lane != string(LaneOf(kind)) {
			t.Errorf("%s of %s lane = %v, want %q", kind, issue, lane, LaneOf(kind))
		}
	}
	const stoppedIssue = "LEGION-1014"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.Enqueue(ctx, tx, row("LEGION-1001")))
		r := row("LEGION-1002")
		r.CreatedAt = now
		must(t, records.Enqueue(ctx, tx, r))
		_, err := records.EnqueueID(ctx, tx, row("LEGION-1003"))
		must(t, err)
		start, err := NewOutboxRow("LEGION-1004", SuperviseRequest{Op: "start", Tree: "LEGION-1004", Role: claim.RoleImplementer,
			Phase: phase.Implementing, Generation: 1, Task: "do work", NeedsSlot: true}, now)
		must(t, err)
		_, err = records.EnqueueStart(ctx, tx, start)
		must(t, err)
		issue := seedAt(t, tx, issueFixture(stoppedIssue), phase.Implementing)
		putSuspendedClaim(t, tx, issue.Key, claim.RoleTester, supervise.SuspendedByProjectRelease)
		owed, err := NewOutboxRow(issue.Key, SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester,
			Phase: phase.Testing, Generation: issue.Generation, Task: "Test the change.", NeedsSlot: true}, now)
		must(t, err)
		must(t, records.Enqueue(ctx, tx, owed))
		replacement, err := NewOutboxRow(issue.Key, SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
			Phase: phase.Implementing, Generation: issue.Generation, Task: "Fix the change.", NeedsSlot: true}, now)
		must(t, err)
		_, err = records.EnqueueStart(ctx, tx, replacement)
		must(t, err)
		must(t, records.EnqueueGatedSteps(ctx, tx, GatedStepsPublish{Project: "LEGION", Steps: []DesignStep{DesignStepSpec}}, now))
		must(t, records.EnqueueProjectController(ctx, tx, "LEGION", now))
		must(t, records.EnqueueDesignGates(ctx, tx, DesignGatesPublish{Issue: "LEGION-1005", Gates: []DesignGateDocument{{Step: DesignStepSpec, ArtifactID: "artifact-spec"}}}, now))
		_, err = store.EnqueueRoleHolders(ctx, tx, "legion", "LEGION-1006", now)
		must(t, err)
		// The composed core's three writers (corerun/workflowcore: composed.go's point and its
		// outage's join and end, carry.go's two cap_prompts) reach this one insert through Enqueue;
		// the walk above finds no other outbox insert in internal/.
		for issue, payload := range map[string]OutboxPayload{
			"LEGION-1009": CorePoint{Core: "workflow", Project: "LEGION", ID: 2, Due: now.UnixMilli(),
				Obligation: ObligationRef{Kind: "step", Subject: "LEGION-1009/default/2/implementer/1", Episode: 1}, Point: "work"},
			"LEGION-1010": CoreOutage{Project: "LEGION", Action: "join", Item: 1, Effect: 4,
				Obligation: &ObligationRef{Kind: "step", Subject: "LEGION-1010/default/2/implementer/1", Episode: 1}, LastError: "no start error is recorded"},
			"LEGION-1011": CapPrompt{Role: claim.RoleReviewer, Claim: "legion-legion-legion-1011-reviewer", Body: "Review cap reached."},
			"LEGION-1012": AttestationRecord{Generation: 1, Task: "default", Attester: "checks", Place: 1, SourceHead: "c0de", ReadHead: "d00d", Verdict: "pass"},
			"LEGION-1013": GatewayClass{Issue: "LEGION-1013"},
		} {
			queued, err := NewOutboxRow(issue, payload, now)
			must(t, err)
			must(t, records.Enqueue(ctx, tx, queued))
		}
	})
	for _, issue := range []string{"LEGION-1001", "LEGION-1002", "LEGION-1003"} {
		assert(issue, OutboxKindClaimRelease)
	}
	assert("LEGION-1004", OutboxKindSupervise)
	var stoppedLane *string
	if err := st.Pool().QueryRow(ctx, `select lane from outbox where issue = $1 and kind = 'supervise'
		and payload @> '{"op":"start","role":"tester","ruleResume":true}'::jsonb`, stoppedIssue).Scan(&stoppedLane); err != nil {
		t.Fatalf("read the lane of the tester's release-stopped start: %v", err)
	}
	if want := string(LaneOf(OutboxKindSupervise)); stoppedLane == nil || *stoppedLane != want {
		t.Errorf("the tester's release-stopped start lane = %v, want %q", stoppedLane, want)
	}
	assert("LEGION", OutboxKindGatedStepsPublish)
	assert("LEGION", OutboxKindProjectControllerPublish)
	assert("LEGION-1005", OutboxKindDesignGatesPublish)
	assert("LEGION-1006", OutboxKindRoleHoldersPublish)
	for issue, want := range map[string]struct {
		kind OutboxKind
		lane OutboxLane
	}{
		"LEGION-1009": {OutboxKindCorePoint, LaneCorePoint},
		"LEGION-1010": {OutboxKindCoreOutage, LaneBoard},
		"LEGION-1011": {OutboxKindCapPrompt, LaneRoleMessage},
		"LEGION-1012": {OutboxKindAttestationRecord, LaneRecord},
		"LEGION-1013": {OutboxKindGatewayClass, LaneGatewayClass},
	} {
		if LaneOf(want.kind) != want.lane {
			t.Errorf("%s runs on lane %q, want %q", want.kind, LaneOf(want.kind), want.lane)
		}
		assert(issue, want.kind)
	}

	const issue = "LEGION-1007"
	if _, err := st.OpenTreeLifecycle(ctx, "legion", issue, "workflow"); err != nil {
		t.Fatal(err)
	}
	st.ReleaseLeftSessionClaims(func(string) {})
	c := supervise.Claim{Token: "legion-legion-legion-1007-tester", Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleTester, Generation: 1, State: supervise.StateRegistered, Session: "session-1"}
	must(t, st.PutClaim(ctx, c))
	c.Session = "session-2"
	must(t, st.PutClaim(ctx, c))
	assert(issue, OutboxKindClaimRelease)

	const releaseIssue = "LEGION-1008"
	if _, err := st.OpenTreeLifecycle(ctx, "legion", releaseIssue, "workflow"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into issues
		(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1)`, releaseIssue); err != nil {
		t.Fatal(err)
	}
	marked, err := st.ReleaseIdleIssue(ctx, "legion", releaseIssue, func(view pods.IdleView) (store.IdleReleaseMark, error) {
		return store.IdleReleaseMark{Generation: view.Generation, SuspendsNoRole: true, Rows: []store.IdleReleaseRow{{Kind: string(OutboxKindIssueRelease), Lane: string(LaneOf(OutboxKindIssueRelease)), Payload: []byte(`{"tree":"LEGION-1008","generation":1,"treeGeneration":1}`), Boundary: true}}}, nil
	}, nil)
	if err != nil || !marked {
		t.Fatalf("release = %t, %v", marked, err)
	}
	assert(releaseIssue, OutboxKindIssueRelease)
}

func TestEachGenericOutboxWriterStoresEveryLane(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	now := time.Now().UTC()
	kinds := []struct {
		kind OutboxKind
		lane string
	}{
		{OutboxKindSupervise, "lifecycle"},
		{OutboxKindNotice, "board"},
		{OutboxKindPhaseEnded, "role_message"},
		{OutboxKindClaimRelease, "claim"},
		{OutboxKindDesignChanges, "documents"},
		{OutboxKindStepRecord, "record"},
		{OutboxKindStateChange, "state"},
	}
	for writer := range 3 {
		for i, tc := range kinds {
			issue := fmt.Sprintf("LEGION-%d", 1100+writer*len(kinds)+i)
			row := OutboxRow{Kind: tc.kind, Issue: issue, Payload: []byte(`{}`), NextAt: now}
			inTx(t, st, func(tx pgx.Tx) {
				switch writer {
				case 0:
					must(t, records.Enqueue(ctx, tx, row))
				case 1:
					row.CreatedAt = now
					must(t, records.Enqueue(ctx, tx, row))
				case 2:
					_, err := records.EnqueueID(ctx, tx, row)
					must(t, err)
				}
			})
			var lane *string
			if err := st.Pool().QueryRow(ctx, `select lane from outbox where issue = $1 and kind = $2`, issue, string(tc.kind)).Scan(&lane); err != nil {
				t.Fatalf("writer %d, %s: read lane: %v", writer, tc.kind, err)
			}
			if lane == nil || *lane != tc.lane {
				t.Errorf("writer %d, %s: lane = %v, want %q", writer, tc.kind, lane, tc.lane)
			}
		}
	}
}

func TestGenericOutboxWritersRefuseKindsWithoutALane(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	for writer := range 3 {
		row := OutboxRow{Kind: "probe_unknown_kind", Issue: fmt.Sprintf("LEGION-%d", 1200+writer), Payload: []byte(`{}`), NextAt: time.Now()}
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			switch writer {
			case 0:
				err = records.Enqueue(ctx, tx, row)
			case 1:
				row.CreatedAt = time.Now()
				err = records.Enqueue(ctx, tx, row)
			case 2:
				_, err = records.EnqueueID(ctx, tx, row)
			}
			if err == nil {
				t.Errorf("writer %d accepted a kind with no lane", writer)
			}
		})
	}
	var count int
	if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where kind = 'probe_unknown_kind'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("unknown rows = %d, %v; want none", count, err)
	}
}

// Not parallel: temporarily removes one kind from the shared lane table.
func TestOutboxUpsertsRefuseKindsWithoutALane(t *testing.T) {
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	now := time.Now().UTC()
	cases := []struct {
		kind  OutboxKind
		write func(pgx.Tx) error
	}{
		{OutboxKindGatedStepsPublish, func(tx pgx.Tx) error {
			return records.EnqueueGatedSteps(ctx, tx, GatedStepsPublish{Project: "LEGION", Steps: []DesignStep{DesignStepSpec}}, now)
		}},
		{OutboxKindProjectControllerPublish, func(tx pgx.Tx) error {
			return records.EnqueueProjectController(ctx, tx, "LEGION", now)
		}},
		{OutboxKindDesignGatesPublish, func(tx pgx.Tx) error {
			return records.EnqueueDesignGates(ctx, tx, DesignGatesPublish{Issue: "LEGION-1204", Gates: []DesignGateDocument{{Step: DesignStepSpec, ArtifactID: "artifact-spec"}}}, now)
		}},
	}
	for _, tc := range cases {
		func() {
			lane := LaneOf(tc.kind)
			original := laneKinds[lane]
			laneKinds[lane] = slices.DeleteFunc(slices.Clone(original), func(kind OutboxKind) bool { return kind == tc.kind })
			defer func() { laneKinds[lane] = original }()
			inTx(t, st, func(tx pgx.Tx) {
				if err := tc.write(tx); err == nil {
					t.Errorf("%s upsert accepted a kind with no lane", tc.kind)
				}
			})
			var count int
			if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where kind = $1`, string(tc.kind)).Scan(&count); err != nil || count != 0 {
				t.Errorf("%s rows = %d, %v; want none", tc.kind, count, err)
			}
		}()
	}
}
