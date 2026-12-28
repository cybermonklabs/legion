//go:build multiprocess

package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

const (
	// rolloutApp is ada's GitHub App. The API caller the fleet lists makes its operations as that App.
	rolloutApp     = "ROLL_APP"
	rolloutAppID   = "123456"
	rolloutAccount = "acme-org"

	// The kind of rolloutKept binds keptHost in every generation. The kind of rolloutDropped binds
	// droppedHost until a narrow generation (rolloutProfiles).
	rolloutKept      = "ROLL_KEPT"
	rolloutKeptValue = "roll-kept-value"
	rolloutDropped   = "ROLL_DROPPED"
	keptHost         = "kept.fleet.test"
	droppedHost      = "dropped.fleet.test"

	servicePath       = "/v1/things"
	serviceStream     = "/v1/stream"
	serviceUnanswered = "/v1/unanswered"
	serviceFirstLine  = "the first line\n"
	serviceLastLine   = "the last line\n"
)

// rolloutUpstreams is what the brokers of a fleet call: the service at both airlock hosts, and GitHub.
type rolloutUpstreams struct {
	service *proxyrulestest.Service
	// finish has the service end each answer it holds: serviceStream's after its first line, and
	// serviceUnanswered's before any of it.
	finish chan struct{}
	github *mintingGitHub
}

func newRolloutUpstreams(t *testing.T) *rolloutUpstreams {
	t.Helper()
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{keptHost, droppedHost}})
	if err != nil {
		t.Fatalf("start the stand-in service: %v", err)
	}
	t.Cleanup(service.Close)
	u := &rolloutUpstreams{service: service, finish: make(chan struct{}), github: newMintingGitHub(t)}
	service.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		switch seen.Path {
		case serviceStream:
			_, _ = io.WriteString(w, serviceFirstLine)
			_ = http.NewResponseController(w).Flush()
		case serviceUnanswered:
		default:
			return false
		}
		select {
		case <-u.finish:
			_, _ = io.WriteString(w, serviceLastLine)
		case <-r.Context().Done():
		}
		return true
	})
	return u
}

func (u *rolloutUpstreams) env(t *testing.T) []string {
	t.Helper()
	return []string{
		"BROKER_AIRLOCK_TEST_RESOLVE=" + keptHost + "=" + u.service.Addr() + " " + droppedHost + "=" + u.service.Addr(),
		"BROKER_AIRLOCK_TEST_DIAL_ALLOW=" + keptHost + ":443 " + droppedHost + ":443",
		"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE=" + writeTempFile(t, "service-ca.pem", u.service.Authority().CertificatePEM()),
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + u.github.url,
		"BROKER_GITHUB_APP_OPERATIONS=dispatch=" + rolloutApp + ":" + rolloutAppID,
		"BROKER_GITHUB_APP_FIELD_SECRETS=" + rolloutApp,
	}
}

// mintingGitHub is a stand-in GitHub, where rolloutAccount has installed the App. It keeps each
// installation token it mints, and each is a token of its own.
type mintingGitHub struct {
	url   string
	stand *proxyrulestest.GitHubStand
	mu    sync.Mutex
	made  []string
}

func newMintingGitHub(t *testing.T) *mintingGitHub {
	t.Helper()
	service, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(service.Close)
	g := &mintingGitHub{url: service.URL(), stand: proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: map[string]int64{rolloutAccount: 7}, DistinctTokens: true})}
	service.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		if seen.Method != http.MethodPost || !strings.HasSuffix(seen.Path, "/access_tokens") {
			return g.stand.Answer(w, r, seen)
		}
		answered := httptest.NewRecorder()
		g.stand.Answer(answered, r, seen)
		var token struct {
			Token string `json:"token"`
		}
		if json.Unmarshal(answered.Body.Bytes(), &token) == nil && token.Token != "" {
			g.mu.Lock()
			g.made = append(g.made, token.Token)
			g.mu.Unlock()
		}
		for name, values := range answered.Header() {
			w.Header()[name] = values
		}
		w.WriteHeader(answered.Code)
		_, _ = w.Write(answered.Body.Bytes())
		return true
	})
	return g
}

func (g *mintingGitHub) minted() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.made)
}

