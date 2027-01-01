package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldRounds struct {
	server  *httptest.Server
	opened  atomic.Int32
	arrived chan struct{}
	mu      sync.Mutex
	release chan struct{}
}

func newHeldRounds(t *testing.T) *heldRounds {
	t.Helper()
	h := &heldRounds{arrived: make(chan struct{}), release: make(chan struct{})}
	h.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		wait := h.release
		h.mu.Unlock()
		select {
		case h.arrived <- struct{}{}:
		case <-wait:
			return
		case <-r.Context().Done():
			return
		}
		select {
		case <-wait:
		case <-r.Context().Done():
			return
		}
		project := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v2/projects/"), "/membership")
		_, _ = fmt.Fprintf(w, `{"project":%q,"visibility":"public","owner":"alice@example.com","visible":true}`, project)
	}))
	h.server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			h.opened.Add(1)
		}
	}
	h.server.Start()
	t.Cleanup(h.server.Close)
	t.Cleanup(func() {
		h.mu.Lock()
		select {
		case <-h.release:
		default:
			close(h.release)
		}
		h.mu.Unlock()
	})
	return h
}

func (h *heldRounds) round(t *testing.T, ask func(i int) error) int {
	t.Helper()
	before := h.opened.Load()
	var (
		wg     sync.WaitGroup
		errs   = make([]error, requests.MaySeeAtOnce)
		hasErr atomic.Bool
	)
	for i := range requests.MaySeeAtOnce {
		wg.Go(func() {
			if err := ask(i); err != nil {
				errs[i] = err
				hasErr.Store(true)
			}
		})
	}
	arrived := 0
	testwait.Until(t, fmt.Sprintf("all %d held round requests to arrive or an ask error", requests.MaySeeAtOnce), func() (int, bool) {
		for arrived < requests.MaySeeAtOnce {
			if hasErr.Load() {
				return arrived, true
			}
			select {
			case <-h.arrived:
				arrived++
			default:
				return arrived, false
			}
		}
		return arrived, true
	})
	h.mu.Lock()
	close(h.release)
	h.mu.Unlock()
	wg.Wait()
	h.mu.Lock()
	h.release = make(chan struct{})
	h.mu.Unlock()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	return int(h.opened.Load() - before)
}

func TestTheProjectAccessClientReusesItsConnectionsRoundAfterRound(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		client *http.Client
		opened int
	}{
		{"the broker's client", projectAccessHTTPClient(), 0},
		{"Go's default transport, the control", &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}, requests.MaySeeAtOnce - 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch := newHeldRounds(t)
			t.Cleanup(c.client.CloseIdleConnections)
			get := func(int) error {
				res, err := c.client.Get(dispatch.server.URL)
				if err != nil {
					return err
				}
				_, _ = io.Copy(io.Discard, res.Body)
				return res.Body.Close()
			}
			if first := dispatch.round(t, get); first != requests.MaySeeAtOnce {
				t.Fatalf("the first round opened %d connections; want %d, one for each question at once", first, requests.MaySeeAtOnce)
			}
			if second := dispatch.round(t, get); second != c.opened {
				t.Errorf("the second round opened %d connections; want %d", second, c.opened)
			}
		})
	}
}

func TestTheBrokerAsksProjectAccessOnTheClientThatKeepsItsConnections(t *testing.T) {
	t.Parallel()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("the-broker-account-token\n"), 0o600); err != nil {
		t.Fatalf("write the token file: %v", err)
	}
	if access := projectAccessClient("", tokenFile, 0); access != nil {
		t.Fatalf("projectAccessClient with no URL = %v; want nil", access)
	}

	dispatch := newHeldRounds(t)
	if custom := projectAccessClient(dispatch.server.URL, tokenFile, 50*time.Millisecond); custom == nil || custom.FailureTTL != 50*time.Millisecond {
		t.Fatalf("projectAccessClient(..., 50ms) FailureTTL = %v, want 50ms", custom)
	}
	access := projectAccessClient(dispatch.server.URL, tokenFile, 0)
	if access == nil {
		t.Fatalf("projectAccessClient(%s) = nil; want the client", dispatch.server.URL)
	}
	if access.FailureTTL != 0 {
		t.Fatalf("projectAccessClient(..., 0) FailureTTL = %s, want 0", access.FailureTTL)
	}
	ask := func(round int) func(i int) error {
		return func(i int) error {
			project := fmt.Sprintf("R%dP%d", round, i)
			answer, err := access.Access(context.Background(), project, "")
			if err == nil && (answer.Project != project || !answer.Visible) {
				err = fmt.Errorf("answered %+v; want %s public", answer, project)
			}
			return err
		}
	}
	if first := dispatch.round(t, ask(1)); first != requests.MaySeeAtOnce {
		t.Fatalf("the first round opened %d connections; want %d, one for each question at once", first, requests.MaySeeAtOnce)
	}
	if second := dispatch.round(t, ask(2)); second != 0 {
		t.Errorf("the second round opened %d connections; want 0: main's project access must keep requests.MaySeeAtOnce idle connections (projectAccessHTTPClient), where Go's default client keeps two", second)
	}
}

