//go:build twobuild

// The previous binary must make these deletes itself: SQL on a connection without the marker
// setting does not prove that binary's pool settings.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The sessions of this file's test: the one whose Agent thread alice dismisses, and the one whose
// reply she reads by its id. Two sessions, so the dismissal's own marks of its thread touch no
// reply read of the other.
const (
	marksDismissedSession = "ses-twobuild-marks-dismissed"
	marksReadSession      = "ses-twobuild-marks-read"
)

type deletedMark struct {
	kind, toKind, toID, table, column string
}

// Stopping this build during the older update and delete keeps its tick from marking the
// updated row again before the test observes the cleared marker.
// Removing only the capture triggers must strand the older writer's three marks and make the
// census refuse. In the same-build lane the earlier binary instead states its own retractions;
// its update must prove it wrote a new marked tuple rather than retaining a stale marker.
func TestThePreviousBuildsDeletesOfMarksAreRetractedByTheTick(t *testing.T) {
	t.Run("captured", func(t *testing.T) {
		runReadStateDeleteTransition(t, true)
	})
	t.Run("without capture triggers", func(t *testing.T) {
		runReadStateDeleteTransition(t, false)
	})
}

func runReadStateDeleteTransition(t *testing.T, capture bool) {
	t.Helper()
	ctx := context.Background()
	builds := newTwoBuilds(t)
	env := map[string]string{"ENVOY_URL": marksListener(t).URL}
	current := builds.startCurrent(t, env)
	logOutputIfFailed(t, builds.currentName()+" before the previous build", current)

	project := uniqueProjectKey(t, "MARK")
	current.createProject(t, project, "The marks the previous build deletes")
	issue, _ := current.createIssueIn(t, project, "An ask to snooze", "The spec.\n")
	ask, dismissedRoot, dismissedReply, readReply := seedTheMarkedItems(t, current, issue)
	// CatchUpOwedRows reads nothing until a backfill of this build's marking rule records its horizon.
	runCurrentCommand(t, builds, []int{0}, "backfill-graph-store")

	marks := []deletedMark{
		{graphstore.TupleSnoozed, graphstore.KindAsk, ask, "user_ask_snooze", "ask_id"},
		{graphstore.TupleDismissed, graphstore.KindMessage, dismissedRoot, "user_agent_thread_dismissed", "message_id"},
		{graphstore.TupleReplyRead, graphstore.KindMessage, readReply, "user_agent_reply_read", "reply_id"},
	}
	until := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	current.call(t, http.MethodPut, "/api/v1/me/asks/"+ask+"/snooze",
		jsonBody(t, map[string]any{"snoozed_until": until.Format(time.RFC3339)}), http.StatusOK)
	dismissed := current.call(t, http.MethodPost, "/api/v1/me/inbox/dismiss", jsonBody(t, map[string]any{
		"threads": []string{"agent:" + dismissedRoot},
		"seen_replies": map[string]any{"agent:" + dismissedRoot: map[string]any{
			"newest_reply": dismissedReply, "unread_replies": []string{dismissedReply},
		}},
	}), http.StatusOK)
	requireChangedOne(t, "this build's dismissal of the Agent thread", dismissed)
	current.call(t, http.MethodPut, "/api/v1/me/agents/"+marksReadSession+"/state",
		jsonBody(t, map[string]any{"read_replies": []string{readReply}}), http.StatusOK)
	for _, mark := range marks {
		requireMarked(t, builds, mark)
	}
	requireTheOneRead(t, current, marks, dismissedRoot, true, true, "after this build wrote the marks")

	previous := builds.startPrevious(t, nil)
	logOutputIfFailed(t, builds.previousName(), previous)
	t.Logf("the %s (commit %s) serves beside the %s", builds.previousName(), builds.build.commit, builds.currentName())
	stop(t, current)
	if !capture {
		for _, mark := range marks {
			if _, err := builds.database.Pool.Exec(ctx, `drop trigger `+mark.table+`_deletes_owed on `+mark.table); err != nil {
				t.Fatalf("drop %s's capture trigger: %v", mark.table, err)
			}
		}
	}
	previous.call(t, http.MethodPut, "/api/v1/me/asks/"+ask+"/snooze",
		jsonBody(t, map[string]any{"snoozed_until": until.Add(time.Hour).Format(time.RFC3339)}), http.StatusOK)
	var marker *time.Time
	if err := builds.database.Pool.QueryRow(ctx, `
		select tuples_stored_at from user_ask_snooze where login = $1 and ask_id = $2::uuid
	`, dispatchTestLogin, ask).Scan(&marker); err != nil {
		t.Fatalf("read alice's snooze after the %s snoozed the ask again: %v", builds.previousName(), err)
	}
	modernWriter := marker != nil
	if modernWriter {
		var stated time.Time
		if err := builds.database.Pool.QueryRow(ctx, `
			select at from graph_tuples
			where from_kind = 'person' and from_id = $1 and kind = 'snoozed'
			  and to_kind = 'ask' and to_id = $2
			order by seq desc limit 1
		`, dispatchTestLogin, ask).Scan(&stated); err != nil {
			t.Fatalf("read the previous binary's updated snooze tuple: %v", err)
		}
		asserted, event := newestMark(t, builds, marks[0])
		updatedUntil := until.Add(time.Hour)
		if !marker.Equal(updatedUntil) || !stated.Equal(updatedUntil) || !asserted || event == graphstore.NoEvent {
			t.Fatalf("the previous binary kept marker %v but did not state its updated snooze at %v (tuple at %v, asserted %t, event %d)",
				marker, updatedUntil, stated, asserted, event)
		}
	}
	t.Logf("the previous binary's snooze update cleared the marker: %t", !modernWriter)
	previous.call(t, http.MethodDelete, "/api/v1/me/asks/"+ask+"/snooze", "", http.StatusNoContent)
	restored := previous.call(t, http.MethodPost, "/api/v1/me/inbox/dismiss", jsonBody(t, map[string]any{
		"threads": []string{"agent:" + dismissedRoot}, "restore": true,
	}), http.StatusOK)
	requireChangedOne(t, "the previous build's restore of the Agent thread", restored)
	var now time.Time
	if err := builds.database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's moment: %v", err)
	}
	previous.call(t, http.MethodPut, "/api/v1/me/agents/"+marksReadSession+"/state",
		jsonBody(t, map[string]any{"read_through": now.UTC().Format(time.RFC3339Nano)}), http.StatusOK)
	for _, mark := range marks {
		var rows int
		if err := builds.database.Pool.QueryRow(ctx, `
			select count(*) from `+mark.table+` where login = $1 and `+mark.column+` = $2::uuid
		`, dispatchTestLogin, mark.toID).Scan(&rows); err != nil {
			t.Fatalf("count the rows of %s: %v", mark.table, err)
		}
		if rows != 0 {
			t.Fatalf("%s holds %d row(s) after the %s removed alice's %s, want none", mark.table, rows, builds.previousName(), mark.kind)
		}
		var queued bool
		if err := builds.database.Pool.QueryRow(ctx, `
			select exists (
				select 1 from read_state_deletes_owed q
				where q.mark_table = $1 and q.person_id = $2 and q.relation = $3
				  and q.target_kind = $4 and q.target_id = $5
				  and q.mark_seq = (
					select t.seq from graph_tuples t
					where t.from_kind = 'person' and t.from_id = $2 and t.kind = $3
					  and t.to_kind = $4 and t.to_id = $5
					order by t.seq desc limit 1
				  )
			)
		`, mark.table, dispatchTestLogin, mark.kind, mark.toKind, mark.toID).Scan(&queued); err != nil {
			t.Fatalf("read the captured generation of %s: %v", mark.kind, err)
		}
		wantQueued := capture && !modernWriter
		if queued != wantQueued {
			t.Fatalf("%s's newest generation queued = %t, want %t", mark.kind, queued, wantQueued)
		}
	}
	stop(t, previous)

	current = builds.startCurrent(t, env)
	logOutputIfFailed(t, builds.currentName()+" after the previous build", current)
	testwait.Until(t, "the tick to empty read_state_deletes_owed", func() (int, bool) {
		var queued int
		if err := builds.database.Pool.QueryRow(ctx, `select count(*) from read_state_deletes_owed`).Scan(&queued); err != nil {
			t.Fatalf("count the queued deletes: %v", err)
		}
		return queued, queued == 0
	})
	for _, mark := range marks {
		asserted, event := newestMark(t, builds, mark)
		switch {
		case modernWriter:
			if asserted || event == graphstore.NoEvent {
				t.Errorf("%s's newest tuple asserts %t under event %d, want the same-build writer's own retraction", mark.kind, asserted, event)
			}
		case capture:
			if asserted || event != graphstore.NoEvent {
				t.Errorf("%s's newest tuple asserts %t under event %d, want the catch-up's retraction at NoEvent", mark.kind, asserted, event)
			}
		case !asserted:
			t.Errorf("%s ended without a capture trigger, want it to remain an unexplained mark", mark.kind)
		}
	}
	stranded := !capture && !modernWriter
	requireTheOneRead(t, current, marks, dismissedRoot, stranded, false, "after the previous build's deletes and this build's tick")
	wantDifferences := 0
	if stranded {
		wantDifferences = 1
	}
	requireTheDeletesCensusLines(t, builds, marks, wantDifferences)
}

