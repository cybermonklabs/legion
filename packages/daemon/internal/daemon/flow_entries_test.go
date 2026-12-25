package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

type flowEntryProof struct {
	Kind      string
	Issue     string
	InFlight  int
	Delivered int
	Limit     string
}

func TestFlowPublishedEntryKeepsTheDecisionsValues(t *testing.T) {
	t.Parallel()
	const waiter, repo = "LEGION-400", "acme/widgets"
	r := newAdmissionStateRig(t)
	now := time.Now().UTC().Truncate(time.Second)
	targets := map[string]*big.Rat{repo: big.NewRat(8549, 100)}
	r.admission.UseClock(func() time.Time { return now })
	r.admission.UseFlowTargets(targets, nil)
	r.serveState(t, source{runtime: "tmux", admissionCap: 1, startedAt: now, flowTargets: targets})
	r.running(t, "LEGION-499", "0")
	r.mirror(t, "LEGION-499", "in_progress")
	r.seed(t, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into issues (key,tree,parent,project,title,phase,generation,status,rank,last_dispatch_seq,repo,github_repo,default_branch)
			select 'FLOW-'||n,'LEGION-499','LEGION-499','LEGION','counted fixture','merging',1,'in_progress','',1,$1,$1,'main' from generate_series(1,281) n`, repo); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into flow_runs(project,issue,began_at,began_by,delivered_at,delivery_repo,delivery_pr_repo,delivery_pr_number)
			select 'LEGION','FLOW-'||n,$2::timestamptz,'admission',case when n<=79 then $2::timestamptz end,
			case when n<=79 then $1::text end,case when n<=79 then $1::text end,case when n<=79 then n end from generate_series(1,281) n`, repo, now.Add(-time.Hour))
		return err
	})
	r.waiting(t, waiter, "A")
	r.mirror(t, waiter, "todo")
	seedFixtureRank(t, r.pool, "LEGION", nil, []string{waiter}, nil)
	r.apply(t, "flow-proof", "hold", intake.ProjectResumed{})
	r.seed(t, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update flow_runs set ended_at=$1, ended_by='proof' where issue='FLOW-81'`, now); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update flow_runs set delivered_at=$1,delivery_repo=$2,delivery_pr_repo=$2,delivery_pr_number=80 where issue='FLOW-80'`, now, repo)
		return err
	})
	r.drain(t)
	entries := publishedFlowEntries(t, r)
	want := flowEntryProof{Kind: "hold", Issue: waiter, InFlight: 281, Delivered: 79, Limit: "281"}
	if len(entries) != 1 || entries[0] != want {
		t.Fatalf("published hold: got %+v, want %+v", entries, want)
	}
	var state struct {
		Admission struct {
			Flow struct {
				Repositories []record.FlowReading
				Entries      []flowEntryProof
			}
		}
	}
	if err := json.Unmarshal(r.getState(t), &state); err != nil {
		t.Fatal(err)
	}
	flow := state.Admission.Flow
	if len(flow.Repositories) != 1 || flow.Repositories[0].InFlight != 280 || flow.Repositories[0].Limit == nil || *flow.Repositories[0].Limit != "284" {
		t.Fatalf("current flow reading: got %+v, want in flight 280 and limit 284", flow.Repositories)
	}
	if len(flow.Entries) != 1 || flow.Entries[0] != want {
		t.Fatalf("current state history: got %+v, want unchanged %+v", flow.Entries, want)
	}
}

