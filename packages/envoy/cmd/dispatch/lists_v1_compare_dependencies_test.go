//go:build basebuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type v1SameDependency struct {
	key, session, route, routeStatus, routeHolder    string
	claimState                                       string
	ask, reply, comment, commentBefore, commentAfter string
	removed                                          model.Ask
	mention, referenceRead                           string
	referenceNodeKind, referenceNodeID               string
	referenceDirection                               string
	referenceEdges                                   map[string]int64
	since, after, finalCursor                        string
}

func startV1SameProcessForFixtures(t *testing.T, databaseURL string, options dispatchOptions) *dispatchProcess {
	t.Helper()
	_, options.NATSURL = testnats.Start(t)
	bustest.ProvisionURL(t, options.NATSURL, 1)
	return startDispatchProcessWith(t, databaseURL, options)
}

func (f *v1SameFixtures) dependencySubjects() []v1SameSubject {
	subjects := f.peopleSubjects()
	for n := range subjects {
		subjects[n].key = f.dependencies[n].key
		subjects[n].dependency = &f.dependencies[n]
	}
	return subjects
}

func (f *v1SameFixtures) answerSubjects() []v1SameSubject {
	subjects := f.dependencySubjects()
	for n := range subjects {
		subjects[n].query = url.Values{"since": {f.answerSince}}.Encode()
	}
	return subjects
}

func (f *v1SameFixtures) answerChangeSubjects() []v1SameSubject {
	subjects := f.dependencySubjects()
	for n := range subjects {
		subjects[n].query = url.Values{"after": {f.answerCursor}}.Encode()
	}
	return subjects
}

func (f *v1SameFixtures) referenceBatchSubjects() []v1SameSubject {
	subjects := f.dependencySubjects()
	for n := range subjects {
		d := subjects[n].dependency
		subjects[n].query = url.Values{"read": {d.referenceRead, "/api/v1/asks/" + d.ask}}.Encode()
	}
	return subjects
}

func (f *v1SameFixtures) routedIssueSubjects() []v1SameSubject {
	subjects := f.dependencySubjects()
	for n := range subjects {
		if n != 0 {
			subjects[n].query = url.Values{"label": {"v1-set-" + strconv.Itoa(n)}}.Encode()
		}
	}
	return subjects
}

func (f *v1SameFixtures) eventSubjects() []v1SameSubject {
	subjects := f.peopleSubjects()
	for n := range subjects {
		limit := 100
		if n == 0 {
			limit = 1000
		}
		subjects[n].query = url.Values{"after": {strconv.FormatInt(f.eventAfter[n], 10)}, "limit": {strconv.Itoa(limit)}}.Encode()
		subjects[n].eventIDs = f.eventPresent[n]
		subjects[n].eventCutIDs = f.eventAtCut[n]
	}
	return subjects
}

func v1SameAsk(t *testing.T, head *dispatchProcess, key, session, recipient, question string) model.Ask {
	t.Helper()
	body := censusAgentCall(t, head, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": question, "asked_of": recipient,
		"options": []map[string]string{{"label": "Proceed"}, {"label": "Hold"}},
		"actor":   map[string]string{"kind": "session", "id": session},
	}, http.StatusCreated)
	return v1SameDecode[model.Ask](t, body)
}

