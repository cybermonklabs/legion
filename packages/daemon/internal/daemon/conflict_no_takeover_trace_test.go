//go:build e2e

// The trace of one run of scripts/e2e/conflict-no-takeover.sh, which the stall-notice model's
// trace check reads (TestStallNoticeCapturedTraceAgreesWithTheModel in internal/workflow): the
// seed, what the driver drove, every answer the GitHub stand-in gave, every publish the Envoy
// stand-in took or refused,
// and every line the daemon logged, in the order they happened. Each comes from this one process,
// stamped by its own clock as it happened, so the merge by time is the order of the run. The run
// writes it as JSON lines to trace.jsonl beside the daemon's log in the evidence directory, and
// nowhere when LEGION_E2E_DAEMON_LOG names no file. It is written when the test ends, a failed run
// included.
package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// conflictTrace is the events the driver and the two stand-ins add, each with the moment it
// happened. The daemon's lines are conflictLive's logged, merged in when the trace is written.
type conflictTrace struct {
	mu     sync.Mutex
	events []conflictTraceEvent
}

type conflictTraceEvent struct {
	at     time.Time
	fields map[string]any
}

// add keeps one event of source, stamped now.
func (c *conflictTrace) add(source string, fields map[string]any) {
	at := time.Now()
	fields["source"] = source
	c.mu.Lock()
	c.events = append(c.events, conflictTraceEvent{at: at, fields: fields})
	c.mu.Unlock()
}

// traceSeed keeps what seed recorded and what GitHub answers before anything is driven: each
// issue's phase, pull request, head, base and the base's rules, whether GitHub answers the head
// conflicting, the role topic of each of the issue's roles, the claims seed left mid-launch, which
// the boot launches again, and the role topics a session holds with no claim.
func (r *conflictNoTakeoverLive) traceSeed() {
	issue := func(key string, number int, p phase.Phase, head, base string, strict, conflicting bool, launching claim.Role) map[string]any {
		topics := map[string]string{}
		for _, role := range claim.Roles {
			topics[string(role)] = r.roleTopic(key, role)
		}
		return map[string]any{"key": key, "pullRequest": number, "phase": string(p), "head": head, "base": base,
			"required": []string{conflictRequiredCheck}, "strict": strict, "conflicting": conflicting, "roleTopics": topics,
			"launching": []string{string(launching)}}
	}
	r.trace.add("seed", map[string]any{
		"issues": []map[string]any{
			issue(r.key, r.number, phase.Implementing, conflictTestedHead, conflictBase, true, false, claim.RoleImplementer),
		},
		"heldWithoutClaim": []string{r.roleTopic(r.key, claim.RoleArchitect)},
	})
}

// traceDrive keeps one thing the driver drove that no stand-in sees: GitHub's answer changing, or
// a push onto a base published on the stream.
func (r *conflictNoTakeoverLive) traceDrive(event string, fields map[string]any) {
	fields["event"] = event
	r.trace.add("driver", fields)
}

// tracedStep runs one of the proof's steps (liveProof.step), with its start in the trace.
func (r *conflictNoTakeoverLive) tracedStep(name string, body func()) {
	r.traceDrive("step", map[string]any{"name": name})
	r.step(name, body)
}

// traceGitHub puts the trace in front of the GitHub stand-in serveGitHub started: the daemon reads
// GitHub at a server of its own whose handler is the stand-in's, and each answer is kept as it is
// written.
func (r *conflictNoTakeoverLive) traceGitHub() {
	g := r.github
	g.url = githubtest.Server(r.t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		kept := &keptResponse{ResponseWriter: w, status: http.StatusOK}
		g.ServeHTTP(kept, req)
		r.trace.add("github", githubTraceFields(req, kept))
	}})
}

// traceEnvoy puts the trace in front of the Envoy listener stand-in, before the daemon boots and
// reads the listener's address from the configuration: each publish is kept with the status the
// stand-in answered, 200 for one it took.
func (r *conflictNoTakeoverLive) traceEnvoy() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
			r.notices.ServeHTTP(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			r.t.Errorf("read a publish to the Envoy stand-in: %v", err)
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		kept := &keptResponse{ResponseWriter: w, status: http.StatusOK}
		r.notices.ServeHTTP(kept, req)
		var published listenerPublish
		_ = json.Unmarshal(body, &published)
		r.trace.add("envoy", map[string]any{"topic": published.Topic, "message": published.Message, "payload": published.Payload,
			"status": kept.status})
	}))
	r.t.Cleanup(server.Close)
	r.cfg.EnvoyURL = server.URL
}

