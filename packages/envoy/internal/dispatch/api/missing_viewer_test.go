package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestACheckRefusesAContextThatNamesNoViewer(t *testing.T) {
	t.Parallel()
	const named = "session-of-nobody-0001"
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	attempt := &model.MessageDelivery{}
	for name, check := range map[string]func(ctx context.Context) error{
		"a conversation's reader": func(ctx context.Context) error {
			allowed, err := served.socketReadsSession(ctx, named)
			if err != nil && allowed {
				t.Error("a refused check still allows the conversation")
			}
			return err
		},
		"a page of live events": func(ctx context.Context) error {
			page, err := (&socketEventDelivery{server: served, ctx: ctx}).visiblePage([]relayedEvent{{Event: model.Event{ID: 1}}}, 0)
			if err != nil && len(page) != 0 {
				t.Error("a refused check still answers the page")
			}
			return err
		},
		"a replay of live events": func(ctx context.Context) error {
			_, err := served.replayThrough(ctx, 0, 0, time.Time{}, true, 0)
			return err
		},
		"a named session": func(ctx context.Context) error {
			_, err := served.callerSeesSession(ctx, named)
			return err
		},
		"the sessions that an answer names": func(ctx context.Context) error {
			return served.refuseOutsidersNamed(ctx, "", []string{"session:" + named})
		},
		"a list of subscribers": func(ctx context.Context) error {
			_, err := served.visibleSubscribers(ctx, []subscriber{{SessionID: named}})
			return err
		},
		"a delivery population": func(ctx context.Context) error {
			return served.projectDeliveryRows(ctx, &deliveryPopulation{prs: []delivery.DeliveryPullRequest{{Sessions: []string{named}}}})
		},
		"a count of pull requests": func(ctx context.Context) error {
			_, err := served.countVisibleUnfetchablePullRequests(ctx)
			return err
		},
		"the freshness of a delivery view": func(ctx context.Context) error {
			return served.projectDeliveryFreshness(ctx, &delivery.DeliveryFreshnessView{LastError: new("a reconcile error")})
		},
		"a freshness frame": func(ctx context.Context) error {
			frame, err := served.projectDeliveryFrame(ctx, queuedDeliveryFrame{wire: DeliveryLiveFreshness{}})
			if err != nil && frame != nil {
				t.Error("a refused check still answers the frame")
			}
			return err
		},
		"a post's attempts": func(ctx context.Context) error {
			err := served.hideDeliverySessions(ctx, served.deps.Store.Pool, []deliveryIdentity{messageDeliveryIdentity("role:worker", attempt)})
			if err != nil && attempt.SessionID != "" {
				t.Error("a refused check leaves the session's name in the attempt")
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			attempt.SessionID = named
			if err := check(store.WithSystemWork(withHeldViewer(t.Context(), everyProjectViewer))); err != nil {
				t.Errorf("a viewer of every project: %v", err)
			}
			if err := check(store.WithSystemWork(t.Context())); !errors.Is(err, errNoRequestViewer) {
				t.Errorf("no viewer: %v, want %v", err, errNoRequestViewer)
			}
		})
	}
}

func TestASubscriptionWithNoViewerSendsNoRow(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{agentStream: source})
	createPlainIssue(t, handler, "TEST")
	ctx, err := poolguard.ForConcurrentRead(poolguard.WithTransactionTracking(t.Context()))
	if err != nil {
		t.Fatalf("mark the subscription's context for the pool: %v", err)
	}
	for name, subscription := range map[string]struct {
		start func(stream *gatedStream) liveSubscription
		end   string
	}{
		"events": {func(stream *gatedStream) liveSubscription {
			return served.startEventsSubscription(ctx, stream, "feed", new(int64(0)))
		}, liveEndedBehind},
		"agent": {func(stream *gatedStream) liveSubscription {
			return served.startAgentSubscription(ctx, stream, "agent", plannerSessionID)
		}, liveEndedDropped},
	} {
		stream := newGatedStream()
		close(stream.gate)
		running := subscription.start(stream)
		stopOnCleanup(t, name, running)
		if ended, ok := stream.feedNext(t, database, name+" ends").(LiveEnded); !ok || ended.Reason != subscription.end {
			t.Errorf("%s: the first frame is %+v (%t), want the end %s", name, ended, ok, subscription.end)
		}
		testwait.Receive(t, name+" returns", running.(*runningSubscription).done)
		if len(stream.frames) != 0 {
			t.Errorf("%s: %d frames follow the end", name, len(stream.frames))
		}
	}
}

func TestAnUploadToAHiddenIssueAnswersAsToAMissingOne(t *testing.T) {
	t.Parallel()
	fixture := newSightFixture(t)
	closeIssue(t, fixture.rig.handler, fixture.hidden.issue)
	closedSeen := createdIssue(t, "file SEEN's closed issue", fixture.rig.asPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "Closed in SEEN", "force": true})).Key
	closeIssue(t, fixture.rig.handler, closedSeen)
	const missing = sightHidden + "-9999"
	upload := func(version, issue, key, login string) *httptest.ResponseRecorder {
		body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": "shot.png"}, "shot.png", "image/png", pngBytes("a shot"))
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/"+version+"/issues/"+issue+"/artifacts", body)
		request.Header.Set("Content-Type", bodyType)
		request.Header.Set("X-Dispatch-User", login)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		response := httptest.NewRecorder()
		fixture.rig.handler.ServeHTTP(response, request)
		return response
	}
	for _, version := range []string{"v1", "v2"} {
		for _, key := range []string{"", "upload-" + version} {
			want := upload(version, missing, key, sightOutsider)
			if want.Code != http.StatusNotFound {
				t.Fatalf("%s, key %q, a missing issue: %d %s, want 404", version, key, want.Code, want.Body)
			}
			for state, issue := range map[string]string{"closed": fixture.hidden.issue, "open": fixture.hiddenChild} {
				got := upload(version, issue, key, sightOutsider)
				if got.Code != want.Code || got.Body.String() != strings.ReplaceAll(want.Body.String(), missing, issue) {
					t.Errorf("%s, key %q, a hidden %s issue: %d %s, want the missing issue's %d %s",
						version, key, state, got.Code, got.Body, want.Code, want.Body)
				}
			}
			for issue, login := range map[string]string{fixture.hidden.issue: sightControl, closedSeen: sightOutsider} {
				if got := upload(version, issue, key, login); got.Code != http.StatusConflict {
					t.Errorf("%s, key %q, %s's closed %s: %d %s, want 409", version, key, login, issue, got.Code, got.Body)
				}
			}
			if key != "" {
				key += "-open"
			}
			if got := upload(version, fixture.hiddenChild, key, sightControl); got.Code != http.StatusCreated {
				t.Errorf("%s, key %q, %s's open issue: %d %s, want 201", version, key, sightControl, got.Code, got.Body)
			}
		}
	}
}
