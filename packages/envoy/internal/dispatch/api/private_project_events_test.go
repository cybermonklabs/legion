// private_project_events_test.go holds the event reads whose path names no owner to the one rule
// of who reads a project (access.Resolve): the global event log at either version, the batch of
// issue event pages and the live socket's events view hold an event of a project only for a caller
// who reads that project now. The private project's owner and a person its access list names read
// its events; the unlisted person and a personal token, which lists no project, read none of them,
// and every one of them reads the public project's. A live feed reads its caller's access again at
// each event that changes access and once a heartbeat has passed.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// privateEventSecret is text only the private project's document holds: the version
// writePrivateVersion writes adds it, so that version's artifact.version event carries it.
const privateEventSecret = "The vault under the private project opens at dusk."

// writePrivateVersion writes a version of the private project's document, as its owner, that adds
// privateEventSecret.
func writePrivateVersion(t *testing.T, rig *privateDocumentRig) {
	t.Helper()
	requireTaken(t, "write a version of the private project's document", dispatchRequest(t, rig.handler, http.MethodPost,
		"/api/v1/artifacts/"+rig.private.document+"/edits", map[string]any{
			"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": privateEventSecret + "\n"}},
			"summary": "Where the vault is",
		}, brokerTestPerson), http.StatusOK)
}

// sentEvent is what these tests read of one event as a read sent it: its owner's fields, its type
// and the whole event.
type sentEvent struct {
	ID         int64   `json:"id"`
	IssueKey   *string `json:"issue_key"`
	ArtifactID *string `json:"artifact_id"`
	Project    string  `json:"project"`
	Type       string  `json:"type"`
	raw        []byte
}

func decodeSentEvent(t *testing.T, raw []byte) sentEvent {
	t.Helper()
	var event sentEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decode the event %s: %v", raw, err)
	}
	event.raw = raw
	return event
}

func decodeSentEvents(t *testing.T, what string, response *httptest.ResponseRecorder) []sentEvent {
	t.Helper()
	requireTaken(t, what, response, http.StatusOK)
	raws := decodeBody[[]json.RawMessage](t, response)
	events := make([]sentEvent, len(raws))
	for index, raw := range raws {
		events[index] = decodeSentEvent(t, raw)
	}
	return events
}

func decodeSentPage(t *testing.T, what string, response *httptest.ResponseRecorder) []sentEvent {
	t.Helper()
	requireTaken(t, what, response, http.StatusOK)
	page := decodeBody[struct {
		Items []json.RawMessage `json:"items"`
	}](t, response)
	events := make([]sentEvent, len(page.Items))
	for index, raw := range page.Items {
		events[index] = decodeSentEvent(t, raw)
	}
	return events
}

// privateTrace names what of the private project event holds - its project, its issue, its
// document, its ask, comment or message, or the document's text - and is "" for an event that
// holds none of them.
func privateTrace(private itemPlace, event sentEvent) string {
	switch {
	case event.Project == private.project:
		return "project"
	case event.IssueKey != nil && strings.HasPrefix(*event.IssueKey, private.project+"-"):
		return "issue " + *event.IssueKey
	case event.ArtifactID != nil && *event.ArtifactID == private.document:
		return "document"
	}
	for _, mark := range []struct{ what, text string }{
		{"issue key", private.issue}, {"document id", private.document}, {"ask", private.ask},
		{"comment", private.comment}, {"message", private.message}, {"document text", privateEventSecret},
	} {
		if mark.text != "" && bytes.Contains(event.raw, []byte(mark.text)) {
			return mark.what
		}
	}
	return ""
}