func TestFlowStateEventsCarryEveryEntrySinceTheLast(t *testing.T) {
	t.Parallel()
	const first, second, repo = "LEGION-400", "LEGION-401", "acme/widgets"
	r := newAdmissionStateRig(t)
	r.admission.UseFlowTargets(map[string]*big.Rat{repo: big.NewRat(24, 1)}, nil)
	r.waiting(t, first, "A")
	r.waiting(t, second, "B")
	r.mirror(t, first, "todo")
	r.mirror(t, second, "todo")
	seedFixtureRank(t, r.pool, "LEGION", nil, []string{first, second}, nil)
	r.apply(t, "flow-proof", "first-pass", intake.ProjectResumed{})
	r.apply(t, "flow-proof", "same-hold", intake.ProjectResumed{})
	r.drain(t)
	written := flowEntriesByTransaction(t, r)
	if len(written) != 1 || len(written[0]) != 2 || written[0][0].Kind != "start" || written[0][0].Issue != first ||
		written[0][1].Kind != "hold" || written[0][1].Issue != second {
		t.Fatalf("flow entries by the transaction that wrote them: got %+v, want one pass's transaction with a start for %s and a first hold for %s",
			written, first, second)
	}
	var carried [][]flowEntryProof
	for _, entries := range publishedFlowEntriesByState(t, r) {
		if len(entries) != 0 {
			carried = append(carried, entries)
		}
	}
	if !reflect.DeepEqual(carried, written) {
		t.Fatalf("flow entries of each published state that carries any: got %+v, want each to carry the entries written since the state before, %+v",
			carried, written)
	}
}