func TestProjectAccessAloneCannotReleaseAStoredHold(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const person = "member-kind-reader@example.com"
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{person: projectaccess.MemberFull})
	dispatch.SetHeld(person, false)
	file := writeTempFile(t, "project-access-test-token", []byte(dispatch.Token+"\n"))
	access := projectAccessClient(dispatch.URL, file, 0)
	st := storetest.Open(t)
	access.Keep(st, nil, nil)
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	held := true
	if saved, err := st.KeepPersonAnswer(ctx, person, projectaccess.MemberRestricted, at, &held, at, nil, 0); err != nil || !saved {
		t.Fatalf("save the initial hold: saved=%t, error=%v", saved, err)
	}
	if kind, err := access.MemberKind(ctx, person); err != nil || kind != projectaccess.MemberFull || dispatch.Calls() != 1 {
		t.Fatalf("project access answered kind=%q, error=%v after %d Dispatch reads, want full from one read", kind, err, dispatch.Calls())
	}
	if err := access.AwaitKept(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if kind, found, err := st.KeptMemberKind(ctx, person); err != nil || !found || kind.Kind != projectaccess.MemberFull {
		t.Errorf("saved member kind = %+v (found %t, error %v), want full", kind, found, err)
	}
	if standing, found, err := st.PersonStanding(ctx, person); err != nil || !found || !standing.Held || !standing.AsOf.Equal(at) {
		t.Errorf("project access changed the saved hold: %+v (found %t, error %v), want a hold at %v", standing, found, err, at)
	}
}

func TestTheRepositoriesReaderIsBuiltFromItsOwnSettings(t *testing.T) {
	t.Parallel()
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		"PRIV": {Visibility: "private", Resolved: []string{"acme/gadgets", "acme/widgets"}},
	}, nil)
	dir := t.TempDir()
	tokenFile, wrongFile := filepath.Join(dir, "token"), filepath.Join(dir, "wrong-token")
	for path, body := range map[string]string{tokenFile: dispatch.Token + "\n", wrongFile: "another-account-token\n"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	if reader := projectRepositoriesClient("", tokenFile); reader != nil {
		t.Fatalf("projectRepositoriesClient with no URL = %v; want nil", reader)
	}
	reader := projectRepositoriesClient(dispatch.URL, tokenFile)
	if reader == nil {
		t.Fatalf("projectRepositoriesClient(%s) = nil; want a reader", dispatch.URL)
	}
	if repositories, err := reader.Repositories(t.Context(), "PRIV"); err != nil || strings.Join(repositories, " ") != "acme/gadgets acme/widgets" {
		t.Fatalf("the reader's answer about PRIV = %v, %v; want acme/gadgets and acme/widgets", repositories, err)
	}
	if repositories, err := projectRepositoriesClient(dispatch.URL, wrongFile).Repositories(t.Context(), "PRIV"); err == nil || repositories != nil {
		t.Fatalf("a reader presenting another bearer answered %v, %v; want an error and no list", repositories, err)
	}
	_, err := projectRepositoriesClient(dispatch.URL, filepath.Join(dir, "no-such-token")).Repositories(t.Context(), "PRIV")
	if err == nil || !strings.Contains(err.Error(), "BROKER_PROJECT_REPOSITORIES_TOKEN_FILE") || strings.Contains(err.Error(), "BROKER_PROJECT_ACCESS_TOKEN_FILE") {
		t.Fatalf("a reader of a token file it cannot read answered %v; want an error naming BROKER_PROJECT_REPOSITORIES_TOKEN_FILE and not BROKER_PROJECT_ACCESS_TOKEN_FILE", err)
	}
}

func TestEndUnrecordedSignInsFollowsProjectAccess(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		projectAccess projectaccess.Access
		want          bool
	}{
		{name: "without project access", want: false},
		{name: "with project access", projectAccess: &projectaccess.Client{}, want: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := endUnrecordedSignIns(c.projectAccess); got != c.want {
				t.Fatalf("endUnrecordedSignIns(%T) = %t, want %t", c.projectAccess, got, c.want)
			}
		})
	}
}
