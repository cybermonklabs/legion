//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestTheDeliveryResumeHoldsNoOtherSweepAndEndsWithinItsBound(t *testing.T) {
	dispatchSlots.reserve(t, 3)
	pair := newPair(t)
	if _, err := pair.database.Pool.Exec(t.Context(), `update key_fill_control set paused = true`); err != nil {
		t.Fatalf("pause the key fill, whose batches read comment_deliveries too: %v", err)
	}
	recordClaimsOfHeldSideQuestions(t, pair.database)
	listener := startFakeListener(t, resumeSession)
	held := listener.hold(listenerSend)
	type listenerArrival struct {
		key string
		at  time.Time
	}
	var arrivalsMu sync.Mutex
	var arrivals []listenerArrival
	firstArrival := make(map[string]time.Time)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			at := time.Now()
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read the listener send: %v", err)
				return
			}
			var send struct {
				Key string `json:"idempotency_key"`
			}
			if err := json.Unmarshal(body, &send); err != nil || send.Key == "" {
				t.Errorf("read the listener send's key: %v, payload %s", err, body)
				return
			}
			arrivalsMu.Lock()
			if firstArrival[send.Key].IsZero() {
				firstArrival[send.Key] = at
			}
			arrivals = append(arrivals, listenerArrival{key: send.Key, at: at})
			arrivalsMu.Unlock()
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		listener.serve(w, r)
	}))
	t.Cleanup(front.Close)
	t.Cleanup(held.Release)

	const tagC, tagD = "resume-c", "resume-d"
	const sendsLog = "dispatch: resume side questions a process left owed"
	const interval = quickMaintenanceSweep
	const sendWorkers, owedQuestions, attempts = 4, 9, 300
	const backlogFloor, backlogWave = 150, 150
	const backlogQuery = `
		select count(*), count(*) filter (where d.state = 'failed')
		from comment_deliveries d join comments c on c.id = d.comment_id
		where c.issue_key = $1 and c.body like 'A mention no longer held %'`
	const passBound = interval + dispatchenvoy.CallWindow + 2*time.Second
	ctx := testwait.Context(t)
	options := dispatchOptions{NATSURL: pair.nats, SigningKey: multiprocessSigningKey}
	a := startTaggedRole(t, pair.database, "resume-a", "api,rooms", options)
	workers := options
	workers.Env = listener.quickSweepEnv()
	workers.Env["ENVOY_URL"] = front.URL
	workers.OwnProcessGroup = true
	resumeGate, err := pgx.Connect(ctx, pair.databaseURL(t))
	if err != nil {
		t.Fatalf("connect to hold %s: %v", conversations.DeliveryResumeLease, err)
	}
	t.Cleanup(func() { _ = resumeGate.Close(context.Background()) })
	var gated bool
	if err := resumeGate.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`, advisorystore.LeaseNamespace, conversations.DeliveryResumeLease).Scan(&gated); err != nil || !gated {
		t.Fatalf("hold %s until the owed work is planted: taken %v, %v", conversations.DeliveryResumeLease, gated, err)
	}
	c := startTaggedRole(t, pair.database, tagC, "worker", workers)
	d := startTaggedRole(t, pair.database, tagD, "worker", workers)
	a.waitHealthy(t)
	roleProcessID(t, a)
	a.createProject(t, "RESUME", "Delivery resume")
	issue, spec := a.createIssueIn(t, "RESUME", "The owed deliveries", "An issue for the stalled sends.")

	plantMentions := func(ctx context.Context, tx pgx.Tx, from, n int) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			with made as (
				insert into comments (issue_key, author, body)
				select $1, `+workerAloneActor+`, 'A mention no longer held ' || n from generate_series($3 + 1, $3 + $4) as n
				returning id
			)
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at)
			select id, 'session:' || $2, 1, 'steer', $2, 'pending', now() - interval '10 minutes', now() - interval '10 minutes'
			from made
		`, issue, resumeSession.SessionID, from, n); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `set local session_replication_role = origin`)
		return err
	}
	plant, err := pair.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = plant.Rollback(context.WithoutCancel(ctx)) }()
	if err := plantMentions(ctx, plant, 0, backlogFloor+backlogWave); err != nil {
		t.Fatalf("plant the backlog: %v", err)
	}
	rows, err := plant.Query(ctx, `
		with made as (
			insert into comments (issue_key, author, body, moved)
			select $1, `+workerAloneActor+`, 'Owed delivery ' || n, true from generate_series(1, $3) as n
			returning id
		)
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
		select id, 'session:' || $2, 'steer', $2 from made
		returning comment_id::text
	`, issue, resumeSession.SessionID, attempts)
	if err != nil {
		t.Fatalf("plant the messages of the owed attempts: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) != attempts {
		t.Fatalf("planted %d messages, want %d: %v", len(ids), attempts, err)
	}
	owed, err := plant.Exec(ctx, `
		with attempts as (
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, created_at, requested_by,
				queues_unknown_session)
			select id, 'session:' || $2, 1, 'steer', $2, 'pending', now() - interval '10 minutes', now() - interval '10 minutes', author, true
			from comments where id = any($1::uuid[])
			returning comment_id
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, claimed_at, created_at)
		select $3, comment_id, 'session:' || $2, 1, $2, $4, 'steer', comment_id::text || ':steer',
		       now() - interval '10 minutes', now() - interval '10 minutes'
		from attempts
	`, ids, resumeSession.SessionID, model.IntentPostMessage, model.IntentReasonDirect)
	if err != nil || owed.RowsAffected() != attempts {
		t.Fatalf("planted %d owed attempts, want %d: %v", owed.RowsAffected(), attempts, err)
	}
	rows, err = plant.Query(ctx, `
		insert into definitions (id, person, artifact_id, words, writer, agent_question, question_owed, created_at)
		select gen_random_uuid(), $1, $2::uuid, array['word ' || n], $3, 'What is word ' || n || '?', true, now() - interval '6 seconds'
		from generate_series(1, $4) as n
		returning id::text
	`, dispatchTestLogin, spec, resumeSession.SessionID, owedQuestions)
	if err != nil {
		t.Fatalf("plant the owed side questions: %v", err)
	}
	questions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(questions) != owedQuestions {
		t.Fatalf("planted %d owed side questions, want %d: %v", len(questions), owedQuestions, err)
	}
	var lapsed string
	if err := plant.QueryRow(ctx, `
		insert into definitions (id, person, artifact_id, words, writer, agent_question, question_owed, created_at)
		values (gen_random_uuid(), $1, $2::uuid, array['lapsed'], $3, 'What did lapsed mean?', true, now() - interval '61 seconds')
		returning id::text
	`, dispatchTestLogin, spec, resumeSession.SessionID).Scan(&lapsed); err != nil {
		t.Fatalf("plant the lapsed side question: %v", err)
	}
	if err := plant.Commit(ctx); err != nil {
		t.Fatalf("commit the owed work: %v", err)
	}
	backlogCounts := func(ctx context.Context) (planted, settled int, err error) {
		err = pair.database.Pool.QueryRow(ctx, backlogQuery, issue).Scan(&planted, &settled)
		return planted, settled, err
	}
	errPastRefill := errors.New("the refill ended before the wave committed")
	refillCtx, stopRefill := context.WithCancel(ctx)
	refillEnd := make(chan time.Time, 1)
	refilled := make(chan struct{})
	go func() {
		defer close(refilled)
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		var end time.Time
		least, waves := -1, 0
		ended := func() bool { return !end.IsZero() && time.Now().After(end) }
		for {
			select {
			case <-refillCtx.Done():
				return
			case end = <-refillEnd:
				continue
			case <-tick.C:
			}
			planted, settled, err := backlogCounts(refillCtx)
			if err != nil {
				if refillCtx.Err() == nil {
					t.Errorf("read the backlog before a wave: %v", err)
				}
				return
			}
			if ended() {
				t.Logf("the refilled backlog: the refill ended at %s after %d waves, %d attempts planted; the fewest unsettled it read before its end was %d",
					end.Format("15:04:05.000"), waves, planted, least)
				return
			}
			unsettled := planted - settled
			if least < 0 || unsettled < least {
				least = unsettled
			}
			if unsettled == 0 {
				t.Errorf("the backlog emptied at %s, before the refill's end: all %d planted attempts settled", time.Now().Format("15:04:05.000"), planted)
				return
			}
			if unsettled >= backlogFloor {
				continue
			}
			err = pgx.BeginFunc(refillCtx, pair.database.Pool, func(tx pgx.Tx) error {
				if err := plantMentions(refillCtx, tx, planted, backlogWave); err != nil {
					return err
				}
				if ended() {
					return errPastRefill
				}
				return nil
			})
			switch {
			case errors.Is(err, errPastRefill):
				continue
			case err != nil:
				if refillCtx.Err() == nil {
					t.Errorf("plant a wave of the backlog: %v", err)
				}
				return
			}
			waves++
			t.Logf("the refilled backlog: a wave of %d at %s, %d unsettled before it, %d planted",
				backlogWave, time.Now().Format("15:04:05.000"), unsettled, planted+backlogWave)
		}
	}()
	t.Cleanup(func() {
		stopRefill()
		<-refilled
	})
	backlogSnapshot := func() (planted, settled int) {
		t.Helper()
		planted, settled, err := backlogCounts(ctx)
		if err != nil {
			t.Fatalf("read the backlog: %v", err)
		}
		return planted, settled
	}
	settledBacklog := func() int {
		t.Helper()
		_, settled := backlogSnapshot()
		return settled
	}
	lapsedCleared := func() bool {
		t.Helper()
		var cleared bool
		if err := pair.database.Pool.QueryRow(ctx, `
			select not question_owed and writer is null and agent_question is null from definitions where id = $1::uuid
		`, lapsed).Scan(&cleared); err != nil {
			t.Fatalf("read the lapsed side question: %v", err)
		}
		return cleared
	}

	for _, p := range []*dispatchProcess{c, d} {
		p.waitHealthy(t)
		roleProcessID(t, p)
	}
	if err := resumeGate.QueryRow(ctx, `select pg_advisory_unlock($1, hashtext($2))`, advisorystore.LeaseNamespace, conversations.DeliveryResumeLease).Scan(&gated); err != nil || !gated {
		t.Fatalf("release %s: held %v, %v", conversations.DeliveryResumeLease, gated, err)
	}
	pair.a, pair.b = c, d

	isQuestion := func(key string) bool { return strings.HasPrefix(key, "definition:") }
	var heldMu sync.Mutex
	heldQuestions := map[string]bool{}
	go func() {
		for {
			select {
			case send := <-held.arrived:
				if isQuestion(send.subject) {
					heldMu.Lock()
					heldQuestions[send.subject] = true
					heldMu.Unlock()
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	waitUntil(t, time.Minute, "one held side-question send per send worker", func() bool {
		heldMu.Lock()
		defer heldMu.Unlock()
		return len(heldQuestions) >= sendWorkers
	})
	if !lapsedCleared() {
		t.Fatal("the first pass started its side-question sends before it cleared the side question whose wait had ended")
	}
	var firstClaim *time.Time
	if err := pair.database.Pool.QueryRow(ctx, `
		select min(side_question_claimed_at) from definitions where id = any($1::uuid[])
	`, questions).Scan(&firstClaim); err != nil || firstClaim == nil {
		t.Fatalf("read when the first pass claimed its first side question: %v, %v", firstClaim, err)
	}
	cutoff := firstClaim.Add(interval)
	sampledStatements := sampleRoleStatements(t, ctx, pair.database, tagC, tagD)
	tag, periodRead := roleSweepLeaseHolder(t, ctx, pair.database, conversations.DeliveryResumeLease)
	var holder, other *dispatchProcess
	var holderTag, otherTag string
	switch tag {
	case tagC + "/dispatch-leases":
		holder, holderTag, other, otherTag = c, tagC, d, tagD
	case tagD + "/dispatch-leases":
		holder, holderTag, other, otherTag = d, tagD, c, tagC
	}
	stopProbing, probeVerdicts := proveRoleSweepEachInterval(t, ctx, pair.database, interval, []roleSweeper{{tagC, c}, {tagD, d}})
	var refillUntil time.Time
	if holder != nil {
		refillUntil = periodRead.Add(3 * interval)
		refillEnd <- refillUntil
		t.Logf("the first delivery-resume pass began at %s; the backlog is refilled until %s",
			periodRead.Format("15:04:05.000"), refillUntil.Format("15:04:05.000"))
	}
	waitUntil(t, interval, tag+" to settle mention attempts while its side-question sends are held", func() bool {
		return settledBacklog() > 0
	})
	firstVerdict := testwait.Receive(t, "the verdict on the first expired key and spent proof", probeVerdicts)
	if firstVerdict.by == "" {
		t.Fatalf("no logged suggestion-outcomes pass deleted the expired key and spent proof %s, planted at %s while the side-question sends were held, within two intervals: %v",
			firstVerdict.key, firstVerdict.planted.Format("15:04:05.000"), firstVerdict.err)
	}
	if holder == nil {
		t.Fatalf("delivery-resume lease belongs to %q, want C or D", tag)
	}
	waitUntil(t, 2*time.Second, tag+" to log the start of its side-question sends", func() bool {
		return holder.loggedLine(logLine(sendsLog))
	})
	dispatching := lineTime(t, holder.linesMatching(logLine(sendsLog))[0])
	var ended time.Time
	testwait.WithinPolling(t, time.Until(periodRead.Add(passBound)), 20*time.Millisecond, tag+" to end its first delivery-resume pass within its bound", func() bool {
		ended = roleResumePassEnd(t, holder, dispatching)
		return !ended.IsZero()
	})
	statements := sampledStatements()
	if ended.Sub(periodRead) > passBound {
		t.Errorf("%s: first pass ended at %v, want by %v", tag, ended, periodRead.Add(passBound))
	}
	plantedByFirstPass, firstPassSettled := backlogSnapshot()
	if firstPassSettled == 0 || firstPassSettled >= plantedByFirstPass {
		t.Errorf("%s's first pass settled %d of the %d attempts planted, want part of them", tag, firstPassSettled, plantedByFirstPass)
	}
	var lapsedRead struct {
		Agent struct {
			State string `json:"state"`
		} `json:"agent"`
	}
	if err := json.Unmarshal(a.call(t, http.MethodGet, "/api/v2/definitions/"+lapsed, "", http.StatusOK), &lapsedRead); err != nil {
		t.Fatalf("read the definition of the side question whose wait had ended: %v", err)
	}
	if lapsedRead.Agent.State != "none" {
		t.Errorf("once %s's first pass ended, the definition of the side question whose wait had ended reads %q, want none", tag, lapsedRead.Agent.State)
	}
	arrivalsMu.Lock()
	for key, at := range firstArrival {
		if isQuestion(key) && at.After(cutoff) && at.Before(ended) {
			t.Errorf("%s started side-question send %s %v into its first pass, want none after its cutoff at %v", tag, key, at.Sub(periodRead), cutoff.Sub(periodRead))
		}
	}
	var deliveries []listenerArrival
	for _, arrival := range arrivals {
		if !isQuestion(arrival.key) && !arrival.at.Before(periodRead) && arrival.at.Before(ended) {
			deliveries = append(deliveries, arrival)
		}
	}
	arrivalsMu.Unlock()
	var passStatements int
	var late []roleStatement
	for _, statement := range statements {
		if statement.application != holderTag || !roleResumeStatement.MatchString(statement.query) || strings.Contains(statement.query, roleSideQuestionRecord) {
			continue
		}
		switch {
		case statement.started.After(cutoff) && statement.started.Before(ended):
			late = append(late, statement)
		case !statement.started.Before(periodRead) && !statement.started.After(cutoff):
			passStatements++
		}
	}
	t.Logf("%s's first pass: its sampled connections show %d of its statements on the backlog and the side questions before its cutoff at %v, and %d after it",
		tag, passStatements, cutoff.Sub(periodRead).Round(time.Millisecond), len(late))
	if passStatements == 0 {
		t.Errorf("the sampler saw no statement of %s's first pass before its cutoff, so it shows nothing of the statements after it", tag)
	}
	if len(late) > 0 {
		slices.SortFunc(late, func(x, y roleStatement) int { return x.started.Compare(y.started) })
		t.Errorf("%s's first pass started %d statements on the backlog or the side questions after its cutoff at %v, other than the record of a send that had started; the first, %v into the pass: %s",
			tag, len(late), cutoff.Sub(periodRead), late[0].started.Sub(periodRead), strings.Join(strings.Fields(late[0].query), " "))
	}
	var lateSettles int
	var firstLateSettle *time.Time
	if err := pair.database.Pool.QueryRow(ctx, `
		select count(*), min(d.claimed_at) from comment_deliveries d join comments c on c.id = d.comment_id
		where c.issue_key = $1 and c.body like 'A mention no longer held %' and d.state = 'failed'
		  and d.claimed_at > $2 and d.claimed_at < $3
	`, issue, cutoff, ended).Scan(&lateSettles, &firstLateSettle); err != nil {
		t.Fatalf("read the backlog's settles after the first pass's cutoff: %v", err)
	}
	if lateSettles > 0 {
		t.Errorf("%s's first pass began %d settles of the backlog after its cutoff at %v, the first %v into the pass",
			tag, lateSettles, cutoff.Sub(periodRead), firstLateSettle.Sub(periodRead))
	}
	keys := make([]string, 0, len(deliveries))
	for _, arrival := range deliveries {
		keys = append(keys, arrival.key)
	}
	rows, err = pair.database.Pool.Query(ctx, `
		select dedupe_id, min(first_tried_at) from delivery_intents
		where dedupe_id = any($1) and first_tried_at is not null group by dedupe_id
	`, keys)
	if err != nil {
		t.Fatalf("read when the outbox relay first tried the deliveries sent during the first pass: %v", err)
	}
	triedAt := make(map[string]time.Time)
	var triedKey string
	var tried time.Time
	if _, err := pgx.ForEachRow(rows, []any{&triedKey, &tried}, func() error {
		triedAt[triedKey] = tried
		return nil
	}); err != nil {
		t.Fatalf("read when the outbox relay first tried the deliveries sent during the first pass: %v", err)
	}
	relayTried := 0
	for _, arrival := range deliveries {
		if at, ok := triedAt[arrival.key]; !ok || at.After(arrival.at) {
			t.Errorf("%s's first pass sent delivery attempt %s %v into the pass, before the outbox relay first tried it", tag, arrival.key, arrival.at.Sub(periodRead))
			continue
		}
		relayTried++
	}
	t.Logf("%s's first pass: the listener took %d sends of delivery attempts during it, %d of them under a key the outbox relay had already tried",
		tag, len(deliveries), relayTried)
	stopProbing()

	var frozen *dispatchProcess
	testwait.WithinPolling(t, 4*interval, 20*time.Millisecond, "a worker to hold delivery-resume without suggestion-outcomes, the backlog not yet settled", func() bool {
		resumer, _ := roleSweepLeaseHolder(t, ctx, pair.database, conversations.DeliveryResumeLease)
		for _, p := range []struct {
			proc *dispatchProcess
			tag  string
		}{{c, tagC}, {d, tagD}} {
			if resumer != p.tag+"/dispatch-leases" {
				continue
			}
			p.proc.signal(t, syscall.SIGSTOP)
			waitFrozen(t, p.proc, time.Second)
			resumerNow, _ := roleSweepLeaseHolder(t, ctx, pair.database, conversations.DeliveryResumeLease)
			if maintainer, _ := roleSweepLeaseHolder(t, ctx, pair.database, "suggestion-outcomes"); resumerNow == resumer && maintainer != resumer {
				frozen = p.proc
				if p.proc == c {
					other, otherTag = d, tagD
				} else {
					other, otherTag = c, tagC
				}
				return true
			}
			p.proc.signal(t, syscall.SIGCONT)
		}
		return false
	})
	if planted, settled := backlogSnapshot(); settled >= planted {
		t.Fatalf("the backlog was settled before a later pass could hold delivery-resume (%d of %d)", settled, planted)
	}
	defer func() { _ = frozen.Cmd.Process.Signal(syscall.SIGCONT) }()
	plantFrozenProbe := func(key string) (string, time.Time) {
		t.Helper()
		planted := time.Now()
		if err := plantRoleSweepProbe(ctx, pair.database, key); err != nil {
			t.Fatalf("plant the expired key and spent proof %s: %v", key, err)
		}
		return key, planted
	}
	firstFrozen, firstFrozenAt := plantFrozenProbe("maintenance-expired-frozen-1")
	testwait.Span(t, time.Until(firstFrozenAt.Add(interval)), "a second probe one lease interval after the first, so that the passes of two periods are proved")
	secondFrozen, secondFrozenAt := plantFrozenProbe("maintenance-expired-frozen-2")
	for _, probe := range []struct {
		key      string
		planted  time.Time
		deadline time.Time
	}{
		{firstFrozen, firstFrozenAt, firstFrozenAt.Add(2 * interval)},
		{secondFrozen, secondFrozenAt, secondFrozenAt.Add(2 * interval)},
	} {
		waitRoleSweepProbe(t, ctx, pair.database, other, otherTag, probe.key, probe.planted, probe.deadline)
	}
	probed := []string{firstVerdict.key + " by " + firstVerdict.by}
	for verdict := range probeVerdicts {
		if verdict.by == "" {
			t.Errorf("no logged suggestion-outcomes pass deleted the expired key and spent proof %s, planted at %s, within two intervals: %v",
				verdict.key, verdict.planted.Format("15:04:05.000"), verdict.err)
			probed = append(probed, verdict.key+" by none")
			continue
		}
		probed = append(probed, verdict.key+" by "+verdict.by)
	}
	t.Logf("from the first pass's start until a later pass was frozen, the test planted an expired key and a spent proof each interval, deleted by: %s",
		strings.Join(probed, ", "))
	frozen.signal(t, syscall.SIGCONT)
	held.Release()
	settledAtRelease := settledBacklog()

	waitUntil(t, time.Minute, "the relays of C and D to send all 300 owed attempts", func() bool {
		var sent int
		if err := pair.database.Pool.QueryRow(ctx, `
			select count(*) from comment_deliveries where comment_id = any($1::uuid[]) and attempt = 1 and state = 'sent'
		`, ids).Scan(&sent); err != nil {
			t.Fatalf("read the sent attempts: %v", err)
		}
		return sent == attempts
	})
	rows, err = pair.database.Pool.Query(ctx, `
		select i.post_id::text, i.state, coalesce(i.receipt_event_id::text, 'none'),
		       coalesce(e.type = 'comment.delivery' and e.payload->>'comment_id' = i.post_id::text
		                and (e.payload->>'attempt')::int = 1, false)
		from delivery_intents i left join events e on e.id = i.receipt_event_id
		where i.post_kind = $2 and i.post_id = any($1::uuid[]) and i.attempt = 1
	`, ids, model.IntentPostMessage)
	if err != nil {
		t.Fatalf("read the owed deliveries' intents: %v", err)
	}
	type settledIntent struct {
		state, receipt string
		attemptReceipt bool
	}
	intents := make(map[string]settledIntent, attempts)
	var intentPost string
	var intent settledIntent
	if _, err := pgx.ForEachRow(rows, []any{&intentPost, &intent.state, &intent.receipt, &intent.attemptReceipt}, func() error {
		intents[intentPost] = intent
		return nil
	}); err != nil {
		t.Fatalf("read the owed deliveries' intents: %v", err)
	}
	var unrelayed []string
	for _, id := range ids {
		if intent, ok := intents[id]; !ok || intent.state != model.IntentSent || !intent.attemptReceipt {
			unrelayed = append(unrelayed, fmt.Sprintf("%s (intent %q, receipt event %s)", id, intent.state, intent.receipt))
		}
	}
	if len(unrelayed) > 0 {
		t.Errorf("%d of the %d owed deliveries have a sent attempt the outbox relay did not make: the relay's settle marks the intent sent under the attempt's receipt; the first: %s",
			len(unrelayed), attempts, strings.Join(unrelayed[:min(len(unrelayed), 3)], ", "))
	}
	repeats := 0
	for _, id := range ids {
		delivery := commentDelivery("owed message "+id, id+":steer")
		if states := delivery.attempts(t, pair.database); !slices.Equal(states, []string{"1:sent"}) {
			t.Errorf("%s reads %v; want attempt 1 alone, sent", delivery.what, states)
		}
		if receipts := delivery.receipts(t, pair.database); receipts != 1 {
			t.Errorf("%s: attempt 1 has %d delivery receipts, want one", delivery.what, receipts)
		}
		fresh := 0
		for _, send := range listener.sendsUnder(delivery.key) {
			switch {
			case send.Recipient != resumeSession.SessionID:
				t.Errorf("%s: the listener sent to %s under %s, want %s", delivery.what, send.Recipient, delivery.key, resumeSession.SessionID)
			case send.Duplicate:
				repeats++
			default:
				fresh++
			}
		}
		if fresh != 1 {
			t.Errorf("%s: the listener answered %d new sends under %s, want one", delivery.what, fresh, delivery.key)
		}
	}
	t.Logf("the listener answered %d repeats among the sends of the %d owed attempts", repeats, attempts)
	<-refilled
	var backlog int
	waitUntil(t, time.Minute, "C and D to settle the whole backlog", func() bool {
		planted, settled := backlogSnapshot()
		backlog = planted
		return settled == planted
	})
	var lastSettled time.Time
	if err := pair.database.Pool.QueryRow(ctx, `
		select max(e.created_at) from events e join comments c on e.payload->>'comment_id' = c.id::text
		where e.issue_key = $1 and e.type = 'comment.delivery' and c.body like 'A mention no longer held %'
	`, issue).Scan(&lastSettled); err != nil {
		t.Fatalf("read when the backlog's last attempt settled: %v", err)
	}
	t.Logf("the refilled backlog of %d attempts: the first pass began at %s and settled %d in its %v, the refill ended at %s, %d were settled when the listener was let go, and the last settled at %s, %v after the refill ended",
		backlog, periodRead.Format("15:04:05.000"), firstPassSettled, ended.Sub(periodRead).Round(time.Millisecond), refillUntil.Format("15:04:05.000"),
		settledAtRelease, lastSettled.Format("15:04:05.000"), lastSettled.Sub(refillUntil).Round(time.Millisecond))
	var doubled int
	if err := pair.database.Pool.QueryRow(ctx, `
		select count(*) from comments c
		where c.issue_key = $1 and c.body like 'A mention no longer held %'
		  and (select count(*) from events e where e.type = 'comment.delivery' and e.payload->>'comment_id' = c.id::text) <> 1
	`, issue).Scan(&doubled); err != nil {
		t.Fatalf("read the backlog's receipts: %v", err)
	}
	if doubled != 0 {
		t.Errorf("%d attempts of the backlog have other than one receipt, want each settled once", doubled)
	}
	arrivalsMu.Lock()
	defer arrivalsMu.Unlock()
	if at, sent := firstArrival["definition:"+lapsed]; sent {
		t.Errorf("the side question whose wait had ended was first sent at %s, want no send of it", at.Format("15:04:05.000"))
	}
	requireNoClaimOfAHeldSideQuestion(t, pair.database)
}

func recordClaimsOfHeldSideQuestions(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), fmt.Sprintf(`
		create table claims_of_held_questions (id uuid, held timestamptz, taken timestamptz);
		create function record_claim_of_held_question() returns trigger language plpgsql as $$
		begin
			insert into claims_of_held_questions values (new.id, old.side_question_claimed_at, new.side_question_claimed_at);
			return new;
		end $$;
		create trigger claim_of_held_question after update of side_question_claimed_at on definitions for each row
			when (new.side_question_claimed_at < old.side_question_claimed_at + interval '%d milliseconds')
			execute function record_claim_of_held_question();
	`, graphkit.SideQuestionClaimBound.Milliseconds())); err != nil {
		t.Fatalf("record each claim of a side question whose last claim still held: %v", err)
	}
}

func requireNoClaimOfAHeldSideQuestion(t *testing.T, database *store.Store) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select format('%s at %s, while the claim of %s still held', id, taken::time, held::time) from claims_of_held_questions order by taken
	`)
	if err != nil {
		t.Fatalf("read the claims of held side questions: %v", err)
	}
	claims, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the claims of held side questions: %v", err)
	}
	if len(claims) != 0 {
		t.Errorf("two workers worked on one side question at once: %d times a worker claimed a question that another still held, the first %s", len(claims), claims[0])
	}
}

func roleResumePassEnd(t *testing.T, p *dispatchProcess, dispatched time.Time) time.Time {
	t.Helper()
	for _, line := range p.linesMatching(logLine(leaseRan, "lease", conversations.DeliveryResumeLease)) {
		if at := lineTime(t, line); !at.Before(dispatched) {
			return at
		}
	}
	return time.Time{}
}

func roleSweepLeaseHolder(t *testing.T, ctx context.Context, database *store.Store, lease string) (string, time.Time) {
	t.Helper()
	var tag string
	var periodRead time.Time
	if err := database.Pool.QueryRow(ctx, `
		select split_part(a.application_name, ' ', 1), a.query_start from pg_locks l join pg_stat_activity a using (pid)
		where a.datname = current_database() and l.locktype = 'advisory' and l.granted and l.objsubid = 2
		  and l.classid = $2::int::oid and l.objid = hashtext($1)::oid
	`, lease, advisorystore.LeaseNamespace).Scan(&tag, &periodRead); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the backend holding %s: %v", lease, err)
	}
	return tag, periodRead
}

func plantRoleSweepProbe(ctx context.Context, database *store.Store, key string) error {
	_, err := database.Pool.Exec(ctx, `
		with expired as (
			insert into request_keys (login, idempotency_key, request_digest, method, path, created_at)
			values ($1, $2, 'digest', 'POST', '/api/v1/issues', now() - interval '2 days')
		)
		insert into dpop_proofs (jti, htu, expires_at) values ($2, 'https://dispatch.test/', now() - interval '1 hour')
	`, dispatchTestLogin, key)
	return err
}

func roleSweepProbesGone(ctx context.Context, database *store.Store, keys []string) (map[string]bool, error) {
	rows, err := database.Pool.Query(ctx, `
		select k from unnest($2::text[]) as k
		where not exists (select from request_keys where login = $1 and idempotency_key = k)
		  and not exists (select from dpop_proofs where jti = k)
	`, dispatchTestLogin, keys)
	if err != nil {
		return nil, err
	}
	gone, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(gone))
	for _, key := range gone {
		set[key] = true
	}
	return set, nil
}

func waitRoleSweepProbe(t *testing.T, ctx context.Context, database *store.Store, p *dispatchProcess, name, key string, planted, deadline time.Time) {
	t.Helper()
	testwait.WithinPolling(t, time.Until(deadline), 20*time.Millisecond,
		name+" to delete the expired key and proof "+key+" in a logged pass within two intervals", func() bool {
			gone, err := roleSweepProbesGone(ctx, database, []string{key})
			if err != nil {
				t.Fatalf("read expired key and spent proof %s: %v", key, err)
			}
			if !gone[key] {
				return false
			}
			by, err := roleSweepDeleter([]roleSweeper{{tag: name, proc: p}}, planted, deadline)
			if err != nil {
				t.Fatal(err)
			}
			return by != ""
		})
}

type roleSweeper struct {
	tag  string
	proc *dispatchProcess
}

type roleSweepProbe struct {
	key                         string
	planted, lastSeen, deadline time.Time
	by                          string
	err                         error
}

func roleSweepDeleter(sweepers []roleSweeper, lastSeen, deadline time.Time) (string, error) {
	var by string
	var first time.Time
	for _, sweeper := range sweepers {
		for _, line := range sweeper.proc.linesMatching(logLine(leaseRan, "lease", "suggestion-outcomes")) {
			at, err := parseLineTime(line)
			if err != nil {
				return "", err
			}
			if at.Before(lastSeen.Truncate(time.Millisecond)) || at.After(deadline) {
				continue
			}
			if by == "" || at.Before(first) {
				by, first = sweeper.tag, at
			}
		}
	}
	return by, nil
}

func proveRoleSweepEachInterval(t *testing.T, ctx context.Context, database *store.Store, interval time.Duration, sweepers []roleSweeper) (stopPlanting func(), verdicts <-chan roleSweepProbe) {
	t.Helper()
	stop := make(chan struct{})
	decided := make(chan roleSweepProbe, 64)
	go func() {
		defer close(decided)
		sow := time.NewTicker(interval)
		defer sow.Stop()
		poll := time.NewTicker(50 * time.Millisecond)
		defer poll.Stop()
		var open []roleSweepProbe
		round := 0
		plant := func() {
			round++
			probe := roleSweepProbe{key: fmt.Sprintf("maintenance-expired-%d", round), planted: time.Now()}
			probe.lastSeen, probe.deadline = probe.planted, probe.planted.Add(2*interval)
			if probe.err = plantRoleSweepProbe(ctx, database, probe.key); probe.err != nil {
				decided <- probe
				return
			}
			open = append(open, probe)
		}
		plant()
		planting := stop
		for planting != nil || len(open) > 0 {
			select {
			case <-ctx.Done():
				return
			case <-planting:
				planting = nil
			case <-sow.C:
				if planting != nil {
					plant()
				}
			case <-poll.C:
			}
			if len(open) == 0 {
				continue
			}
			keys := make([]string, 0, len(open))
			for _, probe := range open {
				keys = append(keys, probe.key)
			}
			read := time.Now()
			gone, err := roleSweepProbesGone(ctx, database, keys)
			now := time.Now()
			kept := open[:0]
			for _, probe := range open {
				if gone[probe.key] {
					probe.by, probe.err = roleSweepDeleter(sweepers, probe.lastSeen, probe.deadline)
				} else if err == nil {
					probe.lastSeen = read
				}
				switch {
				case err != nil:
					probe.err = err
					decided <- probe
				case probe.err != nil || probe.by != "" || now.After(probe.deadline):
					decided <- probe
				default:
					kept = append(kept, probe)
				}
			}
			open = kept
		}
	}()
	var once sync.Once
	stopPlanting = func() { once.Do(func() { close(stop) }) }
	t.Cleanup(func() {
		stopPlanting()
		for range decided {
		}
	})
	return stopPlanting, decided
}

type roleStatement struct {
	application, query string
	started            time.Time
}

var roleResumeStatement = regexp.MustCompile(`\b(comment_deliveries|definitions)\b`)

const roleSideQuestionRecord = "side_question_claimed_at = $2"

func sampleRoleStatements(t *testing.T, ctx context.Context, database *store.Store, applications ...string) (stop func() []roleStatement) {
	t.Helper()
	halt := make(chan struct{})
	sampled := make(chan []roleStatement, 1)
	go func() {
		type statementKey struct {
			pid     int32
			started int64
		}
		seen := make(map[statementKey]roleStatement)
		defer func() { sampled <- slices.Collect(maps.Values(seen)) }()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-halt:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			rows, err := database.Pool.Query(ctx, `
				select pid, split_part(application_name, ' ', 1), query, query_start from pg_stat_activity
				where datname = current_database() and split_part(application_name, ' ', 1) = any($1) and query_start is not null
			`, applications)
			if err == nil {
				var pid int32
				var statement roleStatement
				_, err = pgx.ForEachRow(rows, []any{&pid, &statement.application, &statement.query, &statement.started}, func() error {
					seen[statementKey{pid, statement.started.UnixNano()}] = statement
					return nil
				})
			}
			if err != nil {
				if ctx.Err() == nil {
					t.Errorf("sample the statements of %v: %v", applications, err)
				}
				return
			}
		}
	}()
	var once sync.Once
	var statements []roleStatement
	stop = func() []roleStatement {
		once.Do(func() {
			close(halt)
			statements = <-sampled
		})
		return statements
	}
	t.Cleanup(func() { stop() })
	return stop
}