// keptResponse is an answer as it is written: its status and its body.
type keptResponse struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (k *keptResponse) WriteHeader(status int) {
	k.status = status
	k.ResponseWriter.WriteHeader(status)
}

func (k *keptResponse) Write(b []byte) (int, error) {
	k.body.Write(b)
	return k.ResponseWriter.Write(b)
}

// tracePullPath is a REST read of one pull request by number, GET /repos/{owner}/{repo}/pulls/{n}.
var tracePullPath = regexp.MustCompile(`^/repos/[^/]+/[^/]+/pulls/\d+$`)

// githubTraceFields is one request the stand-in answered: its method, path and status, and, for a
// read of a pull request's merge state (the REST read of one, or the GraphQL batch of a base), each
// pull request it answered for, at the head it named, with `mergeable` as GraphQL spells it and
// UNKNOWN for null.
func githubTraceFields(req *http.Request, kept *keptResponse) map[string]any {
	fields := map[string]any{"method": req.Method, "path": req.URL.Path, "status": kept.status}
	var answers []map[string]any
	switch {
	case req.Method == http.MethodGet && tracePullPath.MatchString(req.URL.Path):
		var pull struct {
			Number    int   `json:"number"`
			Mergeable *bool `json:"mergeable"`
			Head      struct {
				SHA string `json:"sha"`
			} `json:"head"`
		}
		if json.Unmarshal(kept.body.Bytes(), &pull) == nil && pull.Number != 0 {
			mergeable := "UNKNOWN"
			if pull.Mergeable != nil {
				mergeable = map[bool]string{true: "MERGEABLE", false: "CONFLICTING"}[*pull.Mergeable]
			}
			answers = append(answers, map[string]any{"number": pull.Number, "head": pull.Head.SHA, "mergeable": mergeable})
		}
		fields["read"] = "pull"
	case req.Method == http.MethodPost && req.URL.Path == "/graphql":
		var batch struct {
			Data struct {
				Repository map[string]*struct {
					Number     int     `json:"number"`
					HeadRefOid string  `json:"headRefOid"`
					Mergeable  *string `json:"mergeable"`
				} `json:"repository"`
			} `json:"data"`
		}
		if json.Unmarshal(kept.body.Bytes(), &batch) == nil {
			for _, node := range batch.Data.Repository {
				if node == nil || node.Number == 0 {
					continue
				}
				mergeable := "UNKNOWN"
				if node.Mergeable != nil && *node.Mergeable != "UNKNOWN" {
					mergeable = *node.Mergeable
				}
				answers = append(answers, map[string]any{"number": node.Number, "head": node.HeadRefOid, "mergeable": mergeable})
			}
		}
		slices.SortFunc(answers, func(a, b map[string]any) int { return a["number"].(int) - b["number"].(int) })
		fields["read"] = "batch"
	}
	if answers != nil {
		fields["answers"] = answers
	}
	return fields
}

// writeTrace writes the trace to trace.jsonl beside the daemon's log: the driver's and the
// stand-ins' events and the daemon's lines, merged by the moment each happened, each numbered.
func (r *conflictNoTakeoverLive) writeTrace() {
	logPath := os.Getenv(liveDaemonLogEnv)
	if logPath == "" {
		return
	}
	r.trace.mu.Lock()
	events := slices.Clone(r.trace.events)
	r.trace.mu.Unlock()
	if r.logged != nil {
		r.logged.mu.Lock()
		for _, kept := range r.logged.records {
			events = append(events, conflictTraceEvent{at: kept.at, fields: map[string]any{"source": "daemon", "msg": kept.Message, "attrs": kept.Attrs}})
		}
		r.logged.mu.Unlock()
	}
	slices.SortStableFunc(events, func(a, b conflictTraceEvent) int { return a.at.Compare(b.at) })
	var out bytes.Buffer
	for seq, event := range events {
		event.fields["seq"] = seq + 1
		event.fields["at"] = event.at.UTC().Format(time.RFC3339Nano)
		line, err := json.Marshal(event.fields)
		if err != nil {
			r.t.Errorf("encode trace event %d: %v", seq+1, err)
			return
		}
		out.Write(line)
		out.WriteByte('\n')
	}
	path := filepath.Join(filepath.Dir(logPath), "trace.jsonl")
	if err := os.WriteFile(path, out.Bytes(), 0o600); err != nil {
		r.t.Errorf("write the run's trace %s: %v", path, err)
		return
	}
	r.note("wrote the run's trace for the stall-notice model's trace check: %s (%d events)", path, len(events))
}