func writeV1SameDependencies(t *testing.T, head *dispatchProcess, conn *pgx.Conn, f *v1SameFixtures, corpus listseed.Corpus) {
	t.Helper()
	ctx := context.Background()
	for n := range v1SameSubjects {
		if _, err := conn.Exec(ctx, `insert into people (email) values ($1) on conflict (email) do nothing`, listseed.Login(n)); err != nil {
			t.Fatalf("record comparison recipient %s: %v", listseed.Login(n), err)
		}
	}
	var since time.Time
	if err := conn.QueryRow(ctx, `select clock_timestamp() - interval '1 minute'`).Scan(&since); err != nil {
		t.Fatalf("read the answers' fixed window start: %v", err)
	}
	f.answerSince = since.UTC().Format(time.RFC3339Nano)
	f.dependencies = make([]v1SameDependency, v1SameSubjects)
	for n, issue := range f.issues {
		_, header := v1SameReader(n)
		session := listseed.SessionID(n * 10)
		claimState := "live"
		if n == v1SameSubjects-1 {
			session, claimState = listseed.SessionID(29), "unresponsive"
		}
		d := &f.dependencies[n]
		*d = v1SameDependency{key: issue.key, session: session, claimState: claimState, since: f.answerSince}
		labels := []string{}
		for offset := range 3 {
			labels = append(labels, "v1-set-"+strconv.Itoa((n+offset)%v1SameSubjects))
		}
		head.call(t, http.MethodPatch, "/api/v1/issues/"+issue.key,
			censusBody(t, map[string]any{"route": "session:" + session, "labels": labels}), http.StatusOK)
		censusAgentCall(t, head, http.MethodPost, "/api/v1/issues/"+issue.key+"/claim", map[string]any{
			"actor": map[string]any{"kind": "session", "id": session, "origin": map[string]string{"session_title": "Comparison worker"}},
		}, http.StatusOK)
		if n == 0 {
			d.ask = corpus.IssueAsk
			head.call(t, http.MethodPut, "/api/v1/asks/"+d.ask+"/asked-of",
				censusBody(t, map[string]string{"asked_of": listseed.Login(n)}), http.StatusOK)
		} else {
			opened := v1SameAsk(t, head, issue.key, session, listseed.Login(n), "Which option should "+issue.key+" use?")
			d.ask = opened.ID
		}
		d.reply = v1SameComment(t, head, "/api/v1/issues/"+issue.key+"/comments", header,
			"The routed ask has a reply before the cut.", map[string]any{"ask_id": d.ask})
		d.commentBefore = "The published answer item on " + issue.key + "."
		d.commentAfter = "The edited published answer item on " + issue.key + "."
		d.comment = v1SameComment(t, head, "/api/v1/issues/"+issue.key+"/comments", header, d.commentBefore, nil)
		removable := v1SameAsk(t, head, issue.key, session, listseed.Login(n), "Should "+issue.key+"'s temporary answer remain in the session's list?")
		answered := head.send(t, http.MethodPost, "/api/v1/asks/"+removable.ID+"/answer",
			censusBody(t, map[string]any{"selected": []string{"Proceed"}, "text": "A published answer that settlement will retract.", "expected_edited_at": removable.EditedAt}), header)
		if answered.status != http.StatusOK {
			t.Fatalf("answer the removable ask %s: %s", removable.ID, answered)
		}
		d.removed = v1SameDecode[model.Ask](t, answered.body)
	}
	for n := range 64 {
		v1SameComment(t, head, "/api/v1/issues/"+f.dependencies[0].key+"/comments", asUser(listseed.Login(0)),
			fmt.Sprintf("Recent published item %d for the largest answers list.", n), nil)
	}
	var referenceSince int64
	if err := conn.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&referenceSince); err != nil {
		t.Fatalf("read the event before the sequenced mentions: %v", err)
	}
	for n, issue := range f.issues {
		target := f.dependencies[(n+1)%len(f.dependencies)]
		body := "A sequenced mention of dispatch://" + target.key + "/ask/" + target.ask
		if n != 0 && target.key != listseed.BigIssue {
			body += " and dispatch://" + f.dependencies[0].key + "/ask/" + f.dependencies[0].ask
		}
		_, header := v1SameReader(n)
		f.dependencies[n].mention = v1SameComment(t, head, "/api/v1/issues/"+issue.key+"/comments", header, body+".", nil)
	}
	awaitV1SameDependenciesSettled(t, conn, true)
	for n := range f.dependencies {
		d := &f.dependencies[n]
		d.route, d.routeStatus, d.routeHolder = "session:"+d.session, "live", d.session
		switch n % 4 {
		case 0:
			d.route, d.routeHolder = "role:role-0", listseed.SessionID(0)
		case 1:
			d.route, d.routeStatus, d.routeHolder = "session:"+listseed.SessionID(29), "holder_unresponsive", listseed.SessionID(29)
		case 2:
			d.route, d.routeStatus, d.routeHolder = "session:ses-not-in-the-stored-roster", "no_holder", ""
		}
		if n == v1SameSubjects-1 {
			d.route, d.routeStatus, d.routeHolder = "role:role-29", "holder_unresponsive", listseed.SessionID(29)
		}
		head.call(t, http.MethodPatch, "/api/v1/issues/"+d.key,
			censusBody(t, map[string]string{"route": d.route}), http.StatusOK)
		query := url.Values{"to": {"dispatch://" + d.key + "/ask/" + d.ask}, "since": {strconv.FormatInt(referenceSince, 10)}, "kind": {"mentions"}}
		d.referenceNodeKind, d.referenceNodeID, d.referenceDirection = "ask", d.ask, "in"
		statement := `
			select distinct c.id::text, r.source_seq
			from refs r join comments c on r.from_id = c.id::text
			where r.from_kind = 'comment' and r.to_kind = 'ask' and r.to_id = $1
			  and r.kind = 'mentions' and r.source_seq > $2
		`
		node := d.ask
		if n%2 == 1 {
			query.Del("to")
			query.Set("from", "dispatch://"+d.key+"/comment/"+d.mention)
			d.referenceNodeKind, d.referenceNodeID, d.referenceDirection = "comment", d.mention, "out"
			statement = `
				select distinct r.to_id, r.source_seq from refs r
				where r.from_kind = 'comment' and r.from_id = $1 and r.to_kind = 'ask'
				  and r.kind = 'mentions' and r.source_seq > $2
			`
			node = d.mention
		}
		d.referenceRead = "/api/v1/references?" + query.Encode()
		d.referenceEdges = make(map[string]int64)
		rows, err := conn.Query(ctx, statement, node, referenceSince)
		if err != nil {
			t.Fatalf("read the sequenced mentions for %s: %v", d.referenceRead, err)
		}
		var seq int64
		var other string
		if _, err := pgx.ForEachRow(rows, []any{&other, &seq}, func() error {
			d.referenceEdges[other] = seq
			return nil
		}); err != nil {
			t.Fatalf("collect the sequenced mentions for %s: %v", d.referenceRead, err)
		}
		if len(d.referenceEdges) == 0 {
			t.Fatalf("%s has no source-sequenced mention after event %d", d.referenceRead, referenceSince)
		}
		want := 1
		if n == 0 {
			want = v1SameSubjects - 1
		} else if n%2 == 1 && n != v1SameSubjects-1 {
			want = 2
		}
		if len(d.referenceEdges) != want {
			t.Fatalf("%s has %d sequenced mentioning nodes, want %d from the explicit comment fixtures", d.referenceRead, len(d.referenceEdges), want)
		}
	}
	awaitV1SameDependenciesSettled(t, conn, true)
}

