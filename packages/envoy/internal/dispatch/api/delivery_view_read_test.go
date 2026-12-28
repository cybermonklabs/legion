package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// deliveryReader is alice as a live subscription carries her. A read under no viewer admits no session group, and no
// subscription reads under none.
func deliveryReader(t *testing.T, served *server) model.Actor {
	t.Helper()
	reader := model.BrowserActor("alice")
	viewer, err := served.viewerOf(t.Context(), reader)
	if err != nil {
		t.Fatalf("read what the subscriber of a delivery view sees: %v", err)
	}
	reader.Viewer = &viewer
	return reader
}

func deliveryReaderContext(t *testing.T, served *server) context.Context {
	t.Helper()
	return served.requestContext(socketReaderContext(t.Context(), deliveryReader(t, served)))
}

func readDeliveryBody(t *testing.T, database *store.Store, kind, query string) json.RawMessage {
	t.Helper()
	values, err := url.ParseQuery(query)
	if err != nil {
		t.Fatalf("parse the %s query %q: %v", kind, query, err)
	}
	now := hubClockOf{clock.Real()}
	spec := deliveryLiveSpec{kind: kind, query: values}
	if kind == deliveryLivePipeline {
		at, err := parseOptionalRFC3339(values, "at", now.Now())
		if err != nil {
			t.Fatalf("the %s query %q: %v", kind, query, err)
		}
		at = at.UTC()
		spec.at = &at
	} else {
		if spec.from, spec.to, err = parseDeliveryWindow(values); err != nil {
			t.Fatalf("the %s query %q: %v", kind, query, err)
		}
		values.Del("from")
		values.Del("to")
	}
	requests := database
	if !database.Pool.IsRequest() {
		requests = storetest.RequestAsReleased(t, database)
	}
	served := directServer(Deps{Store: requests, System: database})
	hub := newDeliveryHub(served, t.Context(), now)
	ctx := deliveryReaderContext(t, served)
	var read deliveryViewRead
	body, err := spec.classes().read(hub, ctx, spec, now.Now(), &read)
	if err != nil {
		t.Fatalf("read the %s view of %q: %v", kind, query, err)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the %s view of %q: %v", kind, query, err)
	}
	return encoded
}

func decodeDeliveryBody[T any](t *testing.T, database *store.Store, kind, query string) T {
	t.Helper()
	raw := readDeliveryBody(t, database, kind, query)
	var body T
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the %s view of %q: %v, body=%s", kind, query, err, raw)
	}
	return body
}

