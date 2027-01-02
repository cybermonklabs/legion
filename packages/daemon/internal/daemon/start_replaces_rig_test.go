//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	startReplacesPoll         = 500 * time.Millisecond
	startReplacesSetupBound   = 8 * time.Minute
	startReplacesStamp        = "15:04:05.000"
	startReplacesWaitLine     = "supervise: this start waits for its pod's update round; trying it again every minute, charging nothing"
	startReplacesTaskWaitLine = "could not reconcile a task issue"
)

type startReplacesRig struct {
	t         *testing.T
	ctx       context.Context
	name      string
	work      string
	cfg       config.Config
	project   string
	sessions  string
	st        *store.Store
	control   *startReplacesControl
	listener  *startReplacesListener
	board     *startReplacesBoard
	github    *startReplacesGitHub
	githubURL string
	log       *syncBuffer
	logger    *slog.Logger
	client    *http.Client
	kube      kubernetes.Interface
	namespace string
	overrides func() overrides
	d         *daemon
	started   time.Time

	account          string
	nextAccount      string
	runtimeClass     string
	configure        func(account string, plugins bool)
	lowerContract    func(issue string, pod startReplacesPod, contract int)
	recordedContract func(issue string, pod startReplacesPod) int
	hideDrift        func(bool)
	whileItWaits     func() time.Time

	mu        sync.Mutex
	boots     []time.Time
	contracts map[string]int
	pods      []*startReplacesPod
	podFaults []string
	rows      []*startReplacesRow
}

type startReplacesPod struct {
	Issue        string     `json:"issue"`
	Name         string     `json:"name"`
	UID          string     `json:"uid"`
	Account      string     `json:"account"`
	RuntimeClass string     `json:"runtimeClass"`
	Contract     string     `json:"contract"`
	First        time.Time  `json:"firstSeen"`
	Last         time.Time  `json:"lastSeen"`
	Deleted      *time.Time `json:"deletedAt"`
	Gone         *time.Time `json:"goneAt"`
}

func (p startReplacesPod) ended() (time.Time, bool) {
	switch {
	case p.Deleted != nil:
		return *p.Deleted, true
	case p.Gone != nil:
		return *p.Gone, true
	}
	return time.Time{}, false
}

func (p startReplacesPod) String() string {
	life := "last seen " + startReplacesClock(p.Last)
	if at, ended := p.ended(); ended {
		life = "ended " + startReplacesClock(at)
	}
	return fmt.Sprintf("%s (first seen %s, %s)", p.UID, startReplacesClock(p.First), life)
}

type startReplacesAssertion struct {
	Name     string    `json:"name"`
	OK       bool      `json:"ok"`
	Expected string    `json:"expected"`
	Observed string    `json:"observed"`
	At       time.Time `json:"at"`
}

type startReplacesRow struct {
	Name       string                   `json:"name"`
	What       string                   `json:"what"`
	Issue      string                   `json:"issue"`
	Began      time.Time                `json:"began"`
	Marks      map[string]time.Time     `json:"marks"`
	Notes      map[string]string        `json:"notes"`
	Assertions []startReplacesAssertion `json:"assertions"`
	SetupFault string                   `json:"setupFault"`
	Pods       []startReplacesPod       `json:"pods"`

	rig *startReplacesRig
}

type startReplacesBroken string

func startReplacesClock(at time.Time) string {
	if at.IsZero() {
		return "never"
	}
	return at.UTC().Format(startReplacesStamp)
}

func (r *startReplacesRig) row(name, issue, what string) *startReplacesRow {
	row := &startReplacesRow{Name: name, What: what, Issue: issue, Began: time.Now().UTC(), Marks: map[string]time.Time{}, Notes: map[string]string{}, rig: r}
	r.mu.Lock()
	r.rows = append(r.rows, row)
	r.mu.Unlock()
	fmt.Printf("== %s: %s\n", name, what)
	return row
}

func (w *startReplacesRow) judge(name string, ok bool, expected, observed string) bool {
	w.rig.mu.Lock()
	w.Assertions = append(w.Assertions, startReplacesAssertion{Name: name, OK: ok, Expected: expected, Observed: observed, At: time.Now().UTC()})
	w.rig.mu.Unlock()
	if ok {
		fmt.Printf("ok %s/%s\n", w.Name, name)
	} else {
		fmt.Printf("FAIL %s/%s: expected %s; observed %s\n", w.Name, name, expected, observed)
	}
	return ok
}