func awaitV1SameDependenciesSettled(t *testing.T, conn *pgx.Conn, publish bool) {
	t.Helper()
	testwait.Until(t, "the comparison's source publications and block indexes to settle", func() (string, bool) {
		var documents, settlements, notices, unpublished int
		if _, err := conn.Exec(context.Background(), `update document_edit_notices set due_at = now() where due_at > now()`); err != nil {
			t.Fatalf("make the fixture's edit notices due before the paired reads: %v", err)
		}
		if err := conn.QueryRow(context.Background(), `
			select (select count(*) from document_block_versions where version is null or store_owed_at is not null),
			       (select count(*) from doc_settlements_pending),
			       (select count(*) from document_edit_notices where due_at is not null),
			       (select count(*) from events where published_at is null
			          and type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved'))
		`).Scan(&documents, &settlements, &notices, &unpublished); err != nil {
			t.Fatalf("read the comparison's pending source work: %v", err)
		}
		return fmt.Sprintf("%d documents, %d settlements, %d notices, %d unpublished person-word events",
				documents, settlements, notices, unpublished),
			documents+settlements+notices == 0 && (!publish || unpublished == 0)
	})
}

func finishV1SameDependencies(t *testing.T, head *dispatchProcess, conn *pgx.Conn, f *v1SameFixtures) {
	t.Helper()
	ctx := context.Background()
	awaitV1SameDependenciesSettled(t, conn, true)
	f.answerCursor = settledV1SameAnswers(t, head, conn, &f.dependencies[0]).Cursor
	for n := range f.dependencies {
		d := &f.dependencies[n]
		full := settledV1SameAnswers(t, head, conn, d)
		if !slices.ContainsFunc(full.Items, func(item displaymodel.SessionAnswerWithTrees) bool {
			return item.Kind == "answer" && item.ID == d.removed.ID
		}) || !slices.ContainsFunc(full.Items, func(item displaymodel.SessionAnswerWithTrees) bool {
			return item.Kind == "comment" && item.ID == d.comment && item.Text == d.commentBefore
		}) {
			t.Fatalf("%s's full read has no removable published answer or original comment: %+v", d.session, full)
		}
		if full.Cursor == "" || full.Cursor != f.answerCursor {
			t.Fatalf("%s's cursor %q differs from the shared actual cursor %q", d.session, full.Cursor, f.answerCursor)
		}
		var published bool
		if err := conn.QueryRow(ctx, `
			select published_at is not null and published_destinations @> array[$2::text]
			from events where type = 'ask.answered' and payload->>'id' = $1
		`, d.removed.ID, contracts.LegacyAgentSubject(d.session)).Scan(&published); err != nil || !published {
			t.Fatalf("answer %s was not published to %s's actual topic: published=%t, %v", d.removed.ID, d.session, published, err)
		}
		t.Logf("v1 shared dependency %d: issue=%s session=%s route=%s ask=%s reply=%s comment=%s removable_answer=%s references=%s edges=%v",
			n, d.key, d.session, d.route, d.ask, d.reply, d.comment, d.removed.ID, d.referenceRead, d.referenceEdges)
	}
	cursor, err := sessionanswers.ParseCursor(f.answerCursor)
	if err != nil || !cursor.Unsettled.IsZero() {
		t.Fatalf("the shared answers cursor %q is not a settled actual position: %+v, %v", f.answerCursor, cursor, err)
	}
	for n := range f.dependencies {
		d := &f.dependencies[n]
		_, header := v1SameReader(n)
		edited := head.send(t, http.MethodPatch, "/api/v1/comments/"+d.comment,
			censusBody(t, map[string]string{"body": d.commentAfter}), header)
		if edited.status != http.StatusOK {
			t.Fatalf("edit the changed answer item %s: %s", d.comment, edited)
		}
		retractV1SameAnswer(t, conn, d.removed)
		d.after = f.answerCursor
	}
	awaitV1SameDependenciesSettled(t, conn, true)
	var following int
	if err := conn.QueryRow(ctx, `select count(*) from events where id > $1`, cursor.ID).Scan(&following); err != nil || following == 0 || following > 250 {
		t.Fatalf("the shared answers cursor has %d following events, want 1..250: %v", following, err)
	}
	t.Logf("the shared actual answers cursor %s has %d following events before the paired reads", f.answerCursor, following)
}

