//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	copiesMachine         = "form-copies-shared"
	copiesAtListener      = "form-copies-listener"
	copiesAtDispatch      = "form-copies-dispatch"
	copiesDispatchSubject = "system:serviceaccount:form-copies:dispatch"
	copiesSessionSubject  = "system:serviceaccount:form-copies:session"
	copiesListenerSubject = "system:serviceaccount:form-copies:listener"
	copiesSenderSession   = "ses_form_copies_sender"
	copiesMarker          = "form-copies-marker "
	copiesTail            = "form-copies-tail "
	copiesListenerAckWait = "main.sessionAckWaitBuild=5s"
	copiesShortKeep       = 15 * time.Second
	withTheLine           = " with the line"
)

type dispatchFront struct {
	server *httptest.Server
	mu     sync.Mutex
	target *url.URL
	hold   chan struct{}
	held   chan struct{}
}

func startDispatchFront(t *testing.T) *dispatchFront {
	t.Helper()
	front := &dispatchFront{}
	front.server = httptest.NewServer(http.HandlerFunc(front.serve))
	t.Cleanup(front.server.Close)
	return front
}

func (f *dispatchFront) pointAt(process *dispatchProcess) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.target = &url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", process.port)}
}

func (f *dispatchFront) holdReports() (held <-chan struct{}, release func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	hold := make(chan struct{})
	f.hold, f.held = hold, make(chan struct{}, 16)
	return f.held, sync.OnceFunc(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.hold = nil
		close(hold)
	})
}

func (f *dispatchFront) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	target, hold, held := f.target, f.hold, f.held
	f.mu.Unlock()
	if hold != nil {
		select {
		case held <- struct{}{}:
		default:
		}
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	if target == nil {
		http.Error(w, "Dispatch has not started", http.StatusServiceUnavailable)
		return
	}
	httputil.NewSingleHostReverseProxy(target).ServeHTTP(w, r)
}

type copiesRig struct {
	database *store.Store
	natsURL  string
	conn     *natsgo.Conn
	js       natsgo.JetStreamContext
	outbox   *testnats.Proxy
	issuer   *oidctest.Issuer
	key      *oidctest.Key
	front    *listenerFront
	reports  *dispatchFront
	binary   string
	listener *listenertest.Listener
	dispatch *dispatchProcess
	bearer   string
	bearerAt string
	moved    []string
	older    *olderHost
}

func (r *copiesRig) identity(t *testing.T, subject, audience string) string {
	t.Helper()
	return r.issuer.Mint(t, r.key, r.issuer.Claims(subject, audience))
}

func (r *copiesRig) listenerEnv(t *testing.T) []string {
	t.Helper()
	return []string{
		"ENVOY_OIDC_ISSUER=" + r.issuer.URL(),
		"ENVOY_OIDC_AUDIENCE=" + copiesAtListener,
		"ENVOY_DISPATCH_PRINCIPAL=" + copiesDispatchSubject,
		"ENVOY_DISPATCH_URL=" + r.reports.server.URL,
		"ENVOY_DISPATCH_ACCOUNT_TOKEN_FILE=" + writeFile(t, "listener-at-dispatch", r.identity(t, copiesListenerSubject, copiesAtDispatch)),
	}
}

func (r *copiesRig) startListener(t *testing.T, natsURL, machine string) *listenertest.Listener {
	t.Helper()
	listener := listenertest.Start(t, listenertest.Options{
		Binary: r.binary, NATSURL: natsURL, MachineID: machine, Env: r.listenerEnv(t),
	})
	awaitCopiesListener(t, listener)
	return listener
}

func awaitCopiesListener(t *testing.T, listener *listenertest.Listener) {
	t.Helper()
	testwait.Until(t, "the listener to answer /healthz 200", func() (string, bool) {
		select {
		case <-listener.Exited:
			t.Fatalf("the listener exited during its start:\n%s", listener.Output.String())
		default:
		}
		response, err := dispatchTestClient.Get(listener.URL + "/healthz")
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return fmt.Sprintf("%d %s", response.StatusCode, body), response.StatusCode == http.StatusOK
	})
}

func newCopiesRig(t *testing.T, build ...string) *copiesRig {
	t.Helper()
	rig := newCopiesServers(t, build...)
	rig.letsACasePutOffASend(t)
	rig.serves(rig.startDispatch(t, rig.outbox.URL()))
	return rig
}

