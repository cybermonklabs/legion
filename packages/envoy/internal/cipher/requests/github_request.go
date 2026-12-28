package requests

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The routes a decision record names (github_request_decisions.route): the proxy's per-request
// decision, and the App-operations route's.
const (
	RouteProxy        = "proxy"
	RouteAppOperation = "app-operation"
)

// DecideGitHubRequest decides one GitHub request the proxy binds to an installation under the
// grant of conn, which carries name: the profile or access word Cedar decides on.
//
// It reads the committed head once (policy.Current.AtHeadRevision) and decides on that one set, before the
// conversion as after it: every repository of the request is asked of the one revision, so a policy change
// that commits while the request is decided changes nothing of its answer. No fence holds a proxied
// request, so nothing else would tell this process that it is behind another one's conversion or an
// owner's withdrawal. A head this process cannot use, or cannot read, is an error and never the set it
// last published; it is answered unchanged, and the proxy maps it as it maps a failed grant read
// (POLICY_STALE or GRANT_UNREADABLE).
//
// A name that set does not decide by Cedar keeps today's path: it is allowed here and nothing is
// recorded, so a deployment before the conversion, and every credential the conversion does not
// move, answer exactly as they answer now.
//
// Cedar is asked at the kind and lifetime that decided the grant (AirlockGrantName.Kind,
// AirlockConnection.Lifetime), for the session the grant was decided for
// (AirlockConnection.Requester), and with the grant's project and issue, so a permit that admits
// the grant admits the requests it carries. The outcome is answered as it is: a refusal refuses
// that request alone and ends no grant.
func (m *Machine) DecideGitHubRequest(ctx context.Context, conn AirlockConnection, name string, req ghrequest.Request) (ghrequest.Outcome, error) {
	if m.revisionPerRepository && len(req.Repositories) > 1 {
		// The control alone: each repository decided by a call of its own, which reads the head
		// again, so a revision committed between two of them reaches the second.
		var outcome ghrequest.Outcome
		for _, repository := range req.Repositories {
			one := req
			one.Repositories = []string{repository}
			answer, err := m.DecideGitHubRequest(ctx, conn, name, one)
			if err != nil || answer.Refusal != nil {
				return answer, err
			}
			outcome = answer
		}
		return outcome, nil
	}
	set, err := m.Policy.AtHeadRevision(ctx)
	if err != nil {
		return ghrequest.Outcome{}, err
	}
	if !set.CedarDecides(name) {
		if _, served := set.Secrets[name]; !served {
			return ghrequest.Outcome{}, notDecidable(set, name)
		}
		return ghrequest.Outcome{Allowed: true}, nil
	}
	snap, isSnapshot := set.Policies().(*cedarpolicy.Snapshot)
	if !isSnapshot {
		return ghrequest.Outcome{}, fmt.Errorf("the policy at revision %d decides %s by Cedar and holds no snapshot to decide it with", set.Head.Revision, name)
	}
	grant := ghrequest.Grant{Name: name, Kind: conn.Names[name].Kind, Lifetime: conn.Lifetime, Project: conn.Project, Issue: conn.Issue}
	outcome := m.decider.Decide(snap, conn.Requester, set.Groups(), grant, req)
	m.Decisions.Record(requestDecisionOf(conn.Requester, grant, req, outcome))
	return outcome, nil
}

// notDecidable is DecideGitHubRequest's refusal of a name no policy of the revision it read
// decides: its credential's row is in neither the set this process publishes nor the head, so
// nothing of that revision says who may use it. Answering such a request as a name Cedar never
// decides would serve it with no policy read at all, so it fails closed, which the proxy answers
// 503 (grantRefusal) and the command sends again, on this process once it has caught up or on
// another. A name the policy still serves and Cedar does not decide is no such case: it keeps
// today's path, which its own grant decided.
func notDecidable(set *policy.Set, name string) error {
	return fmt.Errorf("no policy at revision %d decides %s, which this grant carries", set.Head.Revision, name)
}

// AfterRequestAnswer is exported API, and no production caller sets it: it is the one seam a test
// outside this package has on the per-request decision (ghrequest.Decider.AfterAnswer), which
// runs after each repository's answer and before the next one. A test commits a policy change
// there and reads which revision the request was decided at.
func (m *Machine) AfterRequestAnswer(hook func(repository string)) { m.decider.AfterAnswer = hook }