func TestFlowPassLargerThanOneStateMessagePublishesEachEntryOnce(t *testing.T) {
	t.Parallel()
	const repo, held = "acme/widgets", 5000
	r := newAdmissionStateRig(t)
	r.admission.UseFlowTargets(map[string]*big.Rat{repo: big.NewRat(24, 1)}, nil)
	keys := make([]string, 0, held+1)
	for n := range held + 1 {
		keys = append(keys, fmt.Sprintf("LEGION-%d", 1000+n))
	}
	r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		for _, key := range keys {
			if err := recordtest.WriteIssue(ctx, tx, records, r.root(key, "A", "todo")); err != nil {
				return err
			}
			if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: "LEGION", Seq: 1,
				Status: record.Carry("todo"), Parent: record.Carry(""), Blockers: record.Carry([]string(nil))}); err != nil {
				return err
			}
		}
		return nil
	})
	seedFixtureRank(t, r.pool, "LEGION", nil, keys, nil)
	r.apply(t, "flow-proof", "large-pass", intake.ProjectResumed{})
	r.drain(t)
	rows, err := r.pool.Query(t.Context(), `select id, xmin::text from admission_flow_entries where project='LEGION' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	var committed []int64
	written := map[string]bool{}
	for rows.Next() {
		var id int64
		var xmin string
		if err := rows.Scan(&id, &xmin); err != nil {
			t.Fatal(err)
		}
		committed, written[xmin] = append(committed, id), true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(committed) != held+1 || len(written) != 1 {
		t.Fatalf("committed flow entries: got %d in %d transactions, want %d (one start and %d first holds) in the one pass's transaction",
			len(committed), len(written), held+1, held)
	}
	published := r.publisher.publishes()
	var carried []int64
	var entries []json.RawMessage
	for _, state := range statesPublished(t, r.publisher, 0) {
		for _, event := range state.events {
			if event.Kind != "admission" {
				continue
			}
			var value struct{ FlowEntries []json.RawMessage }
			if err := json.Unmarshal(event.Admission, &value); err != nil {
				t.Fatal(err)
			}
			for _, raw := range value.FlowEntries {
				var entry struct{ ID int64 }
				if err := json.Unmarshal(raw, &entry); err != nil {
					t.Fatal(err)
				}
				carried, entries = append(carried, entry.ID), append(entries, raw)
			}
		}
	}
	whole, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if size := stateCarried(whole); size <= stateMessageBound {
		t.Fatalf("the published flow entries take %d bytes together, within the bound of %d: the case splits nothing", size, stateMessageBound)
	}
	for i, state := range published {
		encoded, err := json.Marshal(state.payload)
		if err != nil {
			t.Fatal(err)
		}
		if size := stateCarried(encoded); size > stateMessageBound {
			t.Fatalf("state message %d (%s) takes %d bytes as the envelope carries it, past the bound of %d", i, state.message, size, stateMessageBound)
		}
	}
	if !slices.Equal(carried, committed) {
		t.Fatalf("flow entry ids of the published states, in order: got %d ids, want the %d committed ids each once in order (first published %v, first committed %v)",
			len(carried), len(committed), carried[:min(3, len(carried))], committed[:3])
	}
}

func TestFlowEntriesBesideAFullAdmissionBlockEachFitOneStateMessage(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	const target = "99999999999999999999999999999999"
	hours, ok := new(big.Int).SetString(target, 10)
	if !ok || len(target) != 32 {
		t.Fatalf("the case's target %q is no decimal of 32 characters", target)
	}
	limit := new(big.Int).Quo(new(big.Int).Mul(hours, big.NewInt(math.MaxInt32)), big.NewInt(24)).String()
	repo := strings.Repeat("o", 39) + "/" + strings.Repeat("n", 100)
	reasons := []string{"merges-before-record", "repository-unread", "runs-before-record", "repository-unfilled", "repository-change-pending",
		"record-behind-dispatch", "listed-write-owed", "own-write-pending", "reconcile-owed"}
	runID := int64(math.MaxInt64)
	entries := make([]record.FlowEntry, 3)
	smallest := math.MaxInt
	for i := range entries {
		entries[i] = record.FlowEntry{ID: math.MaxInt64 - 2 + int64(i), At: time.Date(2026, 12, 25, 23, 59, 59, 999999000, time.UTC), Kind: "start",
			Issue: "LEGION-2147483647", RunID: &runID, Repo: repo, InFlight: math.MaxInt32, Delivered: math.MaxInt32, TargetHours: new(target),
			Limit: new(limit), HoldsOn: true, Reasons: reasons, Resume: true}
		encoded, err := json.Marshal(entries[i])
		if err != nil {
			t.Fatal(err)
		}
		if size := stateCarried(encoded); size >= 2048 {
			t.Fatalf("a flow entry of the largest values a configuration allows takes %d bytes as the envelope carries it, want under 2 KB", size)
		}
		smallest = min(smallest, stateCarried(encoded))
	}
	const waiting = "LEGION-1000000"
	block := record.AdmissionBlock{Cap: 1}
	empty, err := json.Marshal(block)
	if err != nil {
		t.Fatal(err)
	}
	wrap := stateCarried([]byte(`,"flowEntries":[]`))
	block.Waiting = slices.Repeat([]string{waiting}, (stateevent.AdmissionBound-wrap-stateCarried(empty))/stateCarried([]byte(`"`+waiting+`",`)))
	bare, err := json.Marshal(block)
	if err != nil {
		t.Fatal(err)
	}
	if room := stateevent.AdmissionBound - wrap - stateCarried(bare); room < 0 || room >= smallest {
		t.Fatalf("the admission block leaves %d bytes under the admission bound of %d, want 0 to %d, less than one entry: the case tests nothing",
			room, stateevent.AdmissionBound, smallest-1)
	}
	block.FlowEntries = entries
	r.seed(t, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
		_, err := r.records.QueueAdmissionBlock(ctx, tx, "LEGION", block)
		return err
	})
	r.drain(t)
	published := r.publisher.publishes()
	var carried []int64
	for i, state := range statesPublished(t, r.publisher, 0) {
		encoded, err := json.Marshal(published[i].payload)
		if err != nil {
			t.Fatal(err)
		}
		size := stateCarried(encoded)
		t.Logf("state message %d (%s) takes %d bytes as the envelope carries it", i, state.summary, size)
		if size > stateMessageBound {
			t.Fatalf("state message %d (%s) takes %d bytes as the envelope carries it, past the bound of %d", i, state.summary, size, stateMessageBound)
		}
		for _, event := range state.events {
			if event.Kind != "admission" {
				continue
			}
			var value struct{ FlowEntries []struct{ ID int64 } }
			if err := json.Unmarshal(event.Admission, &value); err != nil {
				t.Fatal(err)
			}
			admission := stateCarried(event.Admission)
			t.Logf("admission event %d carries %d flow entries in %d bytes", event.Seq, len(value.FlowEntries), admission)
			if admission > stateevent.AdmissionBound && len(value.FlowEntries) > 1 {
				t.Fatalf("admission event %d carries %d flow entries in %d bytes, past the admission bound of %d: a row takes an entry past the bound only when its block alone leaves no room for one",
					event.Seq, len(value.FlowEntries), admission, stateevent.AdmissionBound)
			}
			for _, entry := range value.FlowEntries {
				carried = append(carried, entry.ID)
			}
		}
	}
	if want := []int64{entries[0].ID, entries[1].ID, entries[2].ID}; !slices.Equal(carried, want) {
		t.Fatalf("flow entry ids of the published states, in order: got %v, want %v, each once in order", carried, want)
	}
}

// The last update moves a verification-parked issue from A to B and resumes it, with no external
// links. Its start entry, served and published, and its admit: flow start line name B with B's
// reading before the start: nothing in flight, one delivered, a flow limit of two at T=48. A then
// has two in flight and a flow limit of one at T=24.
func TestFlowResumeEntryTellsAVerificationResumeFromAnOrdinaryStart(t *testing.T) {
	t.Parallel()
	const waiter, parked, moved, repo, movedTo = "LEGION-400", "LEGION-410", "LEGION-420", "acme/widgets", "acme/tools"
	logs := &syncBuffer{}
	r := newAdmissionStateRigLogging(t, slog.New(slog.NewJSONHandler(logs, nil)))
	now := time.Now().UTC().Truncate(time.Second)
	targets := map[string]*big.Rat{repo: big.NewRat(24, 1), movedTo: big.NewRat(48, 1)}
	r.admission.UseClock(func() time.Time { return now })
	r.admission.UseFlowTargets(targets, nil)
	r.engine.UseFlowResume(r.admission.RecordResumedFlowRun)
	r.serveState(t, source{runtime: "tmux", admissionCap: 1, startedAt: now, flowTargets: targets})
	r.waiting(t, waiter, "A")
	r.mirror(t, waiter, "todo")
	for key, rank := range map[string]string{parked: "B", moved: "C"} {
		r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			issue := r.root(key, rank, "backlog")
			issue.DispatchStatus, issue.LastDispatchSeq = "backlog", 1
			seeded, err := seedIssueAt(ctx, tx, records, issue, phase.Verifying)
			if err == nil && !record.VerificationParked(seeded) {
				err = fmt.Errorf("seeded %s at %s with status %s, want a verification-parked issue", key, seeded.Phase, seeded.Status)
			}
			return err
		})
		r.mirror(t, key, "backlog")
	}
	r.seed(t, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into flow_runs(project,issue,began_at,began_by,delivered_at,delivery_repo,delivery_pr_repo,delivery_pr_number,ended_at,ended_by)
			values ('LEGION','LEGION-430',$1,'admission',$2,$3,$3,1,$2,'done')`, now.Add(-2*time.Hour), now.Add(-time.Hour), movedTo)
		return err
	})
	seedFixtureRank(t, r.pool, "LEGION", nil, []string{waiter}, nil)
	r.apply(t, "flow-proof", "ordinary-start", intake.ProjectResumed{})
	r.apply(t, "dispatch", "resume-verification", intake.DispatchIssue{Key: parked, Seq: 2, Type: "issue.updated", Status: "todo",
		Title: parked, Rank: "B", HandedOver: true, ResolvedRepo: repo, StatusMoveSeq: 2})
	var resumedRuns int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from flow_runs where issue=$1 and began_by='resume' and ended_at is null`,
		parked).Scan(&resumedRuns); err != nil || resumedRuns != 1 {
		t.Fatalf("the resume of %s: got %d open resume runs (%v), want 1", parked, resumedRuns, err)
	}
	r.apply(t, "dispatch", "move-and-resume-verification", intake.DispatchIssue{Key: moved, Seq: 2, Type: "issue.updated", Status: "todo",
		Title: moved, Rank: "C", HandedOver: true, ResolvedRepo: movedTo, StatusMoveSeq: 2,
		RepositoryRead: &ghbranch.Repository{Name: ghrepo.MustParse(movedTo), DefaultBranch: "main"}})
	var movedRepo string
	if err := r.pool.QueryRow(t.Context(), `select i.repo, (select count(*) from flow_runs r where r.issue=i.key and r.began_by='resume' and r.ended_at is null)
		from issues i where i.key=$1`, moved).Scan(&movedRepo, &resumedRuns); err != nil || movedRepo != movedTo || resumedRuns != 1 {
		t.Fatalf("the update that moves %s and resumes it: got repository %q and %d open resume runs (%v), want %s and 1",
			moved, movedRepo, resumedRuns, err, movedTo)
	}
	r.drain(t)
	var state struct {
		Admission struct {
			Flow struct{ Entries []map[string]any }
		}
	}
	if err := json.Unmarshal(r.getState(t), &state); err != nil {
		t.Fatal(err)
	}
	var published []map[string]any
	for _, block := range r.publishedBlocks(t) {
		body, err := json.Marshal(block)
		if err != nil {
			t.Fatal(err)
		}
		var value struct{ FlowEntries []map[string]any }
		if err := json.Unmarshal(body, &value); err != nil {
			t.Fatal(err)
		}
		published = append(published, value.FlowEntries...)
	}
	for _, served := range []struct {
		name    string
		entries []map[string]any
	}{{"state", state.Admission.Flow.Entries}, {"admission events", published}} {
		starts := map[string]map[string]any{}
		for _, entry := range served.entries {
			if issue, _ := entry["issue"].(string); entry["kind"] == "start" {
				starts[issue] = entry
			}
		}
		if resumed := starts[parked]; resumed == nil || resumed["inFlight"] != 1.0 || resumed["limit"] != "1" || resumed["resume"] != true {
			t.Fatalf("%s: got the start entry %v of %s's verification resume, want one at flow limit 1 with 1 in flight and resume true",
				served.name, resumed, parked)
		}
		if ordinary := starts[waiter]; ordinary == nil || ordinary["resume"] != false {
			t.Fatalf("%s: got the start entry %v of %s's ordinary start, want resume false", served.name, ordinary, waiter)
		}
		if resumed := starts[moved]; resumed == nil || resumed["repo"] != movedTo || resumed["inFlight"] != 0.0 || resumed["delivered"] != 1.0 ||
			resumed["targetHours"] != "48" || resumed["limit"] != "2" || resumed["resume"] != true {
			t.Fatalf("%s: got the start entry %v of %s's verification resume, in the update that moved it to %s, want one naming %s at T 48 and flow limit 2 with 0 in flight, 1 delivered and resume true",
				served.name, resumed, moved, movedTo, movedTo)
		}
	}
	logged := slices.DeleteFunc(loggedMessages(t, logs.String(), "admit: flow start"), func(line map[string]any) bool { return line["issue"] != moved })
	if len(logged) != 1 || logged[0]["repo"] != movedTo || logged[0]["in_flight"] != 0.0 || logged[0]["delivered"] != 1.0 ||
		logged[0]["target_hours"] != "48" || logged[0]["flow_limit"] != "2" || logged[0]["resume"] != true {
		t.Fatalf("admit: flow start lines of %s: got %v, want one naming %s with in_flight 0, delivered 1, target_hours 48, flow_limit 2 and resume true",
			moved, logged, movedTo)
	}
}

func publishedFlowEntries(t *testing.T, r *admissionStateRig) []flowEntryProof {
	t.Helper()
	var all []flowEntryProof
	for _, block := range r.publishedBlocks(t) {
		body, err := json.Marshal(block)
		if err != nil {
			t.Fatal(err)
		}
		var value struct{ FlowEntries []flowEntryProof }
		if err := json.Unmarshal(body, &value); err != nil {
			t.Fatal(err)
		}
		all = append(all, value.FlowEntries...)
	}
	return all
}

func publishedFlowEntriesByState(t *testing.T, r *admissionStateRig) [][]flowEntryProof {
	t.Helper()
	var states [][]flowEntryProof
	for _, state := range statesPublished(t, r.publisher, 0) {
		var carried []flowEntryProof
		for _, event := range state.events {
			if event.Kind != "admission" {
				continue
			}
			var value struct{ FlowEntries []flowEntryProof }
			if err := json.Unmarshal(event.Admission, &value); err != nil {
				t.Fatal(err)
			}
			carried = append(carried, value.FlowEntries...)
		}
		states = append(states, carried)
	}
	return states
}

func flowEntriesByTransaction(t *testing.T, r *admissionStateRig) [][]flowEntryProof {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select xmin::text, kind, issue, in_flight, delivered, coalesce(flow_limit,'')
		from admission_flow_entries where project='LEGION' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var written [][]flowEntryProof
	var last string
	for rows.Next() {
		var xmin string
		var entry flowEntryProof
		if err := rows.Scan(&xmin, &entry.Kind, &entry.Issue, &entry.InFlight, &entry.Delivered, &entry.Limit); err != nil {
			t.Fatal(err)
		}
		if len(written) == 0 || xmin != last {
			written, last = append(written, nil), xmin
		}
		written[len(written)-1] = append(written[len(written)-1], entry)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return written
}

const (
	stateRelayMaxPayload  = 1_048_576
	stateRelayFrameHeader = 264
	probeBlockFrame       = 1_048_518
	probeHoldBytes        = 276
)

// A pass that writes one entry beside an admission block the transport still takes puts both on
// the state stream: the block in a message within the transport limit and equal to the block the
// state serves, and the entry once.
//
// The listener refuses a state message whose relay frame is past the server's max payload
// (stateRelayMaxPayload): the envelope it builds around the message, under the relay's headers
// (bus.RelayFrameHeaderBytes, stateRelayFrameHeader bytes and the subject's length;
// packages/envoy/docs/architecture.md). The daemon's module cannot import the listener's package,
// so those two numbers stand here and the test prints every frame it measures. The envelope is
// the one the listener answers with, which internal/notify/testdata/publish/200-duplicate.json
// captures from a live listener: the members of listenerEnvelope, in that order, with ids of 32
// hex characters.
//
// The review's probe of 7f0facc1 (pull request 13087, comment 8070562797) is the fixture:
// an admission block whose relay frame alone takes probeBlockFrame bytes, within the transport
// limit, and 1,048,813 bytes with one probeHoldBytes-byte hold entry beside it, past it. The
// listener refuses that row and the outbox drops it (outbox.go:581), so neither the block nor the
// entry reaches the state stream.
func TestAFlowEntryBesideABlockAtTheTransportLimitKeepsBothPublished(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	hold := probeHoldEntry(t)
	block := record.AdmissionBlock{Cap: 1}
	frameOf := func(keys, pad int) int {
		block.Waiting = probeWaiting(keys, pad)
		frame := r.queueProbeBlock(t, block, nil)
		t.Logf("%d waiting keys, the last %d characters longer: the block's frame takes %d bytes", keys, pad, frame)
		return frame
	}
	keys := 50_000
	first := frameOf(keys, 0)
	perKey := (frameOf(keys+100, 0) - first) / 100
	if perKey <= 0 {
		t.Fatalf("100 waiting keys more left the block's frame at %d bytes: the fixture cannot be sized by its waiting line", first)
	}
	keys += (probeBlockFrame-first)/perKey - 1
	pad := probeBlockFrame - frameOf(keys, 0)
	if pad < 0 {
		t.Fatalf("%d waiting keys take the block's frame %d bytes past the %d the probe names, and a key only lengthens it", keys, -pad, probeBlockFrame)
	}
	frame := frameOf(keys, pad)
	if frame != probeBlockFrame {
		t.Fatalf("the block's frame takes %d bytes, want the %d the probe names", frame, probeBlockFrame)
	}
	stored := r.storedBlock(t)
	from := len(r.publisher.publishes())
	withHold := r.queueProbeBlock(t, block, []record.FlowEntry{hold})
	t.Logf("the block's frame alone takes %d bytes, and the pass's first message %d with the one %d-byte hold, against the transport limit of %d (the probe: 1048518, 1048813, 276)",
		frame, withHold, probeHoldBytes, stateRelayMaxPayload)
	for i, published := range r.publisher.publishes()[from:] {
		if size := stateRelayFrame(t, published); size > stateRelayMaxPayload {
			t.Fatalf("message %d (%s) of the pass reaches a session in a relay frame of %d bytes, past the transport limit of %d: the listener refuses it and the outbox drops the row, so nothing the row carries reaches the state stream",
				i, published.message, size, stateRelayMaxPayload)
		}
	}
	var blocks []map[string]any
	var entries []int64
	for _, state := range statesPublished(t, r.publisher, from) {
		for _, raw := range state.message.Events {
			kind, carried, ids := probeEventEntries(t, raw)
			if kind == "admission" {
				blocks = append(blocks, carried)
			}
			entries = append(entries, ids...)
		}
	}
	if len(blocks) != 1 || !reflect.DeepEqual(blocks[0], stored) {
		t.Fatalf("the pass published %d admission events, want one carrying the block the state serves:\n got: %v\nwant: %v",
			len(blocks), blocks, stored)
	}
	if want := []int64{hold.ID}; !slices.Equal(entries, want) {
		t.Fatalf("flow entry ids of the pass's published events, in order: got %v, want %v, the one hold once", entries, want)
	}
}

func probeEventEntries(t *testing.T, raw json.RawMessage) (string, map[string]any, []int64) {
	t.Helper()
	var event struct {
		Kind      string               `json:"kind"`
		Admission map[string]any       `json:"admission"`
		Entries   []struct{ ID int64 } `json:"entries"`
	}
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decode the published state event %s: %v", raw, err)
	}
	carried := event.Entries
	if beside, held := event.Admission["flowEntries"]; held {
		encoded, err := json.Marshal(beside)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(encoded, &carried); err != nil {
			t.Fatalf("decode the flow entries beside the admission block: %v", err)
		}
		delete(event.Admission, "flowEntries")
	}
	ids := make([]int64, 0, len(carried))
	for _, entry := range carried {
		ids = append(ids, entry.ID)
	}
	return event.Kind, event.Admission, ids
}

func probeWaiting(keys, pad int) []string {
	waiting := slices.Repeat([]string{"LEGION-1000000"}, keys)
	waiting[keys-1] += strings.Repeat("0", pad)
	return waiting
}

func probeHoldEntry(t *testing.T) record.FlowEntry {
	t.Helper()
	entry := record.FlowEntry{ID: 1, At: time.Date(2026, 11, 18, 16, 0, 0, 0, time.UTC), Kind: "hold", Issue: "LEGION-1000",
		Repo: "acme/widgets", InFlight: 2, Delivered: 1, TargetHours: new("24"), Limit: new("2"), HoldsOn: true, Known: true,
		Reasons: []string{"repository-unread"}}
	encoded, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > probeHoldBytes {
		t.Fatalf("the probe's hold takes %d bytes as the publisher encodes it, past the %d the probe names: %s", len(encoded), probeHoldBytes, encoded)
	}
	entry.Reasons = []string{entry.Reasons[0] + strings.Repeat("-", probeHoldBytes-len(encoded))}
	encoded, err = json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) != probeHoldBytes {
		t.Fatalf("the probe's hold takes %d bytes as the publisher encodes it, want the %d the probe names", len(encoded), probeHoldBytes)
	}
	return entry
}

func (r *stateRig) queueProbeBlock(t *testing.T, block record.AdmissionBlock, entries []record.FlowEntry) int {
	t.Helper()
	from := len(r.publisher.publishes())
	queued := block
	queued.FlowEntries = entries
	r.seed(t, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
		_, err := r.records.QueueAdmissionBlock(ctx, tx, "LEGION", queued)
		return err
	})
	r.drain(t)
	published := r.publisher.publishes()[from:]
	if len(published) == 0 {
		t.Fatal("the queued admission block published no state message")
	}
	return stateRelayFrame(t, published[0])
}

func (r *stateRig) storedBlock(t *testing.T) map[string]any {
	t.Helper()
	var stored []byte
	if err := r.pool.QueryRow(t.Context(), `select block from state_admission_blocks where project = 'LEGION'`).Scan(&stored); err != nil {
		t.Fatalf("read the stored admission block: %v", err)
	}
	var block map[string]any
	if err := json.Unmarshal(stored, &block); err != nil {
		t.Fatal(err)
	}
	return block
}

func stateRelayFrame(t *testing.T, published outboxPublish) int {
	t.Helper()
	payload, err := json.Marshal(published.payload)
	if err != nil {
		t.Fatalf("encode the published payload as the listener's publisher does: %v", err)
	}
	id := strings.Repeat("0", 32)
	envelope, err := json.Marshal(listenerEnvelope{EventID: id, Source: "agent", SourceEventID: id, Topic: published.topic,
		DedupeKey: published.key, IssuedAt: 1_796_402_593_478, PayloadSummary: published.message, Payload: string(payload), TraceID: id})
	if err != nil {
		t.Fatalf("encode the envelope as the listener builds it: %v", err)
	}
	return len(envelope) + stateRelayFrameHeader + len(published.topic)
}