func settleV1SameAskIndexes(t *testing.T, conn *pgx.Conn, f *v1SameFixtures) {
	t.Helper()
	ctx := context.Background()
	keys := make([]string, len(f.issues))
	for n, issue := range f.issues {
		keys[n] = issue.key
	}
	var eventIDs []int64
	for n := range f.eventPresent {
		eventIDs = append(eventIDs, f.eventPresent[n]...)
		eventIDs = append(eventIDs, f.eventAtCut[n]...)
	}
	rows, err := conn.Query(ctx, `
		select a.id::text from asks a
		where a.issue_key = any($1::text[])
		   or a.id::text in (select e.payload->>'id' from events e where e.id = any($2::bigint[]) and e.type like 'ask.%')
		order by a.id
	`, keys, eventIDs)
	if err != nil {
		t.Fatalf("list the asks read by the comparison's issue lists and event pages: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect the comparison's actual ask identities: %v", err)
	}
	for _, id := range ids {
		if _, err := refs.IndexOwedItemBlocks(ctx, conn, refs.OwedItemBlock{Kind: refs.ItemAsk, ID: id}, text.Origins{}); err != nil {
			t.Fatalf("settle comparison ask %s's part index: %v", id, err)
		}
	}
	var present, owed int
	if err := conn.QueryRow(ctx, `
		select count(*), count(*) filter (where owed_at is not null or body_sha256 is null or revision = 0)
		from ask_block_state where ask_id = any($1::uuid[])
	`, ids).Scan(&present, &owed); err != nil || present != len(ids) || owed != 0 {
		t.Fatalf("comparison ask indexes: %d present, %d owed; want %d settled: %v", present, owed, len(ids), err)
	}
	t.Logf("settled the %d concrete comparison ask indexes before paired reads", present)
}

func retractV1SameAnswer(t *testing.T, conn *pgx.Conn, ask model.Ask) {
	t.Helper()
	ctx := context.Background()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the answer's settlement: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	broker := events.NewBroker()
	if err := broker.LockOwners(ctx, tx, model.Event{IssueKey: ask.IssueKey}); err != nil {
		t.Fatalf("lock the retracted answer's actual owner: %v", err)
	}
	var at time.Time
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatalf("date the answer's settlement: %v", err)
	}
	resolution := model.AskResolution{Kind: "retracted", Reason: "The temporary answer is no longer applicable.", Actor: model.Actor{Kind: "system", ID: "document-settlement"}, At: at}
	ask.State, ask.Answer, ask.Resolution = "resolved", nil, &resolution
	written, err := broker.Append(ctx, tx, model.Event{IssueKey: ask.IssueKey, Type: "ask.resolved", Actor: resolution.Actor,
		Payload: model.NewAskEventPayload(ask, model.ReferenceChanges{}, "")})
	if err != nil {
		t.Fatalf("append the answer's retraction: %v", err)
	}
	change := asks.Recorded(asks.StateResolved, nil, &resolution)
	change.Who, change.At, change.Event = resolution.Actor, at, written.ID
	if _, err := asks.SettleAtOnce(ctx, tx, ask.ID, change); err != nil {
		t.Fatalf("retract the answer on its actual ask node: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the answer's retraction: %v", err)
	}
}