// ReadRevisionPerRepository is exported API, and no production caller sets it: it is the
// negative control of the rule that one request is decided at the one revision it read. Under it
// DecideGitHubRequest reads the head again for each repository of a request and decides each at
// the revision the head holds then, so a change committed between two repositories reaches the
// second, which the build that ships never lets happen.
func (m *Machine) ReadRevisionPerRepository(control bool) { m.revisionPerRepository = control }

// requestDecisionOf is one decided request as the runtime records it: the grant's own inputs, the
// request's as the proxy read them, and the answer. The repositories are the request's, lowercased
// and each once, as the decision asked Cedar about them, so a replay of the row asks what this
// request asked.
func requestDecisionOf(requester policy.Requester, grant ghrequest.Grant, req ghrequest.Request, outcome ghrequest.Outcome) ghrequest.Record {
	rec := ghrequest.Record{
		Revision: outcome.Revision, Route: RouteProxy, Principal: decisionPrincipal(requester),
		Profile: grant.Name, Kind: grant.Kind, Lifetime: grant.Lifetime, Project: grant.Project, Issue: grant.Issue,
		Repositories: decisionRepositories(req.Repositories), RequestType: outcome.RequestType,
		Host: req.Host, APIHost: req.APIHost, Method: req.Method, Path: req.Path, GraphQL: req.GraphQL,
		Allowed: outcome.Allowed, Policies: outcome.Policies,
	}
	if outcome.Refusal != nil {
		rec.Reason, rec.Policies = outcome.Refusal.Reason, outcome.Refusal.Policies
	}
	return rec
}

// decisionPrincipal is the requester as the row names it: the person's login for a person's own
// session, whom the Cedar request asks as Person, and the stored principal spelling of every
// other holder, whom it asks as Workload.
func decisionPrincipal(r policy.Requester) string {
	if r.Person {
		return record.CanonicalLogin(r.Operator)
	}
	return r.Holder
}

// decisionRepositories is the request's repositories as Cedar was asked about them: lowercased,
// sorted and each once (ghrequest.Decide).
func decisionRepositories(repositories []string) []string {
	if len(repositories) == 0 {
		return nil
	}
	lowered := make([]string, len(repositories))
	for i, repository := range repositories {
		lowered[i] = strings.ToLower(repository)
	}
	slices.Sort(lowered)
	return slices.Compact(lowered)
}

// How the decision writer bounds what it holds and how often it writes: a case is written once in
// each requestDecisionWindow; the queue holds requestDecisionQueue records, and a record that
// finds it full is dropped rather than made to wait; the writer's goroutine writes a batch each
// requestDecisionBatch.
const (
	requestDecisionWindow = 10 * time.Minute
	requestDecisionQueue  = 10_000
	requestDecisionBatch  = time.Second
	// requestDecisionsKept is how long a decision row stays before the sweeper deletes it: the window
	// a dry run replays over.
	requestDecisionsKept = 30 * 24 * time.Hour
)

// RequestDecisionsDroppedMessage is logged, at WARN, at the first drop of each minute in which
// the writer drops a record, with the records dropped and not yet counted into a committed batch
// (dropped) and the minute they fall in: a broker dropping records is one a dry run cannot read
// as complete, and the rows that say so are written with the next batch.
const RequestDecisionsDroppedMessage = "broker: a GitHub request decision was not recorded; the queue is full"

// RequestDecisionBatchFailedMessage is logged, at WARN, for a batch the store did not take, with
// the error: its records are lost and counted as drops, so a dry run reading that window sees it
// is incomplete.
const RequestDecisionBatchFailedMessage = "broker: a batch of GitHub request decisions was not written"

// NewRequestDecisionDrops is broker_github_request_records_dropped_total, which counts each
// decision record the writer did not write: one dropped on a full queue, and each record of a
// batch the store refused. Nothing but the count of a request's decision is lost with it; the
// request itself was answered and its call line written.
func NewRequestDecisionDrops(r *metrics.Registry) *metrics.Counter {
	return r.NewCounter("broker_github_request_records_dropped_total",
		"GitHub request decisions this broker could not record, dropped on a full queue or lost with a batch the store refused.")
}