// Separate sessions keep dismissal's read marks out of the reply-read case.
func seedTheMarkedItems(t *testing.T, current *dispatchProcess, issue string) (ask, dismissedRoot, dismissedReply, readReply string) {
	t.Helper()
	ask = createdID(t, "the ask", current.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", jsonBody(t, map[string]any{
		"question": "Ready to ship?",
		"options":  []map[string]string{{"label": "Ship"}, {"label": "Hold"}},
		"asked_of": dispatchTestLogin,
	}), http.StatusCreated))
	thread := func(session string) (string, string) {
		root := createdID(t, "alice's message to "+session, current.call(t, http.MethodPost, "/api/v1/agents/"+session+"/messages",
			jsonBody(t, map[string]any{"body": "Can you look at the deploy?", "delivery": "btw"}), http.StatusCreated))
		answer := current.send(t, http.MethodPost, "/api/v1/messages/"+root+"/reply", jsonBody(t, map[string]any{
			"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, "body": "Looking.",
		}), agentBearer())
		if answer.status != http.StatusCreated {
			t.Fatalf("%s's reply to alice's message: %s", session, answer)
		}
		return root, createdID(t, session+"'s reply", answer.body)
	}
	dismissedRoot, dismissedReply = thread(marksDismissedSession)
	_, readReply = thread(marksReadSession)
	return ask, dismissedRoot, dismissedReply, readReply
}