func prepareV1SameDependencyReads(t *testing.T, head, base *dispatchProcess, conn *pgx.Conn, f *v1SameFixtures) {
	t.Helper()
	ctx := context.Background()
	awaitV1SameDependenciesSettled(t, conn, false)
	final := settledV1SameAnswers(t, head, conn, &f.dependencies[0])
	other := settledV1SameAnswers(t, base, conn, &f.dependencies[0])
	if final.Cursor != other.Cursor {
		t.Fatalf("the builds reached different actual source positions before comparison: head=%q base=%q", final.Cursor, other.Cursor)
	}
	position, err := sessionanswers.ParseCursor(final.Cursor)
	if err != nil {
		t.Fatalf("parse the final actual source cursor: %v", err)
	}
	f.sourceEvent = position.ID
	after, err := sessionanswers.ParseCursor(f.answerCursor)
	if err != nil {
		t.Fatalf("parse the shared change cursor: %v", err)
	}
	var following int
	if err := conn.QueryRow(ctx, `select count(*) from events where id > $1`, after.ID).Scan(&following); err != nil || following == 0 || following > 250 {
		t.Fatalf("the final source has %d events after the shared change cursor, want 1..250: %v", following, err)
	}
	for n := range f.dependencies {
		f.dependencies[n].finalCursor = final.Cursor
	}
	f.eventAfter = make([]int64, v1SameSubjects)
	f.eventPresent = make([][]int64, v1SameSubjects)
	f.eventAtCut = make([][]int64, v1SameSubjects)
	var cutNewest int64
	if err := conn.QueryRow(ctx, `select max(id) from events where created_at <= $1::timestamptz`, f.cut).Scan(&cutNewest); err != nil {
		t.Fatalf("read the newest event at the cut: %v", err)
	}
	var afterCut int64
	if err := conn.QueryRow(ctx, `select id from events where id > $1 order by id limit 1`, cutNewest).Scan(&afterCut); err != nil {
		t.Fatalf("read an actual global cursor beyond the cut: %v", err)
	}
	before, err := conn.Query(ctx, `select id from events where id < $1 order by id desc limit 28`, cutNewest)
	if err != nil {
		t.Fatalf("read the global page positions around the cut: %v", err)
	}
	positions, err := pgx.CollectRows(before, pgx.RowTo[int64])
	if err != nil || len(positions) != 28 {
		t.Fatalf("collect the global page positions: %d positions, %v", len(positions), err)
	}
	for n := range v1SameSubjects {
		limit := 100
		switch n {
		case 0:
			limit = 1000
		case v1SameSubjects - 1:
			f.eventAfter[n] = afterCut
		default:
			f.eventAfter[n] = positions[len(positions)-n]
		}
		for _, atCut := range []bool{false, true} {
			query := `select id from events where id > $1 order by id limit $2`
			args := []any{f.eventAfter[n], limit}
			if atCut {
				query = `select id from events where id > $1 and id <= $3 and created_at <= $4::timestamptz order by id limit $2`
				args = append(args, cutNewest, f.cut)
			}
			rows, err := conn.Query(ctx, query, args...)
			if err != nil {
				t.Fatalf("read the bounded event page's expected IDs: %v", err)
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
			if err != nil {
				t.Fatalf("collect the bounded event page's expected IDs: %v", err)
			}
			if atCut {
				f.eventAtCut[n] = ids
			} else {
				f.eventPresent[n] = ids
			}
		}
		if len(f.eventPresent[n]) == 0 || (n != 0 && slices.Equal(f.eventPresent[n], f.eventAtCut[n])) {
			t.Fatalf("global page %d has no present events or does not distinguish the cut: present=%v cut=%v", n, f.eventPresent[n], f.eventAtCut[n])
		}
	}
	if len(f.eventPresent[0]) != 1000 || len(f.eventAtCut[v1SameSubjects-1]) != 0 || f.eventAfter[v1SameSubjects-1] <= cutNewest {
		t.Fatal("the global pages omit the full largest page or the cursor beyond the cut's newest event")
	}
	settleV1SameAskIndexes(t, conn, f)
}

func settledV1SameAnswers(t *testing.T, process *dispatchProcess, conn *pgx.Conn, d *v1SameDependency) displaymodel.SessionAnswersResponse {
	t.Helper()
	var answer displaymodel.SessionAnswersResponse
	testwait.Until(t, "the real full answers read to carry the settled final event position", func() (string, bool) {
		var newest int64
		var createdAt time.Time
		if err := conn.QueryRow(context.Background(), `select id, created_at from events order by id desc limit 1`).Scan(&newest, &createdAt); err != nil {
			t.Fatalf("read the latest actual source event: %v", err)
		}
		response := process.send(t, http.MethodGet, "/api/v1/agents/"+d.session+"/answers?"+url.Values{"since": {d.since}}.Encode(), "", asUser(listseed.Login(0)))
		if response.status != http.StatusOK {
			t.Fatalf("read the actual full answers cursor: %s", response)
		}
		answer = v1SameDecode[displaymodel.SessionAnswersResponse](t, response.body)
		position, err := sessionanswers.ParseCursor(answer.Cursor)
		if err != nil {
			t.Fatalf("parse the actual full answers cursor %q: %v", answer.Cursor, err)
		}
		return fmt.Sprintf("cursor=%s newest=%d at=%s", answer.Cursor, newest, createdAt),
			position.ID == newest && position.CreatedAt.Equal(createdAt) && position.Unsettled.IsZero()
	})
	return answer
}

func v1SameDecode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var answer T
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode the real v1 read: %v: %s", err, clipped(body))
	}
	return answer
}