// TestEveryLiveViewReadsBesideAHiddenProject reads each kind of live view once as the hub reads it, for a full member
// who may not see the parent of the issue that the view shows. Some statements ask for an owner rule only for such a
// reader. A view that does not declare the rule fails at every read, and the hub tries again without telling its page.
func TestEveryLiveViewReadsBesideAHiddenProject(t *testing.T) {
	t.Parallel()
	f := newItemConsumerFixture(t)
	const project, number = "ITEMOPEN", 7101
	owner := model.BrowserActor(accessOwner)
	if _, err := delivery.PutSettings(t.Context(), f.database.Pool, pipelineSettings(), owner); err != nil {
		t.Fatal(err)
	}
	opened, merged := f.at.Add(-3*time.Hour), f.at.Add(-2*time.Hour)
	f.deliver(t, delivery.DeliveryPullRequest{Number: number, Title: "Measured work", CreatedAt: &opened, MergedAt: &merged, FirstCommitAt: &opened})
	seedExec(t, f.database, "give the hidden issue a priority", `update issues set priority = 1 where key = $1`, f.hidden)
	seedExec(t, f.database, "put the visible issue below the hidden one", `update issues set parent_key = $1 where key = $2`, f.hidden, f.visible)
	if _, err := legion.PutSettings(t.Context(), f.database.Pool, project, "https://daemon.example/state", owner); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	seedLegionObservation(t, f.database, project, f.visible, legion.FieldPhase, `"`+legion.PhaseImplementing+`"`, now.Add(-time.Hour))
	seedLegionRead(t, f.database, project, now, "")
	f.makePrivate(t, "ITEMHIDE")

	deps := f.deps
	deps.Store = storetest.Request(t, f.database)
	served := directServer(deps)
	reader := model.BrowserActor(accessFull)
	viewer, err := served.viewerOf(t.Context(), reader)
	if err != nil {
		t.Fatal(err)
	}
	reader.Viewer = &viewer
	lifetime := store.WithSystemWork(t.Context())
	hub := newDeliveryHub(served, lifetime, hubClockOf{clock.Real()})
	from, to := f.at.Add(-24*time.Hour), f.at.Add(time.Hour)
	views := map[string]struct {
		view  DeliveryLiveView
		shows string
	}{
		deliveryLiveTimeline: {timelineRange(from, to, ""), `"priority":"P1"`},
		deliveryLiveMeasures: {measuresRange(from, to, "priority=P1"), `"reverts":0,"total":1,`},
		deliveryLivePipeline: {livePipelineView(nil), `"merge_to_production"`},
		legionBoardView:      {legionView(project), `"resolved_priority":1`},
		legionIssueView:      {DeliveryLiveView{Kind: legionIssueView, Issue: issueMember(f.visible)}, `"configured":true`},
	}
	for kind := range deliveryLiveKinds {
		t.Run(kind, func(t *testing.T) {
			held, listed := views[kind]
			if !listed {
				t.Fatal("this test reads no view of this kind")
			}
			spec, refusal := parseDeliveryLiveView(held.view)
			if refusal == nil && kind == legionBoardView {
				refusal = spec.seenBy(viewer.Sees)
			}
			if refusal != nil {
				t.Fatalf("the view is refused: %+v", refusal)
			}
			spec.forReader(reader, served.socketAccess.Epoch())
			read, err := hub.read(&hubGeneration{ctx: lifetime}, &deliveryView{spec: spec}, spec, 0)
			if err != nil {
				t.Fatalf("each read of the view fails: %v", err)
			}
			body := string(read.body.body)
			if !strings.Contains(body, held.shows) {
				t.Errorf("the view does not show %s, so its read proves nothing here: %s", held.shows, body)
			}
			if strings.Contains(body, f.hidden) {
				t.Errorf("the view names the hidden issue %s: %s", f.hidden, body)
			}
		})
	}
}

// TestAReadThatLostItsReaderShowsNothing runs reads of a reader's rows under a context that carries none. The control is
// the same read for alice.
func TestAReadThatLostItsReaderShowsNothing(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	seedHubSettings(t, database)
	issue := createPlainIssue(t, handler, "OPEN")
	served := directServer(deps)
	settings, err := delivery.GetSettings(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	nobody := context.WithValue(t.Context(), expectsLostReader{}, new(atomic.Pointer[string]))
	for what, read := range map[string]func(context.Context) error{
		"the rows of the timeline": func(ctx context.Context) error {
			_, err := served.readDeliveryPopulation(ctx, settings, now.Add(-time.Hour), now, nil, true)
			return err
		},
		"the rows of the pipeline": func(ctx context.Context) error {
			_, err := served.readPipelinePopulation(ctx, settings, now)
			return err
		},
		"the delivery settings": func(ctx context.Context) error {
			_, err := served.projectDeliverySettings(ctx, settings)
			return err
		},
		"an issue with its pull request": func(ctx context.Context) error {
			_, err := served.readIssue(ctx, model.Actor{}, issue, false, everyIssueReadPart)
			return err
		},
		"the merges that hold a close to its checks": func(ctx context.Context) error {
			_, err := served.closeHeads(ctx, served.deps.Store.Pool, issue, nil)
			return err
		},
	} {
		if err := read(nobody); !errors.Is(err, errNoRequestViewer) {
			t.Errorf("%s, read for nobody, answers %v, want %v", what, err, errNoRequestViewer)
		}
		if err := read(deliveryReaderContext(t, served)); err != nil {
			t.Errorf("read %s for alice: %v", what, err)
		}
	}
	if !hidesPriorities(nobody) || hidesPriorities(deliveryReaderContext(t, served)) {
		t.Error("an issue's priorities are shown to nobody, or hidden from alice")
	}
}