func (w *startReplacesRow) mark(name string, at time.Time) time.Time {
	w.rig.mu.Lock()
	w.Marks[name] = at.UTC()
	w.rig.mu.Unlock()
	return at
}

func (w *startReplacesRow) note(name, value string) {
	w.rig.mu.Lock()
	w.Notes[name] = value
	w.rig.mu.Unlock()
}

func startReplacesBreak(format string, args ...any) {
	panic(startReplacesBroken(fmt.Sprintf(format, args...)))
}

func (r *startReplacesRig) script(rows []*startReplacesRow, body func()) {
	ended := false
	defer func() {
		fault := recover()
		if ended {
			return
		}
		text := "a test helper ended the row's goroutine; its message is in the test's log"
		switch broken := fault.(type) {
		case startReplacesBroken:
			text = string(broken)
		case nil:
		default:
			text = fmt.Sprintf("panic: %v", broken)
		}
		for _, row := range rows {
			r.mu.Lock()
			row.SetupFault = text
			r.mu.Unlock()
			fmt.Printf("SETUP-FAIL %s: %s\n", row.Name, text)
		}
	}()
	body()
	ended = true
}

func (r *startReplacesRig) until(deadline time.Time, holds func() bool) bool {
	for {
		if holds() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		select {
		case <-r.ctx.Done():
			return false
		case <-time.After(startReplacesPoll):
		}
	}
}

func (r *startReplacesRig) sleepUntil(at time.Time) {
	r.until(at, func() bool { return false })
}

func (r *startReplacesRig) listen(host string) net.Listener {
	r.t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		r.t.Fatalf("listen on %s: %v", host, err)
	}
	return listener
}

func (r *startReplacesRig) serve(host string, handler http.Handler) string {
	r.t.Helper()
	listener := r.listen(host)
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = server.Serve(listener) }()
	r.t.Cleanup(func() { _ = server.Close() })
	return "http://" + listener.Addr().String()
}

func (r *startReplacesRig) token(issue string, agent claim.Agent) claim.Token {
	token, err := claim.AgentToken(r.project, issue, agent)
	if err != nil {
		startReplacesBreak("name the claim of %s on %s: %v", agent, issue, err)
	}
	return token
}

func (r *startReplacesRig) seed(issue string, at phase.Phase, roles ...claim.Role) {
	r.t.Helper()
	r.board.giveIssue(issue)
	claims := make([]supervise.Claim, 0, len(roles))
	for _, role := range roles {
		token, err := claim.NewToken(r.project, issue, role)
		if err != nil {
			r.t.Fatal(err)
		}
		claims = append(claims, supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue, Role: role, State: supervise.StateLaunching,
			Generation: 1, ServingGeneration: 1, BootTokenHash: supervise.HashBootToken("interrupted-" + string(token))})
		writePrompt(r.t, r.cfg, token)
	}
	seedWorkflowTreeIn(r.t, r.st, r.project, record.Issue{Key: issue, Project: r.cfg.Project, Repo: startReplacesRepository.String(),
		GitHubRepo: startReplacesRepository.String(), DefaultBranch: startReplacesRepositoryBranch, Tree: issue, Title: issue, Phase: at, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 1, HandedOver: true, Rank: "U"}, claims...)
}

func (r *startReplacesRig) boot() {
	r.t.Helper()
	r.mu.Lock()
	r.boots = append(r.boots, time.Now().UTC())
	r.mu.Unlock()
	r.d = startDaemonLoggingFor(r.t, r.t, r.cfg, r.overrides(), r.logger)
}

func (r *startReplacesRig) post(path string, body any, bearer string) (int, string, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return 0, "", err
	}
	ctx, cancel := context.WithTimeout(r.ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.d.base+path, bytes.NewReader(encoded))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := r.client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	return response.StatusCode, strings.TrimSpace(string(answer)), err
}

func (r *startReplacesRig) grant(request api.GrantRequest, bearer string) string {
	status, answer, err := r.post("/legion/v1/grants", request, bearer)
	var granted api.GrantResponse
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(answer), &granted) != nil || granted.GrantID == "" {
		startReplacesBreak("a grant for %q: %d %s %v", request.Issue, status, answer, err)
	}
	return granted.GrantID
}

func (r *startReplacesRig) architectGrant(issue string) string {
	architect, ok := r.control.agent(r.token(issue, claim.Agent(claim.RoleArchitect)))
	if !ok {
		startReplacesBreak("the architect of %s has registered no session", issue)
	}
	return r.grant(api.GrantRequest{SessionID: architect.Session, Secret: architect.Secret, Tree: architect.Tree, Issue: issue}, "")
}

