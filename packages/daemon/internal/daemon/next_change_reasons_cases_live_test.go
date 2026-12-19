//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type reasonState struct {
	Issue           record.Issue
	Wait            record.StoredWait
	Defects         []record.Defect
	Production      []record.ProductionCheck
	Plan            *record.StoredPlan
	Read            *record.CheckRead
	Rows            map[string][]json.RawMessage
	API             api.State
	Published       []listenerPublish
	Claims          []supervise.Claim
	Endings         int
	Admitted        int
	AppliedIdentity string
	ProcessedAt     time.Time
}

func (f *reasonFixture) snapshot() reasonState {
	f.t.Helper()
	s := reasonState{Rows: map[string][]json.RawMessage{}, Admitted: f.gate.count()}
	f.transact(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "set transaction isolation level repeatable read, read only"); err != nil {
			return err
		}
		issue, err := f.records.Issue(ctx, tx, f.key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("fixture issue %s is missing", f.key)
		}
		s.Issue = *issue
		if err = json.Unmarshal(issue.CloseWait, &s.Wait); err != nil {
			return err
		}
		if s.Defects, err = f.records.Defects(ctx, tx, f.key); err != nil {
			return err
		}
		if s.Production, err = f.records.ProductionChecksOf(ctx, tx, f.key, 2); err != nil {
			return err
		}
		if s.Plan, err = f.records.Plan(ctx, tx, f.key, 2); err != nil {
			return err
		}
		if s.Read, err = f.records.NewestCheckRead(ctx, tx, f.key); err != nil {
			return err
		}
		for name, query := range map[string]string{
			"issues":            `select to_jsonb(t) from issues t where key=$1`,
			"defects":           `select to_jsonb(t) from defects t where issue=$1 order by id`,
			"close_reads":       `select to_jsonb(t) from close_reads t where issue=$1`,
			"production_checks": `select to_jsonb(t) from production_checks t where issue=$1 order by opened_at`,
			"outbox":            `select to_jsonb(t) from outbox t where issue=$1 order by id`,
			"plan_tasks":        `select to_jsonb(t) from plan_tasks t where issue=$1 order by generation,task`,
			"phases":            `select to_jsonb(t) from phases t where issue=$1 order by role,step_task,step_place`,
			"step_starts":       `select to_jsonb(t) from step_starts t where issue=$1 order by task,kind,place`,
			"processed_events":  `select to_jsonb(t) from processed_events t where source='outbox' and event_id like 'close-read:' || $1 || ':%' order by processed_at`,
		} {
			rows, err := tx.Query(ctx, query, f.key)
			if err != nil {
				return err
			}
			for rows.Next() {
				var raw []byte
				if err := rows.Scan(&raw); err != nil {
					rows.Close()
					return err
				}
				s.Rows[name] = append(s.Rows[name], json.RawMessage(raw))
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
		}
		return nil
	})
	var err error
	s.Claims, err = f.st.EveryClaimOfProject(f.t.Context(), f.projectToken())
	if err != nil {
		f.t.Fatal(err)
	}
	status, data := reasonRead(f.t, &httpClientReason, "GET", f.base+"/legion/v1/state", "Authorization", "Bearer next-change-operator", nil)
	if status != 200 {
		f.t.Fatalf("daemon state = HTTP %d %s", status, data)
	}
	if err := json.Unmarshal(data, &s.API); err != nil {
		f.t.Fatalf("decode daemon GET /legion/v1/state: %v", err)
	}
	issue, found := s.API.Issues[f.key]
	if !found || issue.Generation != s.Issue.Generation || issue.Phase != s.Issue.Phase {
		f.t.Fatalf("daemon API does not match committed issue: %+v / %+v", issue, s.Issue)
	}
	f.notices.mu.Lock()
	s.Published = slices.Clone(f.notices.accepted)
	f.notices.mu.Unlock()
	logs, err := os.ReadFile(filepath.Join(f.dir, "daemon.log"))
	if err != nil {
		f.t.Fatal(err)
	}
	s.Endings = strings.Count(string(logs), "workflow: a next change that opened no pull request ended")
	return s
}

var httpClientReason = http.Client{Timeout: 8 * time.Second}

