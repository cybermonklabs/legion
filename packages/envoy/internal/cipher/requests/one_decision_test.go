package requests

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// TestFiftyConcurrentDecisionsOfOneRequestCommitOne sends 50 decisions of one pending request at
// once, approvals and denials, from two persons signed in to the approval page who may both decide
// it: SHARED_KEY's record names record.AnyoneApprover. Exactly one of them commits. The request
// ends in that decision's state, its record holds that decision's one event, the request has the
// one grant an approval writes or none, and one request.granted or request.denied audit row. Each
// of the other 49 answers ErrTerminal. The page holds one person's decisions to one at a time
// (store.HoldBrowserSessionTx), so it is the two persons that race two decisions on the request's
// row; each person both approves and denies, so either outcome can be the one that commits.
func TestFiftyConcurrentDecisionsOfOneRequestCommitOne(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	ctx := context.Background()
	req, err := m.Create(ctx, enr, signRequest(t, m, key, "one decision of it", "SHARED_KEY"), "")
	if err != nil || req.State != "pending" || req.RecordID == nil {
		t.Fatalf("Create = %+v, %v; want a pending request with a record", req, err)
	}
	persons := []string{"bob@example.com", "carol@example.com"}
	shown := m.scopeForDecision(ctx, *req.RecordID)
	sessions := make([]store.BrowserSessionRef, len(persons))
	for i, login := range persons {
		if sessions[i], err = m.signInToThePage(ctx, login); err != nil {
			t.Fatalf("sign %s in to the page: %v", login, err)
		}
	}

	type call struct {
		person   string
		approve  bool
		decision Decision
		err      error
	}
	const decisions = 50
	calls := make([]call, decisions)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for k := range calls {
		// k alternates the person, and every second k the answer, so each person sends 25
		// decisions, approvals and denials both.
		who := k % len(persons)
		calls[k].person, calls[k].approve = persons[who], k/len(persons)%2 == 0
		wg.Go(func() {
			<-start
			calls[k].decision, calls[k].err = m.ApplyPageDecision(ctx, *req.RecordID, calls[k].approve, sessions[who], shown)
		})
	}
	close(start)
	wg.Wait()

	var committed []call
	terminal := 0
	for k, c := range calls {
		switch {
		case c.err == nil:
			committed = append(committed, c)
		case errors.Is(c.err, ErrTerminal):
			terminal++
		default:
			t.Errorf("decision %d (%s, approve=%v) = %v; want it committed or ErrTerminal", k, c.person, c.approve, c.err)
		}
	}
	if len(committed) != 1 || terminal != decisions-1 {
		t.Fatalf("%d decisions committed (%+v) and %d answered ErrTerminal; want one and %d", len(committed), committed, terminal, decisions-1)
	}
	won := committed[0]
	wantState, wantEvent, wantGrants := "denied", "denied", 0
	if won.approve {
		wantState, wantEvent, wantGrants = "granted", "approved", 1
	}
	if won.decision.State != wantState {
		t.Fatalf("the committed decision (%s, approve=%v) answered %+v; want the state %s", won.person, won.approve, won.decision, wantState)
	}

	var state, event, grantID, kind string
	var events, grants, audits int
	if err := m.Store.Pool.QueryRow(ctx, `select r.state,
		(select count(*) from credential_request_events where record_id=$2),
		(select coalesce(min(event), '') from credential_request_events where record_id=$2),
		(select count(*) from grants where request_id=r.id),
		(select coalesce(min(id::text), '') from grants where request_id=r.id),
		(select count(*) from audit where request_id=r.id and kind in ('request.granted', 'request.denied')),
		(select coalesce(min(kind), '') from audit where request_id=r.id and kind in ('request.granted', 'request.denied'))
		from requests r where r.id=$1`, req.ID, *req.RecordID).Scan(&state, &events, &event, &grants, &grantID, &audits, &kind); err != nil {
		t.Fatalf("read what the decisions of request %s wrote: %v", req.ID, err)
	}
	if state != wantState || events != 1 || event != wantEvent {
		t.Errorf("request %s is %s with %d record events (%q); want %s with one %s event", req.ID, state, events, event, wantState, wantEvent)
	}
	if grants != wantGrants || grantID != won.decision.GrantID {
		t.Errorf("request %s has %d grants (%q); want %d, the committed decision's %q", req.ID, grants, grantID, wantGrants, won.decision.GrantID)
	}
	if audits != 1 || kind != "request."+wantState {
		t.Errorf("request %s has %d decision audit rows (%q); want one request.%s", req.ID, audits, kind, wantState)
	}
}

// TestAGuardedUpdateThatChangesNoRowRollsBack holds a decision to the row count of its guarded
// update, applyDecisionAttempt's update of the request where state='pending'. A decision whose
// update changes no row answers ErrTerminal and writes nothing: no record event, no grant and no
// audit row, although the state it read under the row lock was pending. The test makes that update
// change no row with a BEFORE UPDATE trigger, in its own database, that answers NULL for the
// request's row; each row decides one way under it.
func TestAGuardedUpdateThatChangesNoRowRollsBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		approve bool
	}{{"approve", true}, {"deny", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, _, _, approver := newFixture(t)
			req := newSecretRequest(t, m, "box-"+row.name)
			leaveRequestUnchanged(t, m.Store, req.ID)
			if dec, err := m.ApplyDecision(context.Background(), *req.RecordID, row.approve, approver); !errors.Is(err, ErrTerminal) {
				t.Errorf("ApplyDecision(approve=%v) whose guarded update changes no row = %+v, %v; want ErrTerminal", row.approve, dec, err)
			}
			if events, grants := decisionTrail(t, m, *req.RecordID, req.ID); events != 0 || grants != 0 {
				t.Errorf("record %s has %d events and request %s %d grants; want neither", *req.RecordID, events, req.ID, grants)
			}
			requireStillPending(t, m, req)
		})
	}
}

// leaveRequestUnchanged adds a BEFORE UPDATE trigger on st's requests table that answers NULL for
// request requestID's row, so an UPDATE of that row changes nothing and counts no row, while every
// other row updates as ever. It lasts as long as the test's own database, and it checks itself
// with an update of that row that must change none. The fixture's administrator creates the
// trigger, since the serving login st holds owns no table; the check updates as st.
func leaveRequestUnchanged(t *testing.T, st *store.Store, requestID string) {
	t.Helper()
	id, err := uuid.Parse(requestID)
	if err != nil {
		t.Fatalf("request id %q: %v", requestID, err)
	}
	ctx := context.Background()
	admin := storetest.AdminPool(t, st.Pool)
	for _, statement := range []string{
		`create function leave_request_unchanged() returns trigger language plpgsql as $$ begin return null; end $$`,
		fmt.Sprintf(`create trigger leave_request_unchanged before update on requests
			for each row when (old.id = '%s') execute function leave_request_unchanged()`, id),
	} {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("leave request %s unchanged: %v", requestID, err)
		}
	}
	tag, err := st.Pool.Exec(ctx, `update requests set state=state where id=$1`, requestID)
	if err != nil || tag.RowsAffected() != 0 {
		t.Fatalf("an update of request %s under the trigger changed %d rows, %v; want none", requestID, tag.RowsAffected(), err)
	}
}