func createdID(t *testing.T, what string, answer []byte) string {
	t.Helper()
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer, &created); err != nil || created.ID == "" {
		t.Fatalf("read the id of %s: %v: %s", what, err, answer)
	}
	return created.ID
}

// marksListener stands in for the Envoy listener that a direct message and its session's reply
// need: the two sessions' registry rows and their sends.
func marksListener(t *testing.T) *httptest.Server {
	t.Helper()
	sessions := map[string]string{}
	for _, session := range []string{marksDismissedSession, marksReadSession} {
		sessions[session] = `{"session_id":"` + session + `","title":"Marks","capabilities":["aside","btw","steer"],"last_seen":200}`
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch session, registry := strings.CutPrefix(r.URL.Path, "/v1/registry/"); {
		case r.Method == http.MethodGet && registry:
			if row, ok := sessions[session]; ok {
				_, _ = w.Write([]byte(row))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = fmt.Fprintf(w, "[%s,%s]", sessions[marksDismissedSession], sessions[marksReadSession])
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var sent struct {
				TargetSession string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if _, ok := sessions[sent.TargetSession]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = fmt.Fprintf(w, `{"event_id":%q,"recipient":%q}`, "envelope-"+sent.TargetSession, sent.TargetSession)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(listener.Close)
	return listener
}

// A 500 otherwise names only its handler site; the process output carries the cause.
func logOutputIfFailed(t *testing.T, name string, process *dispatchProcess) {
	t.Helper()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s's output:\n%s", name, process.Output.String())
		}
	})
}

func requireChangedOne(t *testing.T, what string, answer []byte) {
	t.Helper()
	var changed struct {
		Dismissed int `json:"dismissed"`
	}
	if err := json.Unmarshal(answer, &changed); err != nil || changed.Dismissed != 1 {
		t.Fatalf("%s answered %s (%v), want one thread changed", what, answer, err)
	}
}

func requireMarked(t *testing.T, builds *twoBuilds, mark deletedMark) {
	t.Helper()
	var marked bool
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select exists (
			select 1 from `+mark.table+`
			where login = $1 and `+mark.column+` = $2::uuid and tuples_stored_at is not null
		)
	`, dispatchTestLogin, mark.toID).Scan(&marked); err != nil {
		t.Fatalf("read alice's %s row: %v", mark.kind, err)
	}
	asserted, event := newestMark(t, builds, mark)
	if !marked || !asserted || event == graphstore.NoEvent {
		t.Fatalf("after this build wrote alice's %s, its row is marked %t and its newest tuple asserts %t under event %d, want a marked row and the tuple its route stated",
			mark.kind, marked, asserted, event)
	}
}

// newestMark is whether the newest tuple of alice's mark asserts it, and its event.
func newestMark(t *testing.T, builds *twoBuilds, mark deletedMark) (bool, int64) {
	t.Helper()
	var asserted bool
	var event int64
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select asserted, source_event from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $5
		order by seq desc limit 1
	`, graphstore.KindPerson, dispatchTestLogin, mark.kind, mark.toKind, mark.toID).Scan(&asserted, &event); err != nil {
		t.Fatalf("read the newest tuple of alice's %s: %v", mark.kind, err)
	}
	return asserted, event
}