// eventFaults is what is wrong with events as one reader was sent them: a reader of the private
// project (reads) must hold an event of its project, of its issue and of its document, and the
// version that carries privateEventSecret; any other reader must hold no event with a trace of it
// (privateTrace). Every reader must hold an event of the public project's issue and of its
// document.
func eventFaults(private itemPlace, public documentPlace, reads bool, events []sentEvent) []string {
	var faults []string
	var ofProject, ofIssue, ofDocument, secret, ofPublicIssue, ofPublicDocument bool
	for _, event := range events {
		if trace := privateTrace(private, event); trace != "" && !reads {
			faults = append(faults, "event "+strconv.FormatInt(event.ID, 10)+" ("+event.Type+") holds the private project's "+trace)
		}
		ofProject = ofProject || event.Project == private.project
		ofIssue = ofIssue || event.IssueKey != nil && *event.IssueKey == private.issue
		ofDocument = ofDocument || event.ArtifactID != nil && *event.ArtifactID == private.document
		secret = secret || event.Type == "artifact.version" && bytes.Contains(event.raw, []byte(privateEventSecret))
		ofPublicIssue = ofPublicIssue || event.IssueKey != nil && *event.IssueKey == public.issue
		ofPublicDocument = ofPublicDocument || event.ArtifactID != nil && *event.ArtifactID == public.document
	}
	if reads {
		for _, held := range []struct {
			what string
			held bool
		}{
			{"an event of the private project", ofProject}, {"an event of " + private.issue, ofIssue},
			{"an event of the private project's document", ofDocument},
			{"the version of the private project's document whose text it adds", secret},
		} {
			if !held.held {
				faults = append(faults, "holds no "+held.what)
			}
		}
	}
	if !ofPublicIssue {
		faults = append(faults, "holds no event of "+public.issue)
	}
	if !ofPublicDocument {
		faults = append(faults, "holds no event of the public project's document")
	}
	return faults
}

// eventReader is one caller of the event reads: who it is, whether it reads the private project,
// and its GET of a path.
type eventReader struct {
	who   string
	reads bool
	get   func(path string) *httptest.ResponseRecorder
}

// TestTheEventLogsHoldNoEventOfAProjectTheirCallerDoesNotRead: GET /api/v1/events/log, GET
// /api/v2/events and GET /api/v2/events/pages hold the private project's events for its owner and
// the person its access list names, and none of them for the unlisted person or the owner's
// personal token: no event of the project, its issue, its document, its ask, comment or message,
// and not the version whose diff carries the document's text. Each page is filled from the events
// its caller reads, so a page by after and an offset count none of the others, and the pages
// batch answers the private project's issue as it answers an issue that does not exist.
func TestTheEventLogsHoldNoEventOfAProjectTheirCallerDoesNotRead(t *testing.T) {
	t.Parallel()
	rig := newPrivateItemRig(t, testServerOptions{})
	writePrivateVersion(t, rig.privateDocumentRig)
	token := mintPersonalToken(t, rig.handler, brokerTestPerson, "event logs", nil).Token
	browser := func(login string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
		}
	}
	for _, reader := range []eventReader{
		{"the private project's owner", true, browser(brokerTestPerson)},
		{"the person its access list names", true, browser(listedPerson)},
		{"the unlisted person", false, browser(unlistedPerson)},
		{"the owner's personal token, which lists no project", false, func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, token)
		}},
	} {
		logged := decodeSentEvents(t, reader.who+"'s read of the log", reader.get("/api/v1/events/log?after=0&limit=1000"))
		for _, fault := range eventFaults(rig.private, rig.public.documentPlace, reader.reads, logged) {
			t.Errorf("%s's GET /api/v1/events/log %s", reader.who, fault)
		}
		paged := decodeSentPage(t, reader.who+"'s read of /api/v2/events", reader.get("/api/v2/events?limit=1000"))
		for _, fault := range eventFaults(rig.private, rig.public.documentPlace, reader.reads, paged) {
			t.Errorf("%s's GET /api/v2/events %s", reader.who, fault)
		}
		if !reader.reads {
			walkedEventFaults(t, reader, logged)
			if len(paged) > 0 {
				last := decodeSentPage(t, reader.who+"'s last event of /api/v2/events",
					reader.get("/api/v2/events?limit=1&offset="+strconv.Itoa(len(paged)-1)))
				if len(last) != 1 || last[0].ID != paged[len(paged)-1].ID {
					t.Errorf("%s's GET /api/v2/events at offset %d holds %d events, the first %v, want the event %d its whole page ends with",
						reader.who, len(paged)-1, len(last), last, paged[len(paged)-1].ID)
				}
			}
		}
		pagesFaults(t, rig, reader)
	}
}