func (r *copiesRig) letsACasePutOffASend(t *testing.T) {
	t.Helper()
	r.exec(t, "let a case put off a send", `
		create table form_copies_put_off (post_id uuid not null, attempt int not null);
		create function form_copies_put_off() returns trigger language plpgsql as $$
		begin
			if new.state = 'pending' and exists (
				select 1 from form_copies_put_off held where held.post_id = new.post_id and held.attempt = new.attempt
			) then
				new.next_attempt_at := now() + interval '1 hour';
			end if;
			return new;
		end $$;
		create trigger form_copies_put_off before insert or update on delivery_intents
			for each row execute function form_copies_put_off();
		create function form_copies_put_off_event() returns trigger language plpgsql as $$
		begin
			if exists (select 1 from form_copies_put_off held where held.post_id::text = new.payload ->> 'id' and held.attempt = 0) then
				new.next_attempt_at := now() + interval '1 hour';
			end if;
			return new;
		end $$;
		create trigger form_copies_put_off_event before update on events
			for each row when (new.published_at is null) execute function form_copies_put_off_event();
	`)
}

func (r *copiesRig) serves(process *dispatchProcess) {
	r.dispatch = process
	r.reports.pointAt(process)
}

func newCopiesServers(t *testing.T, build ...string) *copiesRig {
	t.Helper()
	_, natsURL := multiprocessNATS(t)
	return copiesServersOn(t, storetest.Open(t), natsURL, build...)
}

func copiesServersOn(t *testing.T, database *store.Store, natsURL string, build ...string) *copiesRig {
	t.Helper()
	conn := testnats.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	issuer := oidctest.New(t)
	rig := &copiesRig{
		database: database, natsURL: natsURL, conn: conn, js: js, outbox: testnats.StartProxy(t, natsURL),
		issuer: issuer, key: issuer.PublishKey(t, "form-copies"), reports: startDispatchFront(t),
		binary: listenertest.Binary(t, listenertest.Build{X: append([]string{copiesListenerAckWait}, build...)}),
	}
	rig.bearer = rig.identity(t, copiesSessionSubject, copiesAtListener)
	rig.bearerAt = writeFile(t, "session-at-listener", rig.bearer)
	rig.listener = rig.startListener(t, natsURL, copiesMachine)
	rig.front = startListenerFront(t, rig.listener.URL)
	if _, set := os.LookupEnv(olderHostVariable); set {
		rig.older = rig.startOlderHost(t)
	}
	rig.logPrograms(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the shared listener's output:\n%s", rig.listener.Output.String())
		}
	})
	return rig
}

func (r *copiesRig) logPrograms(t *testing.T) {
	t.Helper()
	programs := []string{r.binary}
	if r.older != nil {
		programs = append(programs, r.older.program)
	}
	for _, program := range programs {
		file, err := twoBuildDigests.open(program)
		if err != nil {
			t.Fatalf("measure %s: %v", program, err)
		}
		t.Logf("%s has sha256 %s", program, file.sha256)
	}
}

func (r *copiesRig) dispatchEnv(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"ENVOY_URL":                  r.front.server.URL,
		"ENVOY_ACCOUNT_TOKEN_FILE":   writeFile(t, "dispatch-at-listener", r.identity(t, copiesDispatchSubject, copiesAtListener)),
		"DISPATCH_OIDC_ISSUER":       r.issuer.URL(),
		"DISPATCH_OIDC_AUDIENCE":     copiesAtDispatch,
		"DISPATCH_LISTENER_ACCOUNTS": copiesMachine + "/" + copiesListenerSubject,
	}
}