func v1SameDecodeRead[T any](t *testing.T, cell v1SameCell, body []byte) (T, bool) {
	t.Helper()
	var answer T
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Errorf("%s: decode the real v1 read: %v: %s", cell.describe(""), err, clipped(body))
		return answer, false
	}
	return answer, true
}

func assertV1SameEvents(t *testing.T, cell v1SameCell, body []byte) {
	t.Helper()
	answer, ok := v1SameDecodeRead[[]model.Event](t, cell, body)
	if !ok {
		return
	}
	ids := make([]int64, len(answer))
	for n := range answer {
		ids[n] = answer[n].ID
	}
	want := cell.subject.eventIDs
	if cell.atCut {
		want = cell.subject.eventCutIDs
	}
	if !slices.Equal(ids, want) {
		t.Errorf("%s: event IDs = %v, want exactly %v", cell.describe(""), ids, want)
	}
}

func assertV1SameAnswers(t *testing.T, cell v1SameCell, body []byte) {
	t.Helper()
	d := cell.subject.dependency
	answer, ok := v1SameDecodeRead[displaymodel.SessionAnswersResponse](t, cell, body)
	if !ok {
		return
	}
	wantCursor, wantText := d.finalCursor, d.commentAfter
	if cell.atCut {
		wantCursor, wantText = "", d.commentBefore
	}
	since, err := time.Parse(time.RFC3339Nano, d.since)
	if err != nil || answer.SessionID != d.session || !answer.Since.Equal(since) || answer.Cursor != wantCursor || answer.Total != len(answer.Items) || len(answer.Items) == 0 {
		t.Errorf("%s: full answers have session=%q since=%s cursor=%q total=%d items=%d; want %s since=%s cursor=%q and nonempty complete items",
			cell.describe(""), answer.SessionID, answer.Since, answer.Cursor, answer.Total, len(answer.Items), d.session, d.since, wantCursor)
	}
	if !slices.ContainsFunc(answer.Items, func(item displaymodel.SessionAnswerWithTrees) bool {
		return item.Kind == "comment" && item.ID == d.comment && item.Text == wantText
	}) {
		t.Errorf("%s: full answers omit published comment %s at %q", cell.describe(""), d.comment, wantText)
	}
	removed := slices.ContainsFunc(answer.Items, func(item displaymodel.SessionAnswerWithTrees) bool {
		return item.Kind == "answer" && item.ID == d.removed.ID
	})
	if removed != cell.atCut {
		t.Errorf("%s: removable answer %s present=%t, want %t", cell.describe(""), d.removed.ID, removed, cell.atCut)
	}
	if d.key == listseed.BigIssue && len(answer.Items) < 64 {
		t.Errorf("%s: the largest recent answers list holds only %d items", cell.describe(""), len(answer.Items))
	}
}

func assertV1SameAnswerChanges(t *testing.T, cell v1SameCell, body []byte) {
	t.Helper()
	d := cell.subject.dependency
	answer, ok := v1SameDecodeRead[displaymodel.SessionAnswersChanges](t, cell, body)
	if !ok {
		return
	}
	if cell.atCut {
		if answer.SessionID != d.session || answer.Cursor != d.after || answer.Changed == nil || len(answer.Changed) != 0 || answer.Removed == nil || len(answer.Removed) != 0 {
			t.Errorf("%s: cut changes = %+v, want the unchanged shared cursor and empty arrays", cell.describe(""), answer)
		}
		return
	}
	if answer.SessionID != d.session || answer.Cursor != d.finalCursor || len(answer.Changed) != 1 ||
		answer.Changed[0].Kind != "comment" || answer.Changed[0].ID != d.comment || answer.Changed[0].Text != d.commentAfter || answer.Changed[0].EditedAt == nil ||
		len(answer.Removed) != 1 || answer.Removed[0] != (model.SessionAnswerRef{Kind: "answer", ID: d.removed.ID}) {
		t.Errorf("%s: changes = %+v, want edited comment %s and removed answer %s at %s", cell.describe(""), answer, d.comment, d.removed.ID, d.finalCursor)
	}
}