// RequestDecisionWriter records each decision on a GitHub request, off the request's own path: a
// record it has written in the last ten minutes is written no second time, keyed on every field of
// the row but the time, so a new revision, a new answer, another repository or another caller is
// recorded at once while a session's repeated calls of one case are recorded once.
//
// A record it has not written is put on a bounded queue, which one goroutine writes in batches,
// one each second (Flush). A record that finds the queue full is dropped: the request is answered
// at once whatever the store is doing, and the drop is counted
// (broker_github_request_records_dropped_total), logged once a minute and carried, as a
// store.DecisionDrop of this replica's HOSTNAME and that minute, in the transaction of the next
// batch that commits, so a dry run can tell that its window is incomplete. A count the store
// refuses stays in memory until a batch does commit, and Close writes what is left.
type RequestDecisionWriter struct {
	store   *store.Store
	clock   clock.Clock
	log     *slog.Logger
	dropped *metrics.Counter
	replica string

	queue chan queuedDecision
	// closing is closed by Close, and ended by the goroutine once its last batch is written.
	closing  chan struct{}
	ended    chan struct{}
	closeOne sync.Once
	closeErr error
	// writing is held by one batch at a time: the goroutine's and Close's.
	writing sync.Mutex

	mu sync.Mutex
	// written is when each case was last written, pruned as it is read, and drops the records
	// this replica lost, by the minute they fall in, until a batch commits them.
	written map[string]time.Time
	drops   map[time.Time]int64
	// warned is the last minute a drop was logged in, so a broker dropping every record writes
	// one line a minute and not one a request.
	warned time.Time
}

// queuedDecision is one row waiting for its batch, with the key its case was held under, which a
// drop gives back so the case is recorded by the next request that makes it.
type queuedDecision struct {
	key string
	row store.RequestDecision
}

// NewRequestDecisionWriter starts the writer's goroutine; Close ends it. dropped is
// NewRequestDecisionDrops and may be nil, which counts nothing; log is where its lines go, nil
// being slog.Default(); clk is the clock its batches and its ten-minute window run on, nil being
// the wall clock.
func NewRequestDecisionWriter(st *store.Store, dropped *metrics.Counter, log *slog.Logger, clk clock.Clock) *RequestDecisionWriter {
	if clk == nil {
		clk = clock.Real()
	}
	w := &RequestDecisionWriter{
		store: st, clock: clk, log: log, dropped: dropped, replica: os.Getenv("HOSTNAME"),
		queue: make(chan queuedDecision, requestDecisionQueue), closing: make(chan struct{}),
		ended: make(chan struct{}), written: map[string]time.Time{}, drops: map[time.Time]int64{},
	}
	go w.run()
	return w
}

// Record queues rec unless this writer wrote its case in the last ten minutes. It never blocks
// and never fails the request: a full queue drops the record and counts it. A nil writer records
// nothing, which is every Machine a test builds with none.
func (w *RequestDecisionWriter) Record(rec ghrequest.Record) {
	if w == nil {
		return
	}
	row := decisionRowOf(rec)
	key := decisionRecordKey(row)
	now := w.clock.Now()
	if !w.hold(key, now) {
		return
	}
	row.At = now
	select {
	case w.queue <- queuedDecision{key: key, row: row}:
	default:
		w.drop(key, now, 1)
	}
}

// Flush writes one batch: every record the queue holds now and every drop count no batch has
// committed, in the one transaction store.RecordRequestDecisions makes of them. The writer's
// goroutine calls it each second and Close calls it last. A batch the store refuses keeps its
// drop counts for the next one and counts its own records as drops, since they reached no row.
func (w *RequestDecisionWriter) Flush(ctx context.Context) error {
	w.writing.Lock()
	defer w.writing.Unlock()
	var rows []store.RequestDecision
	var keys []string
	for taking := true; taking; {
		select {
		case queued := <-w.queue:
			rows, keys = append(rows, queued.row), append(keys, queued.key)
		default:
			taking = false
		}
	}
	drops := w.takeDrops()
	if len(rows) == 0 && len(drops) == 0 {
		return nil
	}
	err := w.store.RecordRequestDecisions(ctx, rows, drops)
	if err == nil {
		return nil
	}
	w.keepDrops(drops)
	for i, row := range rows {
		w.drop(keys[i], row.At, 1)
	}
	return err
}

// Close ends the writer's goroutine once it has written what the queue holds and the drop counts
// left, and answers that last batch's error. A second Close answers the same.
func (w *RequestDecisionWriter) Close() error {
	if w == nil {
		return nil
	}
	w.closeOne.Do(func() { close(w.closing) })
	<-w.ended
	return w.closeErr
}

// run writes a batch each requestDecisionBatch until Close, and then one last batch.
func (w *RequestDecisionWriter) run() {
	defer close(w.ended)
	timer := w.clock.NewTimer(requestDecisionBatch)
	defer timer.Stop()
	for {
		select {
		case <-w.closing:
			w.closeErr = w.Flush(context.Background())
			return
		case <-timer.C():
			if err := w.Flush(context.Background()); err != nil {
				w.logger().Warn(RequestDecisionBatchFailedMessage, "error", err)
			}
			timer.Reset(requestDecisionBatch)
		}
	}
}