// walkedEventFaults pages reader's GET /api/v1/events/log by after, two events at a time, until a
// page comes back short, and fails t unless the walk holds every event of whole, its read of the
// log in one page, in its order: a page that counted an event it leaves out would come back short
// before the log's end.
func walkedEventFaults(t *testing.T, reader eventReader, whole []sentEvent) {
	t.Helper()
	var walked []int64
	after := int64(0)
	for range len(whole) + 2 {
		page := decodeSentEvents(t, reader.who+"'s page of the log after "+strconv.FormatInt(after, 10),
			reader.get("/api/v1/events/log?limit=2&after="+strconv.FormatInt(after, 10)))
		for _, event := range page {
			walked = append(walked, event.ID)
		}
		if len(page) < 2 {
			break
		}
		after = page[len(page)-1].ID
	}
	next := 0
	for _, event := range whole {
		for next < len(walked) && walked[next] != event.ID {
			next++
		}
		if next == len(walked) {
			t.Errorf("%s's walk of GET /api/v1/events/log two events a page ends without event %d of its whole page: walked %v", reader.who, event.ID, walked)
			return
		}
	}
}

// pagesFaults fails t unless reader's GET /api/v2/events/pages of the private project's issue,
// the public project's and an issue no row holds answers the private one with its events for a
// reader of the private project, and for any other exactly as the issue no row holds, and the
// public one with its events for every reader.
func pagesFaults(t *testing.T, rig *privateItemRig, reader eventReader) {
	t.Helper()
	private, public := rig.private.issue, rig.public.issue
	answer := reader.get("/api/v2/events/pages?issue=" + url.QueryEscape(private) + "&issue=" + url.QueryEscape(public) + "&issue=" + missingIssue)
	requireTaken(t, reader.who+"'s GET /api/v2/events/pages", answer, http.StatusOK)
	pages := decodeBody[struct {
		Pages []json.RawMessage `json:"pages"`
	}](t, answer).Pages
	if len(pages) != 3 {
		t.Fatalf("%s's GET /api/v2/events/pages answers %d pages, want 3: %s", reader.who, len(pages), answer.Body.String())
	}
	type issuePage struct {
		Events []json.RawMessage `json:"events"`
		Error  *json.RawMessage  `json:"error"`
	}
	read := func(raw json.RawMessage) issuePage {
		var page issuePage
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatalf("decode the page %s: %v", raw, err)
		}
		return page
	}
	if page := read(pages[1]); len(page.Events) == 0 || page.Error != nil {
		t.Errorf("%s's GET /api/v2/events/pages answers %s for %s, want its events", reader.who, pages[1], public)
	}
	if reader.reads {
		if page := read(pages[0]); len(page.Events) == 0 || page.Error != nil {
			t.Errorf("%s's GET /api/v2/events/pages answers %s for %s, want its events", reader.who, pages[0], private)
		}
		return
	}
	if missing := strings.ReplaceAll(string(pages[2]), missingIssue, private); string(pages[0]) != missing {
		t.Errorf("%s's GET /api/v2/events/pages answers %s for %s, want %s, as it answers an issue no row holds", reader.who, pages[0], private, missing)
	}
}

// liveSocketsOn serves handler on a listener of its own and answers a dial of its live socket, as
// a page of build dev under header, read from once open, whose event feed waits on database.
func liveSocketsOn(t *testing.T, handler http.Handler, database *store.Store) func(header http.Header) *socketClient {
	t.Helper()
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	address := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?" + url.Values{contracts.LiveSocketWebBuildParam: {"dev"}}.Encode()
	return func(header http.Header) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, address, header).servedBy(database).read()
	}
}