func assertV1SameReferences(t *testing.T, cell v1SameCell, body []byte) {
	t.Helper()
	d := cell.subject.dependency
	answer, ok := v1SameDecodeRead[model.GraphReferences](t, cell, body)
	if !ok {
		return
	}
	if answer.Node.Kind != d.referenceNodeKind || answer.Node.ID != d.referenceNodeID || len(answer.Edges) != len(d.referenceEdges) {
		t.Errorf("%s: since references name %s %s with %d edges, want %s %s and %d actual sequenced mentions",
			cell.describe(""), answer.Node.Kind, answer.Node.ID, len(answer.Edges), d.referenceNodeKind, d.referenceNodeID, len(d.referenceEdges))
	}
	seen := make(map[string]bool, len(answer.Edges))
	for _, edge := range answer.Edges {
		other, kind := edge.Node.ID, edge.Node.Kind
		if d.referenceDirection == "in" {
			parent := edge.Node.Parent
			if kind != "block" || parent == nil || parent.Kind != "comment" || edge.Node.BlockID == "" ||
				edge.Node.ID != "comment/"+parent.ID+"#"+edge.Node.BlockID {
				t.Errorf("%s: incoming mention has an invalid comment block %+v", cell.describe(""), edge.Node)
				continue
			}
			other, kind = parent.ID, parent.Kind
		}
		seq, held := d.referenceEdges[other]
		wantKind := "comment"
		if d.referenceDirection == "out" {
			wantKind = "ask"
		}
		if !held || seen[other] || kind != wantKind || edge.Kind != "mentions" || edge.Direction != d.referenceDirection ||
			edge.SourceSeq == nil || *edge.SourceSeq != seq {
			t.Errorf("%s: unexpected or repeated sequenced mention %+v, expected other nodes and events %v", cell.describe(""), edge, d.referenceEdges)
		}
		seen[other] = true
	}
}

func assertV1SameReferenceBatch(t *testing.T, cell v1SameCell, body []byte) {
	t.Helper()
	d := cell.subject.dependency
	answer, ok := v1SameDecodeRead[struct {
		Items []struct {
			Read   string          `json:"read"`
			Status int             `json:"status"`
			Body   json.RawMessage `json:"body"`
		} `json:"items"`
		Total int `json:"total"`
	}](t, cell, body)
	if !ok {
		return
	}
	if answer.Total != 2 || len(answer.Items) != 2 {
		t.Errorf("%s: batch has %d of %d members, want the since-reference and routed ask", cell.describe(""), len(answer.Items), answer.Total)
		return
	}
	for n, target := range []string{d.referenceRead, "/api/v1/asks/" + d.ask} {
		member := answer.Items[n]
		if member.Read != target || member.Status != http.StatusOK {
			t.Errorf("%s: batch member %d reads %q with status %d, want %q with 200", cell.describe(""), n, member.Read, member.Status, target)
			continue
		}
		if n == 0 {
			assertV1SameReferences(t, cell, member.Body)
		} else {
			assertV1SameAsk(t, cell, member.Body)
		}
	}
}

type v1SameReach struct {
	Route *string `json:"route"`
	model.IssueRouteReach
}

func assertV1SameReach(t *testing.T, cell v1SameCell, reach v1SameReach) {
	t.Helper()
	d := cell.subject.dependency
	if reach.Route == nil || *reach.Route != d.route {
		t.Errorf("%s: route=%v, want %s", cell.describe(""), reach.Route, d.route)
	}
	if cell.atCut {
		return
	}
	holder := ""
	if reach.RouteHolder != nil {
		holder = *reach.RouteHolder
	}
	if reach.RouteStatus == nil || *reach.RouteStatus != d.routeStatus || holder != d.routeHolder || reach.RouteStatusReason != nil {
		t.Errorf("%s: route reach=%+v, want status=%s holder=%q and no unknown reason", cell.describe(""), reach, d.routeStatus, d.routeHolder)
	}
}

type v1SameIssueRead struct {
	Key           string                    `json:"key"`
	Claim         *model.IssueClaim         `json:"claim"`
	ClaimLiveness *model.IssueClaimLiveness `json:"claim_liveness"`
	model.IssueClaimLiveness
	v1SameReach
}