func (r *copiesRig) startDispatch(t *testing.T, natsURL string) *dispatchProcess {
	t.Helper()
	process := startDispatchProcessWith(t, databaseURLOf(t, r.database), dispatchOptions{
		NATSURL: natsURL, SkipProvision: true, SigningKey: multiprocessSigningKey, Env: r.dispatchEnv(t),
	})
	process.waitHealthy(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	return process
}

func (r *copiesRig) migrate(t *testing.T) {
	t.Helper()
	storetest.InstallRelease1Mapping(t, r.database)
	storetest.ArmRelease1Mapping(t, r.database)
	if len(r.moved) > 0 {
		storetest.CarryRelease1Posts(t, r.database, r.moved...)
	}
}

func (r *copiesRig) atListener(t *testing.T, listener *listenertest.Listener, method, path string, body any) (int, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, listener.URL+path, strings.NewReader(jsonBody(t, body)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+r.bearer)
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s at the listener: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, answer
}

func (r *copiesRig) exec(t *testing.T, what, statement string, args ...any) int64 {
	t.Helper()
	tag, err := r.database.Pool.Exec(testwait.Context(t), statement, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return tag.RowsAffected()
}

func readCopiesRow[T any](t *testing.T, r *copiesRig, what, query string, args ...any) T {
	t.Helper()
	var read T
	if err := r.database.Pool.QueryRow(testwait.Context(t), query, args...).Scan(&read); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return read
}

type copiesCase struct {
	*copiesRig
	t              *testing.T
	keeper         *testing.T
	current        bool
	project, issue string
	names          map[string]string
	holders        map[string]*copiesSession
	versions       map[string][]string
	leftPending    int
	leftEvents     int
	s              *copiesSession
	post           string
	payload        string
	held           *sendRule
	release        func()
}

func (c *copiesCase) owner() *testing.T {
	if c.keeper != nil {
		return c.keeper
	}
	return c.t
}

func (r *copiesRig) newCase(t *testing.T, current bool) *copiesCase {
	t.Helper()
	project := uniqueProjectKey(t, "FC")
	r.dispatch.createProject(t, project, "Form copies")
	issue, _ := r.dispatch.createIssueIn(t, project, "Who reads this once?", "spec")
	return &copiesCase{
		copiesRig: r, t: t, current: current, project: project, issue: issue,
		names: map[string]string{}, holders: map[string]*copiesSession{}, versions: map[string][]string{},
	}
}

func (c *copiesCase) sessionID(label string) string {
	id := "ses_" + strings.ToLower(c.project+"_"+label)
	c.names["session:"+id] = label
	return id
}

func (c *copiesCase) to(label string) string { return "session:" + c.sessionID(label) }

func (c *copiesCase) issueRole(label string) string {
	role := legionclaim.RoleToken(strings.ToLower(c.project), c.issue, "role-"+strings.ToLower(label))
	c.names["role:"+role] = label
	return role
}

func (c *copiesCase) routeRole(label string) string {
	role := strings.ToLower(c.project + "-route-" + label)
	c.names["role:"+role] = label
	return role
}

func (c *copiesCase) person(method, path string, body any, status int) []byte {
	c.t.Helper()
	return c.dispatch.call(c.t, method, path, jsonBody(c.t, body), status)
}

func (c *copiesCase) asSession(session, method, path string, body map[string]any) httpAnswer {
	c.t.Helper()
	sent := maps.Clone(body)
	sent["actor"] = map[string]string{"kind": "session", "id": session}
	return c.dispatch.send(c.t, method, path, jsonBody(c.t, sent), http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
}

func (c *copiesCase) claims(s *copiesSession) {
	c.t.Helper()
	if answer := c.asSession(s.id, http.MethodPost, "/api/v1/issues/"+c.issue+"/claim", map[string]any{}); answer.status != http.StatusOK {
		c.t.Fatalf("the claim of %s by %s answered %s, want 200", c.issue, s.label, answer)
	}
}

func (c *copiesCase) routes(role string) {
	c.t.Helper()
	c.person(http.MethodPatch, "/api/v1/issues/"+c.issue, map[string]any{"route": "role:" + role}, http.StatusOK)
}

func (c *copiesCase) newText() string {
	return "Please read note " + strings.ReplaceAll(uuid.NewString(), "-", "") + " today."
}

func (c *copiesCase) createdPost(answer []byte) string {
	c.t.Helper()
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer, &created); err != nil || created.ID == "" {
		c.t.Fatalf("decode a written post: %v: %s", err, answer)
	}
	c.versions[created.ID] = []string{""}
	return created.ID
}

func (c *copiesCase) comment(mode string, targets ...string) string {
	c.t.Helper()
	return c.commentWith(map[string]any{"body": c.newText()}, mode, targets...)
}

func (c *copiesCase) commentWith(input map[string]any, mode string, targets ...string) string {
	c.t.Helper()
	if len(targets) > 0 {
		mentions := make([]map[string]string, len(targets))
		for index, target := range targets {
			mentions[index] = map[string]string{"target": target}
		}
		input["mentions"], input["delivery"] = mentions, mode
	}
	return c.createdPost(c.person(http.MethodPost, "/api/v1/issues/"+c.issue+"/comments", input, http.StatusCreated))
}

func (c *copiesCase) message(input map[string]any) string {
	c.t.Helper()
	if input["body"] == nil {
		input["body"] = c.newText()
	}
	return c.createdPost(c.person(http.MethodPost, "/api/v1/issues/"+c.issue+"/messages", input, http.StatusCreated))
}

func mentionLinks(targets []string) string {
	var links strings.Builder
	for index, target := range targets {
		kind, name, _ := strings.Cut(target, ":")
		if kind == "session" {
			kind = "agent"
		}
		fmt.Fprintf(&links, " [reader %d](dispatch://%s/%s)", index+1, kind, name)
	}
	return links.String()
}

func (c *copiesCase) edit(post string, targets ...string) string {
	c.t.Helper()
	text := c.newText()
	c.editTo(post, text+mentionLinks(targets))
	return text
}

func (c *copiesCase) editTo(post, body string) {
	c.t.Helper()
	c.person(http.MethodPatch, "/api/v1/comments/"+post, map[string]any{"body": body}, http.StatusOK)
	c.recordVersion(post)
}

func (c *copiesCase) recordVersion(post string) {
	c.t.Helper()
	c.versions[post] = append(c.versions[post], readCopiesRow[string](c.t, c.copiesRig, "the edit time of a post",
		`select (extract(epoch from edited_at) * 1000000)::bigint::text from comments where id = $1`, post))
}

func (c *copiesCase) retry(post, target, mode string) int {
	c.t.Helper()
	return c.retriedAttempt(c.person(http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
		map[string]any{"target": target, "delivery": mode}, http.StatusCreated))
}

func (c *copiesCase) messageRetry(post, mode string) int {
	c.t.Helper()
	return c.retriedAttempt(c.person(http.MethodPost, "/api/v1/messages/"+post+"/deliveries",
		map[string]any{"delivery": mode}, http.StatusCreated))
}

func (c *copiesCase) retriedAttempt(answer []byte) int {
	c.t.Helper()
	var opened struct {
		Attempt int `json:"attempt"`
	}
	if err := json.Unmarshal(answer, &opened); err != nil || opened.Attempt == 0 {
		c.t.Fatalf("decode a Retry's attempt: %v: %s", err, answer)
	}
	return opened.Attempt
}

func (c *copiesCase) answers(s *copiesSession, post, target string, attempt int, answer map[string]any) httpAnswer {
	c.t.Helper()
	body := maps.Clone(answer)
	body["target"], body["attempt"] = target, attempt
	return c.asSession(s.id, http.MethodPost, "/api/v1/comments/"+post+"/reply", body)
}

func (c *copiesCase) sending(target, mode string, attempt int, acts ...sendAct) *sendRule {
	return c.front.rule(c.issue, target, mode, attempt, acts...)
}

type copiesAttempt struct {
	Target         string  `json:"target"`
	Attempt        int     `json:"attempt"`
	Delivery       string  `json:"delivery"`
	State          string  `json:"state"`
	Duplicate      bool    `json:"duplicate"`
	Error          *string `json:"error"`
	ReplyID        *string `json:"reply_id"`
	SessionID      *string `json:"session_id"`
	ShownAsComment bool    `json:"shown_as_comment"`
}

func (a copiesAttempt) String() string {
	text := a.State + " " + a.Delivery
	if a.Duplicate {
		text += " duplicate"
	}
	if a.ReplyID != nil {
		text += " answered"
	}
	if a.ShownAsComment {
		text += withTheLine
	}
	return text
}

func (c *copiesCase) attempt(post, target string, number int) (copiesAttempt, bool) {
	c.t.Helper()
	var read struct {
		Comment struct {
			Deliveries []copiesAttempt `json:"deliveries"`
		} `json:"comment"`
	}
	if err := json.Unmarshal(c.dispatch.call(c.t, http.MethodGet, "/api/v1/comments/"+post, "", http.StatusOK), &read); err != nil {
		c.t.Fatalf("decode comment %s: %v", post, err)
	}
	attempts := read.Comment.Deliveries
	at := slices.IndexFunc(attempts, func(a copiesAttempt) bool { return a.Target == target && a.Attempt == number })
	if at < 0 {
		return copiesAttempt{}, false
	}
	return attempts[at], true
}

func (c *copiesCase) attemptReads(post, target string, number int, want string) copiesAttempt {
	c.t.Helper()
	return testwait.Until(c.t, fmt.Sprintf("attempt %d at %s to read %q", number, c.names[target], want), func() (copiesAttempt, bool) {
		read, found := c.attempt(post, target, number)
		return read, found && (read.String() == want || strings.TrimSuffix(read.String(), withTheLine) == want)
	})
}

func (c *copiesCase) hasNoLine(post, target string, number int) {
	c.t.Helper()
	if read, found := c.attempt(post, target, number); !found || read.ShownAsComment {
		c.t.Errorf("attempt %d at %s reads %q (found %t), want no line beside it", number, c.names[target], read, found)
	}
}

func (c *copiesCase) tried(rule *sendRule, post string) {
	c.t.Helper()
	rule.awaitTries(c.t, 1)
	testwait.Until(c.t, "Dispatch to put off its next try of the "+rule.mode+" send to "+c.names[rule.target], func() (bool, bool) {
		waits := readCopiesRow[bool](c.t, c.copiesRig, "when a send is next tried", `
			select exists (
				select 1 from delivery_intents i left join events e on e.id = i.event_id
				where i.post_id = $1 and i.target = $2 and i.delivery = $3 and i.state = 'pending' and i.next_attempt_at > now()
				  and (e.id is null or e.published_at is not null or e.next_attempt_at > now())
			)
		`, post, rule.target, rule.mode)
		return waits, waits
	})
}

func (c *copiesCase) putOff(post string, number int) {
	c.t.Helper()
	c.exec(c.t, "put off a post's next Retry", `insert into form_copies_put_off (post_id, attempt) values ($1, $2)`, post, number)
}

func (c *copiesCase) putOffEvent(post string) {
	c.t.Helper()
	c.putOff(post, 0)
	c.exec(c.t, "put off a post's events", `
		update events set next_attempt_at = now() where published_at is null and payload ->> 'id' = $1
	`, post)
}

func (c *copiesCase) attemptTaken(post, target string, number int, mode string) {
	c.t.Helper()
	if read, found := c.attempt(post, target, number); !found || read.Delivery != mode || (read.State != "sent" && read.State != "queued") {
		c.t.Errorf("attempt %d at %s reads %q (found %t), want it taken in %s", number, c.names[target], read, found, mode)
	}
}

func (c *copiesCase) wakeIntents() {
	c.t.Helper()
	c.exec(c.t, "wake the intent pass", `select pg_notify('dispatch_delivery_intents', '')`)
}

func (c *copiesCase) expire(post, target string, number int, mode string) {
	c.t.Helper()
	c.exec(c.t, "move a send's commit past its bound", `
		update delivery_intents set created_at = now() - interval '25 hours'
		where post_id = $1 and target = $2 and attempt = $3 and state = 'pending'
	`, post, target, number)
	c.wakeIntents()
	c.attemptReads(post, target, number, "failed "+mode)
}

func (c *copiesCase) endsUnanswered(rule *sendRule, post string, number int) {
	c.t.Helper()
	c.tried(rule, post)
	c.expire(post, rule.target, number, rule.mode)
	c.idle()
}

func (c *copiesCase) lapse(post, target string, number int) {
	c.t.Helper()
	c.exec(c.t, "put off the event that gave a send", `
		update events set next_attempt_at = now() + interval '1 hour'
		where published_at is null and id in (select event_id from delivery_intents where post_id = $1)
	`, post)
	c.exec(c.t, "leave a send with no sender", `
		update delivery_intents set claimed_at = null, next_attempt_at = now() + interval '1 hour'
		where post_id = $1 and target = $2 and attempt = $3 and state = 'pending'
	`, post, target, number)
	if lapsed := c.exec(c.t, "let the send's claim lapse", `
		update comment_deliveries set claimed_at = now() - interval '2 hours', created_at = now() - interval '2 hours'
		where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending'
	`, post, target, number); lapsed != 1 {
		c.t.Fatalf("attempt %d at %s is not pending, so no claim of it can lapse", number, c.names[target])
	}
}

func (c *copiesCase) due(post string) {
	c.t.Helper()
	c.exec(c.t, "let a post's sends be tried", `delete from form_copies_put_off where post_id = $1`, post)
	c.exec(c.t, "make a post's sends due", `update delivery_intents set next_attempt_at = now() where post_id = $1 and state = 'pending'`, post)
	c.exec(c.t, "make a post's events due", `
		with owed as (
			update events set next_attempt_at = null where published_at is null and payload ->> 'id' = $1 returning id
		)
		select pg_notify('dispatch_events', '') from owed
	`, post)
	c.wakeIntents()
}

func (c *copiesCase) mixedModes(modes map[string]string, targets ...string) string {
	c.t.Helper()
	rules := make([]*sendRule, len(targets))
	for index, target := range targets {
		rules[index] = c.sending(target, "steer", 1, sendUnavailable)
	}
	post := c.comment("steer", targets...)
	testwait.Until(c.t, "the first try of a comment's mentions to end", func() (int, bool) {
		tries := readCopiesRow[int](c.t, c.copiesRig, "a comment's tries", `
			select coalesce(max(attempt_count), 0) from delivery_intents where post_id = $1
		`, post)
		return tries, tries > 0
	})
	if err := pgx.BeginFunc(testwait.Context(c.t), c.database.Pool, func(tx pgx.Tx) error {
		for index, target := range targets {
			for _, statement := range []string{
				`update comment_mentions set delivery = $3 where comment_id = $1 and target = $2`,
				`update comment_deliveries set delivery = $3 where comment_id = $1 and target = $2`,
				`update delivery_intents set delivery = $3, dedupe_id = $1::uuid::text || ':' || $2 || ':' || $3
				 where post_id = $1::uuid and target = $2`,
			} {
				if _, err := tx.Exec(testwait.Context(c.t), statement, post, target, modes[target]); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(testwait.Context(c.t), `
				update delivery_intents set created_at = created_at + make_interval(secs => $3) where post_id = $1 and target = $2
			`, post, target, index); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		c.t.Fatalf("give each mention of a comment its own mode: %v", err)
	}
	c.front.drop(rules...)
	return post
}

func (c *copiesCase) idle() {
	c.t.Helper()
	type owed struct{ events, intents int }
	testwait.Until(c.t, "Dispatch to owe nothing of the issue", func() (owed, bool) {
		var left owed
		if err := c.database.Pool.QueryRow(testwait.Context(c.t), `
			select (select count(*) from events where issue_key = $1 and `+unpublishedEventPredicate+`),
			       (select count(*) from delivery_intents where event_owner = 'issue:' || $1 and state = 'pending')
		`, c.issue).Scan(&left.events, &left.intents); err != nil {
			c.t.Fatalf("read what Dispatch owes of %s: %v", c.issue, err)
		}
		return left, left.events == c.leftEvents && left.intents == c.leftPending
	})
}

func (c *copiesCase) firstEventOf(post, target string) string {
	c.t.Helper()
	return "dispatch-" + readCopiesRow[string](c.t, c.copiesRig, "the event that gave a mention", `
		select min(id)::text from events
		where type in ('comment.created', 'comment.edited') and payload ->> 'id' = $1
		  and payload -> 'mentions' @> jsonb_build_array(jsonb_build_object('target', $2::text))
	`, post, target)
}

func (c *copiesCase) awaitStored(subject, contains string) {
	c.t.Helper()
	testwait.Until(c.t, "a frame stored on "+subject, func() (string, bool) {
		stored, err := c.js.GetLastMsg(bus.Stream, subject)
		if err != nil {
			return err.Error(), false
		}
		return string(stored.Data), strings.Contains(string(stored.Data), contains)
	})
}

func (c *copiesCase) topic() string {
	return strings.TrimSuffix(contracts.DispatchIssueSubject(c.project, c.issue, "x"), "x") + ">"
}

func (c *copiesCase) topicSubject(kind string) string {
	return contracts.DispatchIssueSubject(c.project, c.issue, kind)
}

func (c *copiesCase) holdCopiesTo(s *copiesSession, contains string) *heldCopies {
	c.t.Helper()
	return c.copiesRig.holdCopies(c.t, contracts.LegacyAgentSubject(s.id), contains)
}