// hold answers whether key's case is this writer's to write now, and holds it for the window
// where it is. Keys older than the window are dropped as it goes, so what it holds is the cases
// of the last ten minutes alone.
func (w *RequestDecisionWriter) hold(key string, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for held, at := range w.written {
		if now.Sub(at) >= requestDecisionWindow {
			delete(w.written, held)
		}
	}
	if at, held := w.written[key]; held && now.Sub(at) < requestDecisionWindow {
		return false
	}
	w.written[key] = now
	return true
}

// drop counts count records of key's case lost at now and gives the case back, so the next
// request that makes it is recorded rather than held for the rest of the window. It logs one
// line in each minute it drops in.
func (w *RequestDecisionWriter) drop(key string, at time.Time, count int64) {
	minute := at.UTC().Truncate(time.Minute)
	w.mu.Lock()
	delete(w.written, key)
	w.drops[minute] += count
	var held int64
	for _, dropped := range w.drops {
		held += dropped
	}
	say := w.warned.Before(minute)
	if say {
		w.warned = minute
	}
	w.mu.Unlock()
	w.dropped.Add(count)
	if say {
		w.logger().Warn(RequestDecisionsDroppedMessage, "dropped", held, "minute", minute)
	}
}

// takeDrops is every drop count no batch has committed, as the rows store.RecordRequestDecisions
// writes, and leaves none behind: a batch that fails gives them back (keepDrops).
func (w *RequestDecisionWriter) takeDrops() []store.DecisionDrop {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.drops) == 0 {
		return nil
	}
	drops := make([]store.DecisionDrop, 0, len(w.drops))
	for minute, dropped := range w.drops {
		drops = append(drops, store.DecisionDrop{Replica: w.replica, Minute: minute, Dropped: dropped})
	}
	slices.SortFunc(drops, func(a, b store.DecisionDrop) int { return a.Minute.Compare(b.Minute) })
	clear(w.drops)
	return drops
}

// keepDrops gives a failed batch's counts back, to go out with the next batch that commits.
func (w *RequestDecisionWriter) keepDrops(drops []store.DecisionDrop) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, drop := range drops {
		w.drops[drop.Minute] += drop.Dropped
	}
}

func (w *RequestDecisionWriter) logger() *slog.Logger {
	if w.log == nil {
		return slog.Default()
	}
	return w.log
}

// decisionRowOf is rec as a row of github_request_decisions. The GraphQL operation is the
// document's one operation as the proxy read it; it is bools, strings and strings, which always
// marshal.
func decisionRowOf(rec ghrequest.Record) store.RequestDecision {
	row := store.RequestDecision{
		Revision: rec.Revision, Route: rec.Route, Principal: rec.Principal, Profile: rec.Profile,
		Kind: rec.Kind, LifetimeSeconds: int32(rec.Lifetime.Seconds), Session: rec.Lifetime.Session,
		Project: rec.Project, Issue: rec.Issue, Repositories: rec.Repositories, RequestType: rec.RequestType,
		Host: rec.Host, APIHost: rec.APIHost, Method: rec.Method, Path: rec.Path,
		Allowed: rec.Allowed, Reason: rec.Reason, Policies: rec.Policies,
	}
	if rec.GraphQL != nil {
		row.GraphQL, _ = json.Marshal(rec.GraphQL)
	}
	return row
}

// decisionRecordKey is the case of one decision record, which the writer dedupes by: every
// column of the row but the time, so one session's repeated calls of one case share a key while
// another answer, another revision, another repository or another caller does not. Each part is
// written with a NUL after it and each list ends with a 1, neither of which a column of this row
// can hold, so no two cases spell one key.
func decisionRecordKey(row store.RequestDecision) string {
	var key strings.Builder
	parts := func(values ...string) {
		for _, value := range values {
			key.WriteString(value)
			key.WriteByte(0)
		}
	}
	list := func(values []string) {
		parts(values...)
		key.WriteByte(1)
	}
	parts(strconv.FormatInt(row.Revision, 10), row.Route, row.Principal, row.Profile, row.Kind,
		strconv.FormatInt(int64(row.LifetimeSeconds), 10), strconv.FormatBool(row.Session), row.Project, row.Issue)
	list(row.Repositories)
	list(row.RequestType)
	parts(row.Host, strconv.FormatBool(row.APIHost), row.Method, row.Path, string(row.GraphQL),
		strconv.FormatBool(row.Allowed), row.Reason)
	list(row.Policies)
	return key.String()
}