func (r *startReplacesRig) registerPlan(issue string, tasks []startReplacesTask) string {
	id, version := r.board.givePlan(issue, tasks)
	status, answer, err := r.post("/legion/v1/plans/register", api.PlanRegisterRequest{GrantID: r.architectGrant(issue), Issue: issue, ArtifactID: id, Version: version}, "")
	if err != nil || status != http.StatusOK {
		startReplacesBreak("register_plan of version %d of %s: %d %s %v", version, issue, status, answer, err)
	}
	return answer
}

func (r *startReplacesRig) openGate(issue string) {
	status, answer, err := r.post("/legion/v1/gates/register", map[string]any{"grantId": r.architectGrant(issue), "issue": issue,
		"artifactId": startReplacesID("spec of " + issue), "version": 1}, "")
	if err != nil || status != http.StatusOK {
		startReplacesBreak("register_gate of %s: %d %s %v", issue, status, answer, err)
	}
}

func (r *startReplacesRig) stored(token claim.Token) (supervise.Claim, bool) {
	reading, cancel := context.WithTimeout(r.ctx, 20*time.Second)
	defer cancel()
	held, found, err := r.st.ReadClaim(reading, token)
	return held, err == nil && found
}

func (r *startReplacesRig) group(issue string) ([]supervise.Claim, error) {
	reading, cancel := context.WithTimeout(r.ctx, 20*time.Second)
	defer cancel()
	return r.st.IssueClaims(reading, r.project, issue)
}

func startReplacesPodOf(c supervise.Claim) string {
	if c.Locator == nil || c.Locator.Sandbox == nil {
		return ""
	}
	return c.Locator.Sandbox.PodUID
}

func (r *startReplacesRig) awaitAgent(token claim.Token, above uint64, deadline time.Time) (startReplacesLaunch, supervise.Claim, bool) {
	var agent startReplacesLaunch
	var held supervise.Claim
	ready := r.until(deadline, func() bool {
		var registered, found bool
		agent, registered = r.control.agent(token)
		held, found = r.stored(token)
		return registered && found && agent.Generation > above && held.Generation == agent.Generation && held.Session == agent.Session &&
			supervise.SaidReady(held.State) && held.Locator != nil
	})
	return agent, held, ready
}

func (r *startReplacesRig) agentIn(issue string, name claim.Agent, bound time.Duration) (startReplacesLaunch, supervise.Claim) {
	agent, held, ready := r.awaitAgent(r.token(issue, name), 0, time.Now().Add(bound))
	if !ready {
		startReplacesBreak("the %s of %s was not ready within %s: registered %+v; stored state %q, last start failure %q", name, issue, bound,
			agent, held.State, held.LastStartFailure)
	}
	return agent, held
}

func (r *startReplacesRig) awaitIdle(token claim.Token, bound time.Duration) {
	var held supervise.Claim
	if !r.until(time.Now().Add(bound), func() bool {
		_, open := r.control.openTurn(token)
		held, _ = r.stored(token)
		return !open && supervise.SaidReady(held.State) && held.State != supervise.StateWorking
	}) {
		startReplacesBreak("%s was not idle within %s: its state is %q", token, bound, held.State)
	}
}

func (r *startReplacesRig) recordOutbox() {
	r.t.Helper()
	recordOutboxWrites(r.t, r.st.Pool())
	if _, err := r.st.Pool().Exec(r.ctx, `alter table outbox_written add column captured_at timestamptz not null default clock_timestamp()`); err != nil {
		r.t.Fatalf("date the outbox record: %v", err)
	}
}

type startReplacesRefusal struct {
	At   time.Time
	Text string
}

func (r *startReplacesRig) podWait(token claim.Token, uid string) startReplacesRefusal {
	for line := range strings.SplitSeq(r.log.String(), "\n") {
		if !strings.Contains(line, startReplacesWaitLine) && !strings.Contains(line, startReplacesTaskWaitLine) {
			continue
		}
		var entry struct {
			Time              time.Time
			Msg, Claim, Error string
		}
		if json.Unmarshal([]byte(line), &entry) != nil || !strings.Contains(entry.Error, uid) {
			continue
		}
		if entry.Msg == startReplacesWaitLine && entry.Claim == string(token) ||
			entry.Msg == startReplacesTaskWaitLine && strings.Contains(entry.Error, "launch "+string(token)+": ") && strings.Contains(entry.Error, runtime.ErrAwaitingPodRound.Error()) {
			return startReplacesRefusal{At: entry.Time.UTC(), Text: entry.Error}
		}
	}
	return startReplacesRefusal{}
}

