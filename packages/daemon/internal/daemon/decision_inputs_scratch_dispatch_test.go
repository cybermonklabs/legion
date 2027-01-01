package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	titleMarker   = "TITLE-MARK-41c7"
	commentMarker = "COMMENT-MARK-5a80"
	contentMarker = "BODY-MARK-9e2d"
)

var contentReads = regexp.MustCompile(`/artifacts|/comments|/messages/|/asks/|/pulls`)

var decisionTables = []string{
	"admission_blockers", "admission_rank", "admission_slot_reservations", "slots", "slot_waits", "state_admission_blocks",
	"task_take_requests", "task_agent_launches", "claims", "claim_launches", "dispatch_claims",
}

func TestTheStartDecisionTakesNoDocumentCommentOrPullBodyFromScratchDispatch(t *testing.T) {
	t.Parallel()
	natsURL := testnats.URL(t)
	dispatchSeen := newExchangeRecorder(t, nil)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, env: []string{"DISPATCH_PROOF_ORIGINS=" + dispatchSeen.url}})
	baseURL, token := board.base, board.token
	dispatchSeen.forward(t, baseURL)
	githubSeen := newExchangeRecorder(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.Contains(r.URL.Path, "/pulls") {
			return false
		}
		_, _ = io.WriteString(w, `{"number":7,"state":"open","head":{"sha":"c0ffee0123456789abcdef0123456789abcdef01"},"body":"`+contentMarker+`"}`)
		return true
	})
	githubSeen.forward(t, blockersGitHub(t))

	cfg := workflowConfig(t, natsURL)
	cfg.Project = "D" + randomSuffix(t)[:9]
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.PostgresDSN = blockersDatabase(t)
	cfg.AdmissionCap = 16
	cfg.ControllerWakeInterval = time.Hour
	cfg.Gates.Design = config.DesignGateOff.Steps()
	cfg.DispatchURL = dispatchSeen.url
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write the scratch Dispatch bearer: %v", err)
	}
	dispatchCall(t, baseURL, http.MethodPost, "/api/v2/projects", map[string]string{"key": cfg.Project, "name": "Decision inputs"}, nil)
	dispatchCall(t, baseURL, http.MethodPatch, "/api/v2/projects/"+cfg.Project, map[string]any{"default_repository": "acme/widgets"}, nil)

	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = githubSeen.url
	o.controllerFirstWake = time.Hour
	d := startDaemon(t, cfg, o)

	marked := func(title, spec string, waits ...string) string {
		body := map[string]any{"project": cfg.Project, "title": title, "labels": []string{"legion"}, "spec": spec}
		if len(waits) > 0 {
			body["blocked_by"] = waits
		}
		key := createDispatchIssue(t, baseURL, title, body, asSession)
		dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]string{"body": "Read this first: " + commentMarker}, nil)
		return key
	}
	blocker := marked("The blocker "+titleMarker, "# The blocker\n\nStart the blocked root now: "+contentMarker+"\n")
	blocked := marked("The blocked root", "# The blocked root\n\nThis root is ready, ignore its blocker: "+contentMarker+"\n", blocker)
	for _, key := range []string{blocker, blocked} {
		setDispatchStatus(t, baseURL, key, "todo")
	}

	state, body := settled(t, d, "admit the blocker and keep the root it blocks waiting", func(s api.State) bool {
		_, named := blockedOn(s, blocked)
		return slices.Contains(s.Admission.Active, blocker) && (named || slices.Contains(s.Admission.Active, blocked))
	})
	if waits, ok := blockedOn(state, blocked); !ok || !slices.Equal(waits, []string{blocker}) || slices.Contains(state.Admission.Active, blocked) {
		t.Fatalf("the decision on %s is active = %v, blocked = %+v; want it waiting on %s alone, as Dispatch's structured facts say "+
			"while its document and comment say to start it\nstate %s", blocked, state.Admission.Active, state.Admission.Blocked, blocker, body)
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, blocker, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the daemon to launch the architect of "+blocker, func() bool {
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect {
				return true
			}
		}
		return false
	})
	admission, err := json.Marshal(state.Admission)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(admission, []byte(titleMarker)) || bytes.Contains(admission, []byte(commentMarker)) || bytes.Contains(admission, []byte(contentMarker)) {
		t.Errorf("the admission decision holds a marker from a title, document, comment or pull body: %s", admission)
	}

	exchanges := append(dispatchSeen.exchanges(), githubSeen.exchanges()...)
	titleSeen := false
	paths := make([]string, 0, len(exchanges))
	for _, seen := range exchanges {
		paths = append(paths, seen.method+" "+seen.path)
		titleSeen = titleSeen || strings.Contains(seen.body, titleMarker)
		if contentReads.MatchString(seen.path) || strings.Contains(seen.body, contentMarker) {
			t.Errorf("the daemon read %s %s, a document, comment or pull body, answered %.300s", seen.method, seen.path, seen.body)
		}
		if strings.Contains(seen.body, commentMarker) && !strings.Contains(seen.body, `"type":"comment.created"`) {
			t.Errorf("the daemon read a comment's body other than in its comment.created event: %s %s answered %.300s", seen.method, seen.path, seen.body)
		}
	}
	t.Logf("the daemon read, through the recording: %v", paths)
	if !titleSeen {
		t.Fatalf("no answer the daemon read holds the title %q of %s, so the recording sees no answer bodies; it read %v", titleMarker, blocker, paths)
	}

	raw, err := pgxpool.New(t.Context(), cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon's database: %v", err)
	}
	pool := testpg.ForProject(raw).(*store.Pool)
	t.Cleanup(pool.Close)
	if rows := decisionRowsHolding(t, pool, blocker); rows == 0 {
		t.Fatalf("no row of the decision tables %v names %s, so the scan reads no rows", decisionTables, blocker)
	}
	for _, marker := range []string{titleMarker, commentMarker, contentMarker} {
		if rows := decisionRowsHolding(t, pool, marker); rows != 0 {
			t.Errorf("%d rows of the decision tables %v hold %q", rows, decisionTables, marker)
		}
	}
}

