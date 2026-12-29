package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAHistoryCutStoresNothingAndNextReadGetsMainAnswer(t *testing.T) {
	t.Parallel()
	var active, healthy atomic.Bool
	var issue string
	arrived := make(chan struct{}, 4)
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	mux := http.NewServeMux()
	mux.HandleFunc(parityInstallation, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc(parityToken, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc(parityRepository, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, parityRepo)
	})
	mux.HandleFunc(parityCommit, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, headCommit) })
	mux.HandleFunc(parityPulls, func(w http.ResponseWriter, _ *http.Request) {
		if !active.Load() {
			fmt.Fprint(w, `[]`)
			return
		}
		pull := func(number int, title string) string {
			return fmt.Sprintf(`{"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d","state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z","head":{"ref":"topic","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}`, number, title, parityRepo, number, headCommit, parityRepo, parityRepo)
		}
		fmt.Fprintf(w, `[%s,%s]`, pull(8711, issue+" first head"), pull(8712, "Tidy the build"))
	})
	mux.HandleFunc(parityPullCommits, func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("number") == "8712" && !healthy.Load() {
			arrived <- struct{}{}
			select {
			case <-r.Context().Done():
				return
			case <-release:
			}
		}
		fmt.Fprintf(w, `[{"sha":%q,"commit":{"message":%q}}]`, headCommit, "a step\n\nDispatch: "+issue)
	})
	mux.HandleFunc(parityCompare, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"status":"diverged"}`) })
	fake := clocktest.New(time.Now())
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP}),
		clock:         fake,
	})
	issue = issueInRepository(t, handler, "HSTOP", parityRepo, "A history cut leaves no stored answer").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", parityBeforeMergeCheck)
	if response := recordResult(t, handler, issue, resultBody("k1", "pass", headCommit, nil)); response.Code != http.StatusCreated {
		t.Fatalf("record: %s", response.Body.String())
	}
	awaitBackgroundWrites(t, served)
	active.Store(true)
	start := fake.Now()
	request, cancel := context.WithCancel(t.Context())
	defer cancel()
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, newDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice").WithContext(request))
		answers <- response
	}()
	testwait.Receive(t, "the second head's history page to reach GitHub", arrived)
	armed := false
	for _, at := range fake.Armed() {
		armed = armed || at.Equal(start.Add(40*time.Second))
	}
	if !armed {
		cancel()
		letGo()
		testwait.Receive(t, "the canceled read", answers)
		t.Fatal("the history read armed no deadline at forty seconds")
	}
	fake.Advance(39 * time.Second)
	select {
	case response := <-answers:
		t.Fatalf("history answered before forty seconds: %d %s", response.Code, response.Body.String())
	default:
	}
	fake.Advance(time.Second)
	response := testwait.Receive(t, "the history deadline to end the page without ending the results read", answers)
	if response.Code != http.StatusOK {
		t.Fatalf("cut results: status=%d body=%s", response.Code, response.Body.String())
	}
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_heads where repo = $1 and number in (8711, 8712)`, parityRepo).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Errorf("the cut history stored %d head rows, want none, including the earlier complete head", rows)
	}
	healthy.Store(true)
	letGo()
	response = dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("healthy results: status=%d body=%s", response.Code, response.Body.String())
	}
	check := checkOf(t, decodeBody[issueResults](t, response), "k1")
	if check.PassStands.Answer != "yes" {
		t.Errorf("the healthy read's pass is %+v, want yes as the unbounded read answers", check.PassStands)
	}
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_heads where repo = $1 and number in (8711, 8712) and attribution_complete`, parityRepo).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Errorf("the healthy read stored %d complete heads, want both", rows)
	}
}