func (r *startReplacesRig) asksWritten(issue string, since time.Time) (int, error) {
	reading, cancel := context.WithTimeout(r.ctx, 20*time.Second)
	defer cancel()
	var asks int
	err := r.st.Pool().QueryRow(reading, `select count(*) from outbox_written where issue = $1 and kind = $2 and captured_at >= $3`,
		issue, string(record.OutboxKindUpdateAsk), since).Scan(&asks)
	return asks, err
}

func startReplacesIssueOf(pod *corev1.Pod) string {
	return strings.ToUpper(pod.Labels["legion.dev/issue"])
}

func (r *startReplacesRig) readPods() error {
	reading, cancel := context.WithTimeout(r.ctx, 20*time.Second)
	defer cancel()
	listed, err := r.kube.CoreV1().Pods(r.namespace).List(reading, metav1.ListOptions{LabelSelector: "legion.dev/project=" + r.project})
	at := time.Now().UTC()
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.podFaults = append(r.podFaults, startReplacesClock(at)+" "+err.Error())
		return err
	}
	seen := map[string]bool{}
	for i := range listed.Items {
		pod := &listed.Items[i]
		issue := startReplacesIssueOf(pod)
		if issue == "" {
			continue
		}
		seen[string(pod.UID)] = true
		index := slices.IndexFunc(r.pods, func(held *startReplacesPod) bool { return held.UID == string(pod.UID) })
		if index < 0 {
			held := &startReplacesPod{Issue: issue, Name: pod.Name, UID: string(pod.UID), Account: pod.Spec.ServiceAccountName, First: at,
				Contract: pod.Annotations["legion.dev/daemon-api-version"]}
			if pod.Spec.RuntimeClassName != nil {
				held.RuntimeClass = *pod.Spec.RuntimeClassName
			}
			r.pods, index = append(r.pods, held), len(r.pods)
		}
		held := r.pods[index]
		held.Last = at
		if pod.DeletionTimestamp != nil && held.Deleted == nil {
			asked := pod.DeletionTimestamp.Time
			if grace := pod.DeletionGracePeriodSeconds; grace != nil {
				asked = asked.Add(-time.Duration(*grace) * time.Second)
			}
			asked = asked.UTC()
			held.Deleted = &asked
		}
	}
	for _, held := range r.pods {
		if held.Gone == nil && !seen[held.UID] {
			held.Gone = &at
		}
	}
	return nil
}

func (r *startReplacesRig) watchPods() {
	if err := r.readPods(); err != nil {
		r.t.Fatalf("list the pods of %s in %s: %v", r.project, r.namespace, err)
	}
	go func() {
		ticks := time.NewTicker(time.Second)
		defer ticks.Stop()
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-ticks.C:
				_ = r.readPods()
			}
		}
	}()
}

func (r *startReplacesRig) podsOf(issue string) []startReplacesPod {
	r.mu.Lock()
	defer r.mu.Unlock()
	var pods []startReplacesPod
	for _, pod := range r.pods {
		if pod.Issue == issue {
			pods = append(pods, *pod)
		}
	}
	return pods
}

func (r *startReplacesRig) podsShown(issue string) string {
	var shown []string
	for _, pod := range r.podsOf(issue) {
		shown = append(shown, pod.String())
	}
	if len(shown) == 0 {
		return "no pod"
	}
	return strings.Join(shown, ", then ")
}

func (r *startReplacesRig) livePod(issue string) startReplacesPod {
	if err := r.readPods(); err != nil {
		startReplacesBreak("list the pods of %s: %v", issue, err)
	}
	pods := slices.DeleteFunc(r.podsOf(issue), func(pod startReplacesPod) bool { _, ended := pod.ended(); return ended })
	if len(pods) != 1 {
		startReplacesBreak("the API server holds %d live pods of %s, want one: %s", len(pods), issue, r.podsShown(issue))
	}
	return pods[0]
}

func (r *startReplacesRig) pod(issue, uid string) startReplacesPod {
	for _, pod := range r.podsOf(issue) {
		if pod.UID == uid {
			return pod
		}
	}
	startReplacesBreak("the API server never showed the pod %s of %s: %s", uid, issue, r.podsShown(issue))
	return startReplacesPod{}
}