func (g *mintingGitHub) revoked(token string) bool {
	sum := sha256.Sum256([]byte(token))
	return slices.ContainsFunc(g.stand.Calls(), func(call proxyrulestest.GitHubCall) bool {
		return call.Method == http.MethodDelete && call.TokenSHA256 == hex.EncodeToString(sum[:]) && call.Status == http.StatusNoContent
	})
}

// appOperation has the API caller the fleet lists read the App's installations through c's route, as
// the App BROKER_GITHUB_APP_OPERATIONS binds that caller to.
func (c *rolloutCluster) appOperation() error {
	body, err := json.Marshal(wire.AppOperationRequest{Operation: wire.AppOperationListInstallations, Page: 1, PerPage: 10})
	if err != nil {
		return err
	}
	answer, err := c.client.send(http.MethodPost, "/v1/github/app-operations", map[string]string{
		"Authorization": "Bearer " + c.fleet.caller.Token, "Content-Type": "application/json",
	}, body)
	if err != nil {
		return err
	}
	if answer.status != http.StatusOK || answer.header.Get(wire.HeaderUpstream) != wire.UpstreamGitHub || !strings.Contains(string(answer.body), rolloutAccount) {
		var refused struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(answer.body, &refused)
		return refusal(answer.status, refused.Code, string(answer.body))
	}
	return nil
}

// narrowed asks for the App's token as an agent-secrets of an earlier release does, with a github_app
// field on the request and on the release.
func (w *trafficWorker) narrowed() error {
	field := map[string]any{"github_app": map[string]string{"owner": rolloutAccount}}
	asked, err := w.ask(field, rolloutApp, "granted")
	if err != nil {
		return err
	}
	released, err := w.release(asked, field)
	if err != nil {
		return err
	}
	var echoed struct {
		GitHubApp struct {
			Owner string `json:"owner"`
		} `json:"github_app"`
	}
	if err := json.Unmarshal([]byte(released.Body), &echoed); err != nil {
		return err
	}
	if released.Status != http.StatusOK || echoed.GitHubApp.Owner != rolloutAccount || !strings.Contains(released.Values[rolloutApp], `"`+rolloutAccount+`"`) {
		return refusal(released.Status, released.Code, released.Body)
	}
	return nil
}

// connectRefusal is an airlock's refusal of a CONNECT, which the client otherwise gives as a failed
// connection.
type connectRefusal struct{ error }

// proxied calls keptHost through the airlock with a grant of its own.
func (w *trafficWorker) proxied() error {
	asked, err := w.ask(nil, rolloutKept, "granted")
	if err != nil {
		return err
	}
	released, err := w.release(asked, nil)
	if err != nil {
		return err
	}
	if released.Status != http.StatusOK || released.Airlock == nil {
		return refusal(released.Status, released.Code, released.Body)
	}
	err = w.cluster.throughAirlock(released)
	w.note(asked.RequestID, err, func(e *rolloutEffects) { e.proxied = true })
	return err
}

// throughAirlock calls keptHost with what released holds, through the airlock of the next process
// behind c's route.
func (c *rolloutCluster) throughAirlock(released fleetRelease) error {
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{RootCAs: c.roots, MinVersion: tls.VersionTLS12},
		Proxy:             http.ProxyURL(&url.URL{Scheme: "http", User: url.UserPassword("agent", released.Airlock.ProxyPassword), Host: "airlock.fleet.test"}),
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			addr, err := c.route.nextAirlock()
			if err != nil {
				return nil, err
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
		OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, answer *http.Response) error {
			if answer.StatusCode != http.StatusOK {
				return connectRefusal{refusal(answer.StatusCode, answer.Header.Get("Cipher-Proxy-Code"), "the airlock's answer to the CONNECT")}
			}
			return nil
		},
	}}
	request, err := http.NewRequestWithContext(c.client.ctx, http.MethodGet, "https://"+keptHost+servicePath, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+released.Airlock.Names[rolloutKept].Slots[requests.SlotValue])
	response, err := client.Do(request)
	if refused := (connectRefusal{}); errors.As(err, &refused) {
		return refused.error
	}
	if err != nil {
		return c.client.unanswered(fmt.Errorf("the airlock: %w", err))
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return c.client.unanswered(fmt.Errorf("the airlock: %w", err))
	}
	if response.StatusCode != http.StatusOK || response.Header.Get("Cipher-Proxy-Forwarded") != "true" {
		return refusal(response.StatusCode, response.Header.Get("Cipher-Proxy-Code"), string(body))
	}
	return nil
}