func requireTheOneRead(t *testing.T, current *dispatchProcess, marks []deletedMark, dismissedRoot string, shown, dismissedShown bool, when string) {
	t.Helper()
	type read struct {
		Entries []struct {
			Node struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"node"`
			Relations []struct {
				Kind      string `json:"kind"`
				Direction string `json:"direction"`
			} `json:"relations"`
		} `json:"entries"`
	}
	kinds := make([]string, len(marks))
	for index, mark := range marks {
		kinds[index] = mark.kind
	}
	var all read
	getJSON(t, current, "/api/v1/me/inbox?kind="+strings.Join(kinds, ","), &all)
	for _, mark := range marks {
		found := false
		for _, entry := range all.Entries {
			if entry.Node.Kind != mark.toKind || entry.Node.ID != mark.toID {
				continue
			}
			for _, relation := range entry.Relations {
				found = found || relation.Kind == mark.kind && relation.Direction == "outbound"
			}
		}
		if found != shown {
			t.Errorf("%s this build's one read shows alice's %s of %s/%s: %t, want %t", when, mark.kind, mark.toKind, mark.toID, found, shown)
		}
	}
	var dismissed read
	getJSON(t, current, "/api/v1/me/inbox?state=dismissed", &dismissed)
	listed := false
	for _, entry := range dismissed.Entries {
		listed = listed || entry.Node.ID == dismissedRoot
	}
	if listed != dismissedShown {
		t.Errorf("%s this build's Dismissed state lists the Agent thread %s: %t, want %t", when, dismissedRoot, listed, dismissedShown)
	}
}

func requireTheDeletesCensusLines(t *testing.T, builds *twoBuilds, marks []deletedMark, wantDifferences int) {
	t.Helper()
	census := runCurrentCommand(t, builds, []int{0, 1}, "census", "--store")
	for _, mark := range marks {
		var kind, narrowing string
		for line := range strings.Lines(census) {
			line = strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(line, fmt.Sprintf("census: store kind=%s tuples=", mark.table)):
				kind = line
			case strings.HasPrefix(line, fmt.Sprintf("census: store kind=%s narrowing=delete_owed ", mark.table)):
				narrowing = line
			}
		}
		t.Logf("the census reads %q and %q", kind, narrowing)
		fields := strings.Fields(kind)
		for _, want := range []string{"rows_without_a_tuple=0", fmt.Sprintf("tuples_without_a_row=%d", wantDifferences)} {
			if !slices.Contains(fields, want) {
				t.Errorf("the census's %s line reads %q, want %s:\n%s", mark.table, kind, want, census)
			}
		}
		if !strings.HasPrefix(narrowing, fmt.Sprintf("census: store kind=%s narrowing=delete_owed count=0 ", mark.table)) {
			t.Errorf("the census's %s delete_owed line reads %q, want count=0:\n%s", mark.table, narrowing, census)
		}
	}
	if wantDifferences > 0 && !strings.Contains(census, "census: store REFUSED") {
		t.Errorf("the census did not refuse marks left behind without capture triggers:\n%s", census)
	}
}