// feedThrough reads sub's events on client up to and with the first one done names, and answers
// them all.
func feedThrough(t *testing.T, client *socketClient, sub, what string, done func(sentEvent) bool) []sentEvent {
	t.Helper()
	var events []sentEvent
	for range maxLiveReplay {
		event := decodeSentEvent(t, eventFeedEvent(t, client, sub).Event)
		events = append(events, event)
		if done(event) {
			return events
		}
	}
	t.Fatalf("%s did not reach %s within %d events", sub, what, maxLiveReplay)
	return nil
}

// renamedTo is whether event is the issue.updated that retitles key to title.
func renamedTo(key, title string) func(sentEvent) bool {
	return func(event sentEvent) bool {
		return event.Type == "issue.updated" && event.IssueKey != nil && *event.IssueKey == key &&
			bytes.Contains(event.raw, []byte(strconv.Quote(title)))
	}
}

// TestALiveEventFeedSendsAPrivateProjectsEventsOnlyToItsReaders: an events subscription resumed
// from the start of the log is replayed the private project's events, and sent the version its
// owner writes while it is open, only where its socket's caller reads the project: the owner's
// socket is, and the unlisted person's socket and the socket of the owner's personal token, which
// lists no project, are sent none of them, though each is sent the public project's events and the
// rename of its issue that follows the version.
func TestALiveEventFeedSendsAPrivateProjectsEventsOnlyToItsReaders(t *testing.T) {
	t.Parallel()
	rig := newPrivateItemRig(t, testServerOptions{})
	token := mintPersonalToken(t, rig.handler, brokerTestPerson, "live events", nil).Token
	live := liveSocketsOn(t, rig.handler, rig.database)
	feeds := []struct {
		who    string
		reads  bool
		client *socketClient
	}{
		{"the private project's owner", true, live(asUser(brokerTestPerson))},
		{"the unlisted person", false, live(asUser(unlistedPerson))},
		{"the owner's personal token, which lists no project", false, live(withBearer(token))},
	}
	for _, feed := range feeds {
		if start := subscribeEvents(t, feed.client, "events", new(int64(0))); start != 0 {
			t.Fatalf("%s's events_start.since = %d, want the 0 it resumed from", feed.who, start)
		}
	}
	writePrivateVersion(t, rig.privateDocumentRig)
	const title = "Renamed after the private version"
	renameIssue(t, rig.handler, rig.public.issue, title)
	for _, feed := range feeds {
		sent := feedThrough(t, feed.client, "events", "the rename of "+rig.public.issue, renamedTo(rig.public.issue, title))
		for _, fault := range eventFaults(rig.private, rig.public.documentPlace, feed.reads, sent) {
			t.Errorf("%s's events feed %s", feed.who, fault)
		}
	}
}