func (r *startReplacesRig) staysUntil(issue, uid string, at time.Time) bool {
	r.until(at.Add(time.Minute), func() bool {
		pod := r.pod(issue, uid)
		_, ended := pod.ended()
		return ended || !pod.Last.Before(at)
	})
	pod := r.pod(issue, uid)
	end, ended := pod.ended()
	return !pod.Last.Before(at) && (!ended || end.After(at))
}

func (r *startReplacesRig) replacedBy(issue, uid string, deadline time.Time) (end time.Time, next startReplacesPod, replaced bool) {
	replaced = r.until(deadline, func() bool {
		at, ended := r.pod(issue, uid).ended()
		if !ended {
			return false
		}
		end = at
		for _, pod := range r.podsOf(issue) {
			if pod.UID != uid && !pod.First.Before(at) {
				next = pod
				return true
			}
		}
		return false
	})
	return end, next, replaced
}

func (r *startReplacesRig) roundsOf(issue string) (map[claim.Token]string, error) {
	claims, err := r.group(issue)
	if err != nil {
		return nil, err
	}
	rounds := map[claim.Token]string{}
	for _, c := range claims {
		if c.UpdateRound != "" {
			rounds[c.Token] = c.UpdateRound
		}
	}
	return rounds, nil
}

func (r *startReplacesRig) toldOfRound(issue, uid string, since time.Time) ([]string, error) {
	names := func(text string) bool {
		return strings.Contains(text, uid) || strings.Contains(text, "ready_for_update") || strings.Contains(text, "update round")
	}
	var told []string
	claims, err := r.group(issue)
	if err != nil {
		return nil, err
	}
	if len(claims) == 0 {
		return nil, fmt.Errorf("the store holds no claim of %s", issue)
	}
	for _, c := range claims {
		for _, prompt := range r.control.promptsOf(c.Token, 0, "") {
			if prompt.At.After(since) && names(prompt.Text) {
				told = append(told, fmt.Sprintf("a prompt to %s at %s", c.Token, startReplacesClock(prompt.At)))
			}
		}
		for _, publication := range r.listener.published() {
			if publication.At.After(since) && strings.HasSuffix(publication.Topic, string(c.Token)) && names(publication.Message+publication.Payload) {
				told = append(told, fmt.Sprintf("a message to %s at %s", c.Token, startReplacesClock(publication.At)))
			}
		}
	}
	return told, nil
}

func (r *startReplacesRig) observations() map[string]any {
	r.mu.Lock()
	rows := slices.Clone(r.rows)
	boots, faults := slices.Clone(r.boots), slices.Clone(r.podFaults)
	r.mu.Unlock()
	shown := make([]startReplacesRow, 0, len(rows))
	for _, row := range rows {
		pods := r.podsOf(row.Issue)
		r.mu.Lock()
		row.Pods = pods
		shown = append(shown, *row)
		r.mu.Unlock()
	}
	r.mu.Lock()
	pods := slices.Clone(r.pods)
	r.mu.Unlock()
	return map[string]any{"schema": 1, "case": r.name, "arm": os.Getenv("LEGION_E2E_ARM"), "revision": os.Getenv("LEGION_E2E_REVISION"),
		"image": os.Getenv("LEGION_E2E_IMAGE"), "daemonApiVersion": api.DaemonAPIVersion(), "daemonApiFloor": api.DaemonAPIFloor(),
		"started": r.started, "ended": time.Now().UTC(), "daemonBoots": boots, "rows": shown, "pods": pods, "podReadFaults": faults,
		"agents": r.control.observed(), "publications": r.listener.published(), "dispatchNotServed": r.board.unserved(), "gitHubNotServed": r.github.unserved()}
}

func (r *startReplacesRig) finish() {
	r.t.Helper()
	body, err := json.MarshalIndent(r.observations(), "", "  ")
	if err != nil {
		r.t.Fatal(err)
	}
	for name, content := range map[string][]byte{"observations.json": body, "daemon.jsonl": []byte(r.log.String())} {
		if err := os.WriteFile(filepath.Join(r.work, name), content, 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	complete := true
	for _, row := range r.rows {
		if row.SetupFault != "" {
			complete = false
			r.t.Errorf("SETUP-FAIL %s: %s", row.Name, row.SetupFault)
		}
		for _, assertion := range row.Assertions {
			if !assertion.OK {
				r.t.Errorf("%s/%s: expected %s; observed %s", row.Name, assertion.Name, assertion.Expected, assertion.Observed)
			}
		}
	}
	if complete {
		fmt.Println("OBSERVATIONS-COMPLETE")
	}
}