func (f *reasonFixture) save(name string, x *reasonExchange, expected int) reasonState {
	f.t.Helper()
	var id string
	var processed time.Time
	if x != nil {
		// The read's leased row was identified before release. The mark commits with its fact.
		id = string(reasonOutput(f.t, filepath.Join(f.evidence, name+"-fact-id"), nil))
		id = strings.TrimSpace(id)
		if !testwait.Holds(8*time.Second, 5*time.Millisecond, func() bool {
			err := f.st.Pool().QueryRow(f.t.Context(), `select processed_at from processed_events where source='outbox' and event_id=$1`, id).Scan(&processed)
			if err != nil && err != pgx.ErrNoRows {
				f.t.Fatal(err)
			}
			return err == nil
		}) {
			f.t.Fatalf("results exchange %d never committed fact %s", x.Ordinal, id)
		}
	}
	s := f.snapshot()
	s.AppliedIdentity, s.ProcessedAt = id, processed
	if s.Admitted != expected {
		f.t.Fatalf("admitted %d results exchanges before snapshot %s, want exactly %d", s.Admitted, name, expected)
	}
	if x != nil {
		if s.Read == nil || s.Read.Failure != "" || s.Read.Generation != 2 || s.Read.ReadAt.After(x.Forwarded) || s.Read.ReadAt.Before(x.Arrived.Add(-10*time.Second)) {
			f.t.Fatalf("exchange %d committed an unexpected or failed read, not a baseline miss: %+v", x.Ordinal, s.Read)
		}
		var committed record.CheckReadAnswer
		var response dispatch.IssueResults
		if err := json.Unmarshal(s.Read.Answer, &committed); err != nil {
			f.t.Fatalf("decode committed close read for exchange %d (fact %s): %v", x.Ordinal, id, err)
		}
		if err := json.Unmarshal(x.Body, &response); err != nil {
			f.t.Fatalf("decode forwarded Dispatch results for exchange %d (%s): %v", x.Ordinal, x.Query, err)
		}
		if !reflect.DeepEqual(committed.Results, response) {
			f.t.Fatalf("committed read differs from the real forwarded results: %+v / %+v", committed.Results, response)
		}
		reasonJSON(f.t, filepath.Join(f.evidence, name+"-exchange.json"), x)
		reasonWrite(f.t, filepath.Join(f.evidence, name+"-forwarded-response.json"), x.Body)
	}
	f.gate.check(f.t)
	if s.Issue.NextChange == 0 {
		testwait.WithinPolling(f.t, time.Second, 5*time.Millisecond, "the committed ending log", func() bool {
			data, err := os.ReadFile(filepath.Join(f.dir, "daemon.log"))
			if err != nil {
				f.t.Fatal(err)
			}
			s.Endings = strings.Count(string(data), "workflow: a next change that opened no pull request ended")
			return s.Endings > 0
		})
	}
	reasonJSON(f.t, filepath.Join(f.evidence, name+"-snapshot.json"), s)
	logs, err := os.ReadFile(filepath.Join(f.dir, "daemon.log"))
	if err != nil {
		f.t.Fatal(err)
	}
	reasonWrite(f.t, filepath.Join(f.evidence, name+"-daemon.log"), logs)
	f.saveCommands()
	return s
}

