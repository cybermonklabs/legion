package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/auth"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/identity"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store/peoplestore"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/text"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution/roleresolutiontest"
)

// writesRoute is Dispatch's API on the rig's database and broker, so a test writes issues as a
// person does and the events they commit are the ones the outbox reads.
func (r *roleRig) writesRoute(t *testing.T) http.Handler {
	t.Helper()
	documents := docs.New(docs.Deps{Store: r.database, Events: r.broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		t.Fatalf("parse agent token: %v", err)
	}
	people := peoplestore.NewPgPeopleStore(r.database.Pool, auth.SingleSigningKey("signing-key"), nil)
	apiDeps, err := api.NewDeps(api.DepsInput{
		Store: r.database, Identity: identity.HeaderIdentity{People: people},
		AgentTokens: tokens, ServerURL: "https://dispatch.example", Docs: documents, Events: r.broker,
	})
	if err != nil {
		t.Fatalf("API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	background := api.Register(mux, t.Context(), apiDeps)
	t.Cleanup(background.Wait)
	return mux
}

func writeAs(t *testing.T, handler http.Handler, login, method, target string, body any, want int) []byte {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode %s %s: %v", method, target, err)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != want {
		t.Fatalf("%s %s: status %d, want %d: %s", method, target, response.Code, want, response.Body.String())
	}
	return response.Body.Bytes()
}

// writtenFeeds are the controller.feed events of project written after the event id since, oldest
// first.
func writtenFeeds(t *testing.T, rig *roleRig, project string, since int64) []int64 {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(),
		`select id from events where type = 'controller.feed' and project_key = $1 and id > $2 order by id`, project, since)
	if err != nil {
		t.Fatalf("read %s's controller feeds: %v", project, err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("read %s's controller feeds: %v", project, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s's controller feeds: %v", project, err)
	}
	return ids
}

// TestTheFeedsOfAPersonsWritesReachTheNextControllerOnceEachWhateverItMayRead: a person creates an
// issue in a private project, edits its title, changes its priority and closes it while no session
// holds the project's controller role. Dispatch's own trigger writes one feed for the creation, one
// for the priority change and one for the close, and none for the title edit, and each waits in
// Dispatch. A session that cannot read the project, since it is private and lists no one but its
// owner, then claims the role, and receives exactly those three feeds, once each, in the order of the
// writes, each naming its write. The live controller of another project, whose controller record a
// daemon published too, receives none. So it is whether the writes record their recipients, and
// each feed with them, or leave both to the outbox.
//
// Negative controls: skip a controller feed's route while the role is vacant (eventRoleForward), and
// the first feed is published to no one before the holder claims; take issue.closed out of the WHEN
// of events_controller_feed, and the writes leave two feeds, not three.
func TestTheFeedsOfAPersonsWritesReachTheNextControllerOnceEachWhateverItMayRead(t *testing.T) {
	t.Parallel()
	for _, recording := range []bool{true, false} {
		t.Run(fmt.Sprintf("the writes record recipients: %t", recording), func(t *testing.T) {
			t.Parallel()
			requirePersonsFeedsReachTheNextController(t, recording)
		})
	}
}

func requirePersonsFeedsReachTheNextController(t *testing.T, recording bool) {
	t.Helper()
	ctx := t.Context()
	rig := newRoleRig(t)
	if !recording {
		rig.broker.LeaveRecipients()
	}
	const (
		owner       = "alice"
		nextHolder  = "ses_feed_next_holder"
		otherRole   = "legion-other-controller"
		otherHolder = "ses_feed_other_controller"
	)
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, owner, visibility)
		values ('TT', 'Test', $1, $1, 'private'), ('OTHER', 'Other', $1, $1, 'public')`, owner); err != nil {
		t.Fatalf("create the projects: %v", err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
		values ('TT', null, now(), 1, null), ('OTHER', null, now(), 2, null)`); err != nil {
		t.Fatalf("publish the controller records: %v", err)
	}
	var readers int
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from project_access where project_key = 'TT'`).Scan(&readers); err != nil || readers != 0 {
		t.Fatalf("TT lists %d readers (error %v), want none: only its owner may read it", readers, err)
	}
	rig.claim(t, otherRole, otherHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	other := rig.receiver(t, otherHolder)
	rig.silent(t, feedTopic)
	recv := rig.receiver(t, nextHolder)
	handler := rig.writesRoute(t)

	var since int64
	if err := rig.database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&since); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	var created model.Issue
	if err := json.Unmarshal(writeAs(t, handler, owner, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "TT", "title": "A board item", "priority": 2}, http.StatusCreated), &created); err != nil {
		t.Fatalf("decode the created issue: %v", err)
	}
	afterCreate := writtenFeeds(t, rig, "TT", since)
	if len(afterCreate) != 1 {
		t.Fatalf("the create wrote TT feeds %v, want one", afterCreate)
	}
	writeAs(t, handler, owner, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"title": "The board item"}, http.StatusOK)
	if feeds := writtenFeeds(t, rig, "TT", afterCreate[0]); len(feeds) != 0 {
		t.Fatalf("a title edit wrote TT feeds %v, want none", feeds)
	}
	writeAs(t, handler, owner, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"priority": 1}, http.StatusOK)
	writeAs(t, handler, owner, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "done"}, http.StatusOK)
	feeds := writtenFeeds(t, rig, "TT", since)
	if len(feeds) != 3 {
		t.Fatalf("the create, title edit, priority change and close wrote TT feeds %v, want three", feeds)
	}
	if others := writtenFeeds(t, rig, "OTHER", since); len(others) != 0 {
		t.Fatalf("writes of TT's issue wrote OTHER feeds %v, want none", others)
	}

	recorded := storetest.ReadRecipientRows(t, rig.database, feeds)
	for _, id := range feeds {
		var want []storetest.RecipientRow
		if recording {
			want = []storetest.RecipientRow{{Kind: model.RecipientKindRole, Addressee: feedRole, Reason: model.RecipientReasonController, Place: 1, AtCommit: true}}
		}
		if !slices.Equal(recorded[id], want) {
			t.Fatalf("the write of feed %d recorded the rows %+v, want %+v", id, recorded[id], want)
		}
	}

	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})
	for _, id := range feeds {
		if publishedAt(t, rig.database, id) != nil {
			t.Fatalf("feed %d was published while no session held TT's controller role", id)
		}
	}
	if kept := keptCopies(t, rig.client, feedRole); len(kept) != 0 {
		t.Fatalf("the vacant role's feeds took the kept lane: %d copies, want them waiting in Dispatch", len(kept))
	}

	rig.claim(t, feedRole, nextHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	for _, id := range feeds {
		dueNow(t, rig.database, id)
	}
	outbox.scan(ctx, unfenced{})
	outbox.scan(ctx, unfenced{})

	forwards := recv.receivedNow(t, rig.client)
	if copies := storedCopies(t, rig.client, recv.subject); len(forwards) != len(feeds) || copies != uint64(len(feeds)) {
		t.Fatalf("the next holder received %d forwards (%d stored), want one for each of the %d feeds", len(forwards), copies, len(feeds))
	}
	wantWrites := []string{"issue.created", "issue.updated", "issue.closed"}
	var gotWrites []string
	for i, item := range forwards {
		if item.SourceEventID != fmt.Sprint(feeds[i]) || item.Topic != feedTopic || item.KeptAt != nil {
			t.Errorf("forward %d is %+v, want feed %d on %s, not a kept copy", i, item, feeds[i], feedTopic)
		}
		var frame struct {
			Type    string                           `json:"type"`
			Payload model.ControllerFeedEventPayload `json:"payload"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &frame); err != nil {
			t.Fatalf("decode forward %d: %v", i, err)
		}
		if frame.Type != model.ControllerFeedEventType || frame.Payload.Project != "TT" ||
			!slices.ContainsFunc(frame.Payload.Changes, func(change model.ControllerFeedChange) bool { return change.Issue == created.Key }) {
			t.Errorf("forward %d carries %+v, want a TT feed naming %s", i, frame, created.Key)
		}
		gotWrites = append(gotWrites, frame.Payload.Write.EventType)
	}
	if !slices.Equal(gotWrites, wantWrites) {
		t.Errorf("the next holder's feeds name the writes %v, want %v: one per feed event, in order", gotWrites, wantWrites)
	}
	if got := other.receivedNow(t, rig.client); len(got) != 0 {
		t.Errorf("OTHER's controller received %d copies of TT's writes, want none: %+v", len(got), got)
	}
	if copies := storedCopies(t, rig.client, contracts.LegacyAgentSubject(otherHolder)); copies != 0 {
		t.Errorf("OTHER's controller's subject stores %d copies, want none", copies)
	}
}