func assertV1SameIssueFields(t *testing.T, cell v1SameCell, issue v1SameIssueRead, listing bool) {
	t.Helper()
	d := cell.subject.dependency
	if issue.Key != d.key || issue.Claim == nil || issue.Claim.Actor.Kind != "session" || issue.Claim.Actor.ID != d.session {
		t.Errorf("%s: issue %s claim=%+v, want %s claimed by %s", cell.describe(""), issue.Key, issue.Claim, d.key, d.session)
	}
	assertV1SameReach(t, cell, issue.v1SameReach)
	if cell.atCut {
		return
	}
	live := &issue.IssueClaimLiveness
	if listing {
		live = issue.ClaimLiveness
	}
	if live == nil || live.HolderState == nil || *live.HolderState != d.claimState || live.LastSeen == nil {
		t.Errorf("%s: claim liveness=%+v, want %s with a dated stored holder", cell.describe(""), live, d.claimState)
	} else if d.claimState == "unresponsive" && live.TakeableAt == nil {
		t.Errorf("%s: unresponsive claim has no takeable_at", cell.describe(""))
	}
}

func assertV1SameIssueList(t *testing.T, cell v1SameCell, body []byte) {
	t.Helper()
	answer, ok := v1SameDecodeRead[[]v1SameIssueRead](t, cell, body)
	if !ok {
		return
	}
	for _, issue := range answer {
		if issue.Key == cell.subject.key {
			assertV1SameIssueFields(t, cell, issue, true)
			return
		}
	}
	t.Errorf("%s: issue set of %d rows omits routed/session-claimed issue %s", cell.describe(""), len(answer), cell.subject.key)
}

func assertV1SameIssue(t *testing.T, cell v1SameCell, body []byte) {
	t.Helper()
	answer, ok := v1SameDecodeRead[v1SameIssueRead](t, cell, body)
	if !ok {
		return
	}
	assertV1SameIssueFields(t, cell, answer, false)
}

type v1SameAskThread struct {
	Replies []model.Comment `json:"replies"`
	v1SameReach
}

func assertV1SameAskThread(t *testing.T, cell v1SameCell, thread v1SameAskThread) {
	t.Helper()
	assertV1SameReach(t, cell, thread.v1SameReach)
	if !slices.ContainsFunc(thread.Replies, func(reply model.Comment) bool {
		return reply.ID == cell.subject.dependency.reply && reply.AskID != nil && *reply.AskID == cell.subject.dependency.ask && reply.Body != ""
	}) {
		t.Errorf("%s: the actual ask thread omits reply %s", cell.describe(""), cell.subject.dependency.reply)
	}
	if cell.atCut && len(thread.Replies) != 1 {
		t.Errorf("%s: the cut ask thread holds %d replies, want only the known API reply", cell.describe(""), len(thread.Replies))
	}
	if !cell.atCut && cell.subject.key == listseed.BigIssue && len(thread.Replies) < 200 {
		t.Errorf("%s: the largest ask thread holds only %d replies", cell.describe(""), len(thread.Replies))
	}
}

func assertV1SameInbox(t *testing.T, cell v1SameCell, body []byte) {
	t.Helper()
	answer, ok := v1SameDecodeRead[[]struct {
		ID     string          `json:"id"`
		State  string          `json:"state"`
		Thread v1SameAskThread `json:"thread"`
	}](t, cell, body)
	if !ok {
		return
	}
	for _, ask := range answer {
		if ask.ID == cell.subject.dependency.ask {
			if ask.State != "open" {
				t.Errorf("%s: routed inbox ask %s has state %s, want open", cell.describe(""), ask.ID, ask.State)
			}
			assertV1SameAskThread(t, cell, ask.Thread)
			return
		}
	}
	t.Errorf("%s: inbox omits the recipient's open routed ask %s", cell.describe(""), cell.subject.dependency.ask)
}

func assertV1SameAsk(t *testing.T, cell v1SameCell, body []byte) {
	t.Helper()
	answer, ok := v1SameDecodeRead[struct {
		Ask model.Ask `json:"ask"`
		v1SameAskThread
	}](t, cell, body)
	if !ok {
		return
	}
	if answer.Ask.ID != cell.subject.dependency.ask || answer.Ask.IssueKey == nil || *answer.Ask.IssueKey != cell.subject.key {
		t.Errorf("%s: routed ask identity=%+v", cell.describe(""), answer.Ask)
	}
	assertV1SameAskThread(t, cell, answer.v1SameAskThread)
}

func assertV1SameAskThreads(t *testing.T, cell v1SameCell, body []byte) {
	t.Helper()
	answer, ok := v1SameDecodeRead[[]struct {
		ID     string           `json:"id"`
		Thread *v1SameAskThread `json:"thread"`
	}](t, cell, body)
	if !ok {
		return
	}
	for _, ask := range answer {
		if ask.ID == cell.subject.dependency.ask {
			if ask.Thread == nil {
				t.Errorf("%s: thread=1 omitted the ask's thread", cell.describe(""))
				return
			}
			assertV1SameAskThread(t, cell, *ask.Thread)
			return
		}
	}
	t.Errorf("%s: threaded asks omit routed ask %s", cell.describe(""), cell.subject.dependency.ask)
}