func (f *reasonFixture) exchange(name string, x *reasonExchange, ordinal int) reasonState {
	f.t.Helper()
	var row int64
	var attempts int
	// A close_read lane has at most one live row for this issue. Capture its attempt BEFORE
	// forwarding the GET, while that lease still names the exchange being released.
	rows, err := f.st.Pool().Query(f.t.Context(), `select id,attempts from outbox where issue=$1 and kind='close_read' and lease_token<>'' order by id`, f.key)
	if err != nil {
		f.t.Fatal(err)
	}
	count := 0
	for rows.Next() {
		count++
		if err := rows.Scan(&row, &attempts); err != nil {
			rows.Close()
			f.t.Fatal(err)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil || count != 1 {
		f.t.Fatalf("blocked GET has %d leased close_read rows: %v", count, err)
	}
	id := fmt.Sprintf("close-read:%s:%d:%d", f.key, row, attempts+1)
	reasonWrite(f.t, filepath.Join(f.evidence, name+"-fact-id"), []byte(id+"\n"))
	f.gate.release(f.t, x)
	return f.save(name, x, ordinal)
}

func (f *reasonFixture) reason(s reasonState, check string) record.Defect {
	f.t.Helper()
	var found []record.Defect
	for _, d := range s.Defects {
		if d.Kind == record.DefectKindCheck && d.Check == check {
			found = append(found, d)
		}
	}
	if len(found) != 1 {
		f.t.Fatalf("%s has %d reasons, want exactly one: %+v", check, len(found), s.Defects)
	}
	return found[0]
}

func (f *reasonFixture) open(s reasonState, carried bool, joins int) {
	f.t.Helper()
	if s.Issue.Generation != 2 || s.Issue.NextChange != 2 || s.Issue.NextChanges != 1 || s.Issue.Phase != phase.Held || s.Issue.Status != "in_progress" || s.Endings != 0 || len(s.Production) != 0 {
		f.t.Fatalf("open-change assertion: %+v, endings %d, checks %+v", s.Issue, s.Endings, s.Production)
	}
	if s.Wait.Ended != nil || s.Wait.NextChange == nil || s.Wait.NextChange.Generation != 2 {
		f.t.Fatalf("stored wait ended or lost generation 2: %+v", s.Wait)
	}
	a := f.reason(s, reasonA)
	if a.ID != f.aID || a.CarriedBy != 2 || a.Result != f.firstA {
		f.t.Fatalf("A identity/carriage changed: %+v", a)
	}
	b := f.reason(s, reasonB)
	want := uint64(0)
	if carried {
		want = 2
	}
	if b.CarriedBy != want || b.Result != f.bResult {
		f.t.Fatalf("immediate-carriage assertion: B %+v, want carried_by %d result %s", b, want, f.bResult)
	}
	var ids []int64
	for _, r := range s.Wait.NextChange.Reasons {
		ids = append(ids, r.ID)
	}
	if !slices.Contains(ids, a.ID) || slices.Contains(ids, b.ID) != carried || len(ids) != 1+boolReason(carried) {
		f.t.Fatalf("stored carriage %v does not match A/B", ids)
	}
	if got := reasonJoins(s); got != joins {
		f.t.Fatalf("B join notices = %d, want %d", got, joins)
	}
	if s.Plan == nil || len(s.Plan.Tasks) != 1 || s.Plan.Tasks[0].State != record.TaskHeld {
		f.t.Fatalf("open change's held task changed: %+v", s.Plan)
	}
}

func boolReason(value bool) int {
	if value {
		return 1
	}
	return 0
}

func reasonJoins(s reasonState) int {
	ids := map[string]bool{}
	var bID int64
	for _, d := range s.Defects {
		if d.Check == reasonB {
			bID = d.ID
		}
	}
	matches := func(text string) bool {
		return bID != 0 && strings.Contains(text, "These reasons joined") && strings.Contains(text, fmt.Sprintf("%d (check)", bID)) && strings.Contains(text, "check "+reasonB+":")
	}
	for _, raw := range s.Rows["outbox"] {
		var row record.OutboxRow
		if json.Unmarshal(raw, &row) != nil || row.Kind != record.OutboxKindNotice {
			continue
		}
		var notice record.Notice
		if json.Unmarshal(row.Payload, &notice) == nil && notice.Kind == "next-change" && notice.Role == "architect" && matches(notice.Reason) {
			ids[fmt.Sprint(row.ID)] = true
		}
	}
	for _, p := range s.Published {
		if matches(p.Payload + "\n" + p.Message) {
			// A row's publish names its id and its created_at (record.OutboxPublishKey); the id is what
			// joins it to the row the outbox still holds.
			if id, _, ok := record.ParseOutboxKey(p.DedupeKey); ok {
				ids[fmt.Sprint(id)] = true
			} else {
				ids[p.DedupeKey] = true
			}
		}
	}
	return len(ids)
}

func (f *reasonFixture) ended(s reasonState) {
	f.t.Helper()
	if s.Issue.Generation != 2 || s.Issue.NextChange != 0 || s.Issue.NextChanges != 1 || s.Issue.Phase != phase.Verifying || s.Issue.Status != "testing" || len(s.Production) != 1 {
		f.t.Fatalf("normal no-PR ending assertion: %+v, production %+v", s.Issue, s.Production)
	}
	if s.Wait.Ended == nil || s.Wait.Ended.Generation != 2 || s.Wait.Ended.PullRequest != 0 || s.Wait.NextChange != nil {
		f.t.Fatalf("stored wait has no single normal ending: %+v", s.Wait)
	}
	if s.Production[0].Generation != 2 || s.Production[0].MergeSHA != doneByChecksMergeCommit {
		f.t.Fatalf("production check lost generation/M: %+v", s.Production)
	}
	if s.Plan == nil || len(s.Plan.Tasks) != 1 || s.Plan.Tasks[0].State != record.TaskDone {
		f.t.Fatalf("no-PR ending did not finish the real task: %+v", s.Plan)
	}
	// A log write follows the same commit. Wait on that fact without admitting another read.
	if !testwait.Holds(time.Second, 5*time.Millisecond, func() bool {
		data, err := os.ReadFile(filepath.Join(f.dir, "daemon.log"))
		if err != nil {
			f.t.Fatal(err)
		}
		s.Endings = strings.Count(string(data), "workflow: a next change that opened no pull request ended")
		return s.Endings == 1
	}) {
		f.t.Fatalf("normal ending log count=%d, want exactly one", s.Endings)
	}
}

func (f *reasonFixture) exercise() {
	f.t.Helper()
	defer f.saveCommands()
	f.graph.commitOnMain(doneByChecksLaterCommit)
	aVerdict := "pass"
	if f.name == "persistent" || f.name == "repeated-result" || f.name == "accepted" {
		aVerdict = "fail"
	}
	a := f.result(reasonA, aVerdict, doneByChecksLaterCommit)
	x := f.gate.next(f.t)
	bVerdict := "fail"
	if f.name == "resolved" {
		bVerdict = "pass"
	}
	f.bResult = f.result(reasonB, bVerdict, doneByChecksLaterCommit)
	f.awaitResult(a)
	f.awaitResult(f.bResult)
	answer := f.answer("first-computed")
	if aVerdict == "pass" {
		f.requireCheck(answer, reasonA, "yes", "", a)
	} else {
		f.requireCheck(answer, reasonA, "no", "fail", a)
	}
	if bVerdict == "pass" {
		f.requireCheck(answer, reasonB, "yes", "", f.bResult)
	} else {
		f.requireCheck(answer, reasonB, "no", "fail", f.bResult)
	}
	first := f.exchange("first", x, 1)
	joined := f.run.expect == "joined"
	switch f.name {
	case "decisive":
		b := f.reason(first, reasonB)
		if joined {
			f.open(first, true, 1)
		} else {
			if b.CarriedBy != 0 || b.Result != f.bResult {
				f.t.Fatalf("baseline B not recorded uncarried: %+v", b)
			}
			f.ended(first)
			f.captureBoundaryResponses()
			return
		}
	case "resolved":
		f.ended(first)
		if len(first.Defects) != 1 {
			f.t.Fatalf("all-pass control created reasons: %+v", first.Defects)
		}
	case "accepted":
		f.open(first, false, 0)
		if first.Issue.Hold == nil || first.Issue.Hold.From != phase.Retro {
			f.t.Fatalf("accepted seed left held retro: %+v", first.Issue)
		}
		f.captureBoundaryResponses()
		return
	default:
		f.open(first, joined, boolReason(joined))
	}
	if f.name == "resolved" {
		repeat := f.exchange("repeat-pass", f.gate.next(f.t), 2)
		// A later wait version need not repeat Ended. Generation and change, check, ending-log
		// and defect counts must remain unchanged.
		if repeat.Issue.NextChange != 0 || repeat.Issue.Generation != 2 || repeat.Issue.NextChanges != 1 || len(repeat.Production) != 1 || repeat.Endings != 1 || len(repeat.Defects) != 1 {
			f.t.Fatalf("repeated passing read changed the ending: %+v", repeat)
		}
		f.captureBoundaryResponses()
		return
	}
	if f.name != "own-PR" {
		// The B event arrived while the first row was leased, so it queued this real second read.
		repeatAnswer := f.answer("repeated-result")
		if !reflect.DeepEqual(answer, repeatAnswer) {
			f.t.Fatal("repeated-result direct answer changed without a result write")
		}
		repeat := f.exchange("repeat-result", f.gate.next(f.t), 2)
		f.open(repeat, true, 1)
		if f.reason(repeat, reasonB).ID != f.reason(first, reasonB).ID || len(repeat.Defects) != 2 {
			f.t.Fatal("repeated result changed B identity or duplicated a reason")
		}
		if f.name == "persistent" {
			f.captureBoundaryResponses()
			return
		}
	}
	f.graph.commitOnMain(reasonC2)
	aPass := f.result(reasonA, "pass", reasonC2)
	bPass := f.result(reasonB, "pass", reasonC2)
	f.awaitResult(aPass)
	f.awaitResult(bPass)
	both := f.answer("both-pass")
	f.requireCheck(both, reasonA, "yes", "", aPass)
	f.requireCheck(both, reasonB, "yes", "", bPass)
	ordinal := 3
	if f.name == "own-PR" {
		ordinal = 2
	}
	final := f.exchange("both-pass", f.gate.next(f.t), ordinal)
	if f.name == "own-PR" {
		// Every carried reason is resolved now. Only the merging task's own open PR holds it.
		f.open(final, joined, boolReason(joined))
	} else {
		f.ended(final)
	}
	f.captureBoundaryResponses()
}
