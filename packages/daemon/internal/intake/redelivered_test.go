package intake_test

import (
	"bytes"
	"crypto"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

const (
	redeliveredProject  = "ACME"
	redeliveredIssue    = "ACME-7"
	redeliveredRepo     = "acme/widgets"
	redeliveredNumber   = 7
	redeliveredGUID     = "8a4f2c10-b5e6-11f0-9d3e-0c7f1e2a4b6d"
	redeliveredSecret   = "redelivered-webhook-secret"
	redeliveredClientID = "Iv1.redelivered"
	githubSubjects      = "notifications.github.>"
)

type redeliveredRepositories struct{}

func (redeliveredRepositories) ResolveRepository(resolved string) (workflow.Resolution, error) {
	if resolved == redeliveredRepo {
		return workflow.Resolution{Repo: redeliveredRepo, DefaultBranch: "main", GitHubRepo: redeliveredRepo}, nil
	}
	return workflow.Resolution{Refusal: "GitHub has not been read for " + resolved + " yet", Unread: true}, nil
}

type listenerProcess struct {
	port   int
	output *processOutput
}

type processOutput = testlog.Buffer

func (l *listenerProcess) line(t *testing.T, text string) string {
	t.Helper()
	for line := range strings.SplitSeq(l.output.String(), "\n") {
		if strings.Contains(line, text) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

type hookDelivery struct {
	ID             int64     `json:"id"`
	GUID           string    `json:"guid"`
	DeliveredAt    time.Time `json:"delivered_at"`
	Redelivery     bool      `json:"redelivery"`
	Duration       float64   `json:"duration"`
	Status         string    `json:"status"`
	StatusCode     int       `json:"status_code"`
	Event          string    `json:"event"`
	Action         *string   `json:"action"`
	InstallationID int64     `json:"installation_id"`
	RepositoryID   int64     `json:"repository_id"`
}

type fakeGitHub struct {
	t         *testing.T
	url       string
	publicKey *rsa.PublicKey
	clientID  string
	webhook   string
	client    *http.Client

	mu       sync.Mutex
	log      []hookDelivery
	bodies   map[int64][]byte
	nextID   int64
	requests []int64
}

func (g *fakeGitHub) deliver(guid, event, action string, body []byte) hookDelivery {
	return g.send(guid, event, action, body, false)
}

func (g *fakeGitHub) send(guid, event, action string, body []byte, redelivery bool) hookDelivery {
	request, err := http.NewRequest(http.MethodPost, g.webhook, bytes.NewReader(body))
	if err != nil {
		g.t.Errorf("webhook request: %v", err)
		return hookDelivery{}
	}
	mac := hmac.New(sha256.New, []byte(redeliveredSecret))
	mac.Write(body)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "GitHub-Hookshot/redelivered")
	request.Header.Set("X-GitHub-Delivery", guid)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	started := time.Now()
	code := 0
	if response, err := g.client.Do(request); err == nil {
		code = response.StatusCode
		_ = response.Body.Close()
	}
	status := "OK"
	if code < 200 || code > 299 {
		status = fmt.Sprintf("Invalid HTTP Response: %d", code)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nextID += 17
	recorded := hookDelivery{ID: g.nextID, GUID: guid, DeliveredAt: started.UTC(), Redelivery: redelivery,
		Duration: time.Since(started).Seconds(), Status: status, StatusCode: code, Event: event,
		Action: &action, InstallationID: 135459902, RepositoryID: 4242}
	g.log = append(g.log, recorded)
	g.bodies[recorded.ID] = body
	return recorded
}

func (g *fakeGitHub) requestsAndLog() ([]int64, []hookDelivery) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests), slices.Clone(g.log)
}

func (g *fakeGitHub) list(w http.ResponseWriter, r *http.Request) {
	if !g.verifyAppJWT(w, r) {
		return
	}
	g.mu.Lock()
	rows := slices.Clone(g.log)
	g.mu.Unlock()
	slices.Reverse(rows)
	if err := json.NewEncoder(w).Encode(rows); err != nil {
		g.t.Errorf("encode the delivery log: %v", err)
	}
}

func (g *fakeGitHub) attempt(w http.ResponseWriter, r *http.Request) {
	if !g.verifyAppJWT(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	g.mu.Lock()
	g.requests = append(g.requests, id)
	body, found := g.bodies[id]
	var original hookDelivery
	for _, row := range g.log {
		if row.ID == id {
			original = row
		}
	}
	g.mu.Unlock()
	if !found {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	g.send(original.GUID, original.Event, *original.Action, body, true)
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write([]byte("{}"))
}

func (g *fakeGitHub) verifyAppJWT(w http.ResponseWriter, r *http.Request) bool {
	refuse := func(format string, args ...any) bool {
		g.t.Errorf("%s %s: "+format, append([]any{r.Method, r.URL.Path}, args...)...)
		http.Error(w, `{"message":"A JSON web token could not be decoded"}`, http.StatusUnauthorized)
		return false
	}
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(raw, ".")
	if !ok || len(parts) != 3 {
		return refuse("Authorization %q is no App JWT", r.Header.Get("Authorization"))
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return refuse("decode the JWT signature: %v", err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(g.publicKey, crypto.SHA256, digest[:], signature); err != nil {
		return refuse("the JWT does not verify against the App's key: %v", err)
	}
	encoded, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return refuse("decode the JWT claims: %v", err)
	}
	var claims struct {
		Iss string `json:"iss"`
		Exp int64  `json:"exp"`
	}
	if err := json.Unmarshal(encoded, &claims); err != nil {
		return refuse("parse the JWT claims: %v", err)
	}
	if now := time.Now().Unix(); claims.Iss != g.clientID || claims.Exp <= now || claims.Exp > now+10*60 {
		return refuse("JWT iss %q exp %d, want %q and an expiry within ten minutes", claims.Iss, claims.Exp, g.clientID)
	}
	return true
}
