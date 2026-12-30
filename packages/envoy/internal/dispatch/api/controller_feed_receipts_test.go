package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestWriteAudienceHidesControllerFeedFromAnAllRowsViewer(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "An issue with a controller feed copy", nil)
	ordinary := model.Event{IssueKey: &issue, Project: brokerTestProject, Type: "issue.created"}
	if err := rig.database.Pool.QueryRow(t.Context(), `select id from events where issue_key = $1 and type = 'issue.created'`, issue).Scan(&ordinary.ID); err != nil {
		t.Fatalf("read the issue creation: %v", err)
	}
	feed := appendFeedEvents(t, rig.database, model.Event{ProjectKey: new(brokerTestProject), Project: brokerTestProject}, model.ControllerFeedEventType)[0]
	viewer := *model.ServerViewer
	if !access.SeesEveryRow(viewer) {
		t.Fatal("the test viewer must be able to read every row")
	}
	const ordinaryRecipient = "ses_issue_subscriber"
	for _, row := range []struct {
		name    string
		partial bool
	}{
		{name: "resolved selection"},
		{name: "feed omitted from partial selection", partial: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig.served.deps.ResolveWriteDestinations = func(context.Context, []int64) ([]model.WriteEventDestinations, error) {
				selected := []model.WriteEventDestinations{
					{Event: ordinary, Items: []model.WriteRecipient{writeAudienceSession(ordinaryRecipient)}},
				}
				if row.partial {
					return selected, errors.New("recipient resolution incomplete")
				}
				return append(selected, model.WriteEventDestinations{
					Event: feed,
					Items: []model.WriteRecipient{{Kind: "role", ID: "project-controller", State: "routed"}},
				}), nil
			}
			answer := rig.served.writeRecipientAudience(t.Context(), []int64{ordinary.ID, feed.ID}, func() (model.Viewer, error) {
				return viewer, nil
			})
			if !slices.Equal(answer.EventIDs, []int64{ordinary.ID}) {
				t.Errorf("event IDs %v, want issue event %d present and controller feed %d absent", answer.EventIDs, ordinary.ID, feed.ID)
			}
			if len(answer.Items) != 1 || !audienceNamesRecipient(answer, "session", ordinaryRecipient) {
				t.Errorf("recipients %v, want only %s", answer.Items, ordinaryRecipient)
			}
			if want := !row.partial; answer.Known != want {
				t.Errorf("write audience known = %v, want %v", answer.Known, want)
			}
		})
	}
}

const controllerCursorSecret = "private controller cursor fixture body"

func appendPrivateControllerCursor(t *testing.T, rig *liveSocketRig, project string, predecessor int64) int64 {
	t.Helper()
	ctx := t.Context()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	feed, err := rig.served.deps.Events.Append(ctx, tx, model.Event{
		ProjectKey: &project,
		Type:       model.ControllerFeedEventType,
		Actor:      model.ControllerFeedActor,
		Payload:    model.ControllerFeedEventPayload{Project: project, Text: controllerCursorSecret},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if newest := eventHead(t, rig.database); predecessor <= 0 || feed.ID <= predecessor || newest != feed.ID {
		t.Fatalf("public predecessor %d, controller copy %d, raw head %d, want a private copy at the raw head", predecessor, feed.ID, newest)
	}
	return feed.ID
}

func TestAFreshEventsStartNamesThePublicPredecessor(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	const project = "CURSOR"
	issue := createPlainIssue(t, rig.handler, project)
	public := eventHead(t, rig.database)
	private := appendPrivateControllerCursor(t, rig, project, public)
	if starts := relayStartsRead(rig.served.eventRelay); starts != 0 {
		t.Fatalf("the relay has already read its starting position %d times, want its first start on the next subscription", starts)
	}

	fresh := rig.dialBuild(t, "dev", asUser("alice"))
	if start := subscribeEventsStart(t, fresh, "fresh", nil); start.Since != strconv.FormatInt(public, 10) || start.ReplayComplete {
		t.Errorf("fresh events_start = %+v, want public predecessor %d and incomplete replay with private feed %d at the head", start, public, private)
	}
	if raw := relayPublished(rig.served.eventRelay); raw != private {
		t.Errorf("the relay's raw position = %d, want the committed private feed id %d", raw, private)
	}
	resume := rig.dialBuild(t, "dev", asUser("alice"))
	if start := subscribeEventsStart(t, resume, "resume", &public); start.Since != strconv.FormatInt(public, 10) || !start.ReplayComplete {
		t.Errorf("events_start from a known public cursor = %+v, want %d and complete replay", start, public)
	}
	guessed := rig.dialBuild(t, "dev", asUser("alice"))
	if start := subscribeEventsStart(t, guessed, "guessed", &private); start.Since != strconv.FormatInt(public, 10) || start.ReplayComplete {
		t.Errorf("events_start from a guessed private cursor = %+v, want public predecessor %d and incomplete replay", start, public)
	}

	renameIssue(t, rig.handler, issue, "Public event after the private feed")
	next := eventHead(t, rig.database)
	for _, reader := range []struct {
		client *socketClient
		sub    string
	}{{fresh, "fresh"}, {resume, "resume"}, {guessed, "guessed"}} {
		frame, event := nextEvent(t, reader.client, reader.sub)
		if event.ID != next || event.Type != "issue.updated" || strings.Contains(string(frame.Event), controllerCursorSecret) {
			t.Errorf("%s first event after events_start = %s, want public issue update %d", reader.sub, frame.Event, next)
		}
	}
}

func TestAV2PositionRefusalNamesThePublicPredecessor(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	const project = "CURSOR"
	issue := createPlainIssue(t, rig.handler, project)
	public := eventHead(t, rig.database)
	private := appendPrivateControllerCursor(t, rig, project, public)

	for _, route := range []struct {
		name, path, parameter, field string
	}{
		{"events", "/api/v2/events", "?", "id"},
		{"references", "/api/v2/references?to=dispatch://" + issue, "&", "source_seq"},
	} {
		t.Run(route.name, func(t *testing.T) {
			at := func(t *testing.T, after int64) *httptest.ResponseRecorder {
				t.Helper()
				path := route.path + route.parameter + "after=" + strconv.FormatInt(after, 10)
				response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
				if strings.Contains(response.Body.String(), controllerCursorSecret) {
					t.Errorf("GET %s exposed the private feed body", path)
				}
				return response
			}
			for _, position := range []struct {
				name  string
				after int64
			}{{"above raw maximum", private + 1}, {"at the private id", private}} {
				t.Run(position.name, func(t *testing.T) {
					response := at(t, position.after)
					requireRefused(t, response, http.StatusBadRequest, "POSITION_INVALID")
					want := fmt.Sprintf("above this log's last %s, %d:", route.field, public)
					if refusal := decodeBody[refusalAnswer](t, response); !strings.Contains(refusal.Error, want) {
						t.Errorf("GET %s after %d: %q, want %q with private feed %d at the head", route.name, position.after, refusal.Error, want, private)
					}
				})
			}
			response := at(t, public)
			requireTaken(t, "read after the public predecessor", response, http.StatusOK)
			if page := decodeBody[logPage[feedEvent]](t, response); len(page.Items) != 0 {
				t.Errorf("%s after public event %d returned %+v, want an empty page", route.name, public, page.Items)
			}
		})
	}
}