// TestALiveEventFeedStopsAProjectsEventsAtTheChangeThatEndsItsCallersRead: a person taken off the
// private project's access list while their events subscription is open is sent no event of the
// project from that change on in the log's order - not the project.access_changed, nor the version
// its owner writes next - though the server's clock stands still, so no heartbeat has passed; the
// owner's feed is sent both, and both feeds the public issue's rename that follows. An event of
// the project before the change, such as the private document's own settlement, may reach the
// person either way.
func TestALiveEventFeedStopsAProjectsEventsAtTheChangeThatEndsItsCallersRead(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{clock: clocktest.New(time.Now())})
	live := liveSocketsOn(t, rig.handler, rig.database)
	listed, owner := live(asUser(listedPerson)), live(asUser(brokerTestPerson))
	subscribeEvents(t, listed, "events", nil)
	subscribeEvents(t, owner, "events", nil)
	accessWrite(t, rig.database, "take the listed person off the private project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(context.Background(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, listedPerson,
			model.Actor{Kind: "user", ID: brokerTestPerson})
		return err
	})
	var change int64
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select max(id) from events where type = 'project.access_changed' and project_key = $1
	`, privateTestProject).Scan(&change); err != nil {
		t.Fatalf("read the id of the change of the private project's list: %v", err)
	}
	writePrivateVersion(t, rig)
	const title = "Renamed after the list changed"
	renameIssue(t, rig.handler, rig.public.issue, title)
	private := itemPlace{documentPlace: rig.private}
	for _, event := range feedThrough(t, listed, "events", "the rename of "+rig.public.issue, renamedTo(rig.public.issue, title)) {
		if trace := privateTrace(private, event); trace != "" && event.ID >= change {
			t.Errorf("the person taken off the list by event %d was sent event %d (%s), which holds the private project's %s", change, event.ID, event.Type, trace)
		}
	}
	var changed, version bool
	for _, event := range feedThrough(t, owner, "events", "the rename of "+rig.public.issue, renamedTo(rig.public.issue, title)) {
		changed = changed || event.Type == "project.access_changed" && event.Project == privateTestProject
		version = version || event.Type == "artifact.version" && bytes.Contains(event.raw, []byte(privateEventSecret))
	}
	if !changed || !version {
		t.Errorf("the owner's feed holds the private project's project.access_changed %t and its version %t, want both", changed, version)
	}
}

// seedUnownedEvent writes an event of no owner straight into the log, as an agent's message is
// one, and answers its id: an event every caller reads.
func seedUnownedEvent(t *testing.T, database *store.Store, mark string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'seeded', jsonb_build_object('kind', 'session', 'id', 'seed'), jsonb_build_object('mark', $1::text), false)
		returning id
	`, mark).Scan(&id); err != nil {
		t.Fatalf("seed an event of no owner: %v", err)
	}
	return id
}

// eventIs is whether event is the one id names.
func eventIs(id int64) func(sentEvent) bool {
	return func(event sentEvent) bool { return event.ID == id }
}

// TestALiveEventFeedReadsItsCallersAccessAgainAfterAHeartbeat: a change of what a caller reads
// that no event records - a restricted member made a full member - reaches their open events
// subscription once a heartbeat has passed on the server's clock. While the unlisted person is a
// restricted member on no access list, their feed is sent no event of the public project; made a
// full member and a heartbeat on, it is sent the public issue's next rename.
func TestALiveEventFeedReadsItsCallersAccessAgainAfterAHeartbeat(t *testing.T) {
	t.Parallel()
	const heartbeat = time.Minute
	fake := clocktest.New(time.Now())
	rig := newPrivateDocumentRig(t, testServerOptions{clock: fake, streamHeartbeat: heartbeat})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "restricted", "")
	unlisted := liveSocketsOn(t, rig.handler, rig.database)(asUser(unlistedPerson))
	subscribeEvents(t, unlisted, "events", nil)

	renameIssue(t, rig.handler, rig.public.issue, "Renamed while restricted")
	quiet := seedUnownedEvent(t, rig.database, "while restricted")
	for _, event := range feedThrough(t, unlisted, "events", "the event of no owner", eventIs(quiet)) {
		if event.Project == brokerTestProject {
			t.Errorf("the restricted member was sent event %d (%s) of the public project, which no access list names them on", event.ID, event.Type)
		}
	}

	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	fake.Advance(heartbeat)
	const title = "Renamed once full"
	renameIssue(t, rig.handler, rig.public.issue, title)
	after := seedUnownedEvent(t, rig.database, "once full")
	renamed := false
	for _, event := range feedThrough(t, unlisted, "events", "the event of no owner", eventIs(after)) {
		renamed = renamed || renamedTo(rig.public.issue, title)(event)
	}
	if !renamed {
		t.Errorf("the person made a full member was not sent %s's rename a heartbeat after", rig.public.issue)
	}
}