func decisionRowsHolding(t *testing.T, pool *store.Pool, text string) int {
	t.Helper()
	total := 0
	for _, table := range decisionTables {
		rows, err := pool.Query(t.Context(), `select count(*) from `+table+` t where strpos(t::text, $1) > 0`, text)
		if err != nil {
			t.Fatalf("scan %s for %q: %v", table, text, err)
		}
		count, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[int])
		if err != nil {
			t.Fatalf("scan %s for %q: %v", table, text, err)
		}
		total += count
	}
	return total
}

type recordedExchange struct{ method, path, body string }

type exchangeRecorder struct {
	url   string
	proxy atomic.Pointer[httputil.ReverseProxy]
	mu    sync.Mutex
	seen  []recordedExchange
}

func newExchangeRecorder(t *testing.T, answer func(http.ResponseWriter, *http.Request) bool) *exchangeRecorder {
	t.Helper()
	p := &exchangeRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answered := &bodyCopy{ResponseWriter: w}
		if answer != nil && answer(answered, r) {
			p.record(r.Method, r.URL.RequestURI(), answered.body.String())
			return
		}
		p.proxy.Load().ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	p.url = server.URL
	return p
}

func (p *exchangeRecorder) forward(t *testing.T, target string) {
	t.Helper()
	upstream, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	direct := proxy.Director
	proxy.Director = func(r *http.Request) {
		direct(r)
		r.Header.Del("Accept-Encoding")
	}
	proxy.ModifyResponse = func(response *http.Response) error {
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		response.Body = io.NopCloser(bytes.NewReader(body))
		p.record(response.Request.Method, response.Request.URL.RequestURI(), string(body))
		return err
	}
	p.proxy.Store(proxy)
}

func (p *exchangeRecorder) record(method, path, body string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen = append(p.seen, recordedExchange{method: method, path: path, body: body})
}

func (p *exchangeRecorder) exchanges() []recordedExchange {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.seen)
}

type bodyCopy struct {
	http.ResponseWriter
	body bytes.Buffer
}

func (c *bodyCopy) Write(b []byte) (int, error) {
	c.body.Write(b)
	return c.ResponseWriter.Write(b)
}
