//go:build e2e

package daemon

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// What a case of the testing move reads of Dispatch: its stored results and their retractions, the
// states and the sets it published, its access log, and the log of the daemon's proxy to it.

// statesStored is one row of check_results, spec_check_results (a CI job's result of a check, kept
// by project and commit, with no issue: this tree's table of the CI results, where the check's text
// names ci_check_results) or check_result_retractions: the issue and check of a result (empty for a
// retraction, which names its result alone), its role and verdict, the session it was written under
// and the actor Dispatch took it from (a CI result's is its session).
type statesStored struct {
	table, id, issue, check, role, verdict, commit, session, actorKind, actorID string
}

func (s statesStored) String() string {
	if s.issue == "" {
		return fmt.Sprintf("retraction of %s by %s %s (session %q)", s.id, s.actorKind, s.actorID, s.session)
	}
	return fmt.Sprintf("%s: %s %s of %s at %s as %s by %s %s (session %q)", s.id, s.check, s.verdict, s.issue, s.commit, s.role, s.actorKind, s.actorID, s.session)
}

// storedResults is every row of table in Dispatch's database, or of those where holds: a condition
// on the table's own columns, with args.
func (r *statesProof) storedResults(table, where string, args ...any) []statesStored {
	r.t.Helper()
	var query string
	switch table {
	case "check_results":
		query = `select id::text, issue_key, check_block_id, role, verdict, commit_sha, session, actor->>'kind', actor->>'id' from check_results`
	case "spec_check_results":
		query = `select id::text, '', check_id, 'ci', verdict, commit_sha, session, 'session', session from spec_check_results`
	default:
		query = `select result_id::text, '', '', '', '', '', session, actor->>'kind', actor->>'id' from ` + table
	}
	if where != "" {
		query += ` where ` + where
	}
	rows, err := r.dispatchDB.Query(context.Background(), query+` order by 1`, args...)
	if err != nil {
		r.fail("results", "read Dispatch's %s: %v", table, err)
	}
	defer rows.Close()
	var stored []statesStored
	for rows.Next() {
		row := statesStored{table: table}
		var kind, actor *string
		if err := rows.Scan(&row.id, &row.issue, &row.check, &row.role, &row.verdict, &row.commit, &row.session, &kind, &actor); err != nil {
			r.fail("results", "read a row of Dispatch's %s: %v", table, err)
		}
		if kind != nil {
			row.actorKind = *kind
		}
		if actor != nil {
			row.actorID = *actor
		}
		stored = append(stored, row)
	}
	if err := rows.Err(); err != nil {
		r.fail("results", "read Dispatch's %s: %v", table, err)
	}
	return stored
}

// checkStatePublished is one row of Dispatch's check_states, the newest state Dispatch published of
// a check at a head. document is the Verification document the row was computed from, empty where
// the issue had none.
type checkStatePublished struct {
	check, head, state, reason, document string
}

func (p checkStatePublished) String() string {
	return fmt.Sprintf("%s at %s: %s (%s)", p.check, p.head, p.state, p.reason)
}

// statesSetPublished is one row of Dispatch's check_state_sets: the set of checks Dispatch
// published at a head, with the Verification document it read them from, empty where the issue
// had none.
type statesSetPublished struct {
	head, document string
	checks         []string
}

func (p statesSetPublished) String() string {
	return fmt.Sprintf("the set at %s: [%s] (document %q)", p.head, strings.Join(p.checks, ","), p.document)
}

// publishedStates is each state Dispatch has published of issue's checks, as its check_states
// table holds the newest, head by head and check by check.
func (r *statesProof) publishedStates(issue *statesIssue) []checkStatePublished {
	r.t.Helper()
	rows, err := r.dispatchDB.Query(context.Background(), `
		select check_block_id, head_sha, state, reason, coalesce(check_artifact_id::text, '')
		from check_states where issue_key = $1 order by head_sha, check_block_id`, issue.key)
	if err != nil {
		r.fail("published-states", "read Dispatch's check_states of %s: %v", issue.key, err)
	}
	defer rows.Close()
	var states []checkStatePublished
	for rows.Next() {
		var state checkStatePublished
		if err := rows.Scan(&state.check, &state.head, &state.state, &state.reason, &state.document); err != nil {
			r.fail("published-states", "read a state of %s: %v", issue.key, err)
		}
		states = append(states, state)
	}
	if err := rows.Err(); err != nil {
		r.fail("published-states", "read Dispatch's check_states of %s: %v", issue.key, err)
	}
	return states
}

// publishedSets is the set of checks Dispatch has published at each head of issue, as its
// check_state_sets table holds it.
func (r *statesProof) publishedSets(issue *statesIssue) []statesSetPublished {
	r.t.Helper()
	rows, err := r.dispatchDB.Query(context.Background(), `
		select head_sha, coalesce(check_artifact_id::text, ''), checks
		from check_state_sets where issue_key = $1 order by head_sha`, issue.key)
	if err != nil {
		r.fail("published-states", "read Dispatch's check_state_sets of %s: %v", issue.key, err)
	}
	defer rows.Close()
	var sets []statesSetPublished
	for rows.Next() {
		var set statesSetPublished
		if err := rows.Scan(&set.head, &set.document, &set.checks); err != nil {
			r.fail("published-states", "read a set of checks of %s: %v", issue.key, err)
		}
		sets = append(sets, set)
	}
	if err := rows.Err(); err != nil {
		r.fail("published-states", "read Dispatch's check_state_sets of %s: %v", issue.key, err)
	}
	return sets
}

// statesResultWriteRoutes is every route of Dispatch that records or retracts a result, as its
// route table spells it (packages/envoy/internal/dispatch/api's route_*.go): a role's result in
// either version, a CI job's result of a spec check, and a retraction in either version. A
// record's dry run is none of them: it writes nothing.
var statesResultWriteRoutes = []string{
	"POST /api/v1/issues/{key}/results",
	"POST /api/v2/issues/{key}/results",
	"POST /api/v1/projects/{key}/results",
	"POST /api/v1/results/{id}/retract",
	"PUT /api/v2/results/{id}/state",
}

// statesResultWriteMux routes statesResultWriteRoutes as Dispatch's own router does, a net/http
// ServeMux of the same patterns, so a request matches one here when Dispatch serves it from it.
var statesResultWriteMux = func() *http.ServeMux {
	mux := http.NewServeMux()
	for _, route := range statesResultWriteRoutes {
		mux.Handle(route, http.NotFoundHandler())
	}
	return mux
}()

// resultWriteRoute is the route of statesResultWriteRoutes that serves a request of method to path,
// the escaped path a request line and Dispatch's access log carry; "" where none does. A path that
// does not parse as a request's is one net/http answers 400 before any route.
func resultWriteRoute(method, path string) string {
	target, err := url.ParseRequestURI(path)
	if err != nil {
		return ""
	}
	_, route := statesResultWriteMux.Handler(&http.Request{Method: method, URL: target})
	return route
}

// accessLog is each request Dispatch's access log holds (accesslog.Message), its fields by name,
// in the order Dispatch wrote them.
func (r *statesProof) accessLog() []map[string]string {
	r.t.Helper()
	var requests []map[string]string
	scanner := bufio.NewScanner(strings.NewReader(r.dispatch.output.String()))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), `msg="dispatch: request"`) {
			requests = append(requests, logfmtFields(scanner.Text()))
		}
	}
	if err := scanner.Err(); err != nil {
		r.fail("access-log", "read Dispatch's access log: %v", err)
	}
	return requests
}

// resultWrites is each request Dispatch's access log holds that records or retracts a result
// (resultWriteRoute), its fields by name.
func (r *statesProof) resultWrites() []map[string]string {
	r.t.Helper()
	var writes []map[string]string
	for _, request := range r.accessLog() {
		if resultWriteRoute(request["method"], request["path"]) != "" {
			writes = append(writes, request)
		}
	}
	return writes
}

// statesDaemonAgent is how the User-Agent of each request of the daemon's Dispatch client begins
// (dispatch.Release: legion-daemon/<release>, and legion-daemon/(devel) with none).
const statesDaemonAgent = "legion-daemon/"

// daemonThroughProxy holds that the log of the daemon's proxy (statesDaemonProxy) holds what the
// daemon sent Dispatch, so a write it does not hold was not sent: the proxy logged the daemon's read
// of each of issues' test records, the one read of Dispatch a tester's completion makes (api's
// handoffRecord), and Dispatch's access log names the proxy's address (statesProxyPeer) as the
// peer of every request it served with the daemon's User-Agent. A log that holds no such read, and
// an access log that holds no request of the daemon's, is UNKNOWN: it cannot say what the daemon
// sent.
func (r *statesProof) daemonThroughProxy(issues []*statesIssue) {
	r.t.Helper()
	proxied := r.panes.proxy.requests()
	for _, issue := range issues {
		read := "/api/v1/handoffs/" + url.PathEscape(issue.testRecord)
		at := slices.IndexFunc(proxied, func(p statesProxied) bool { return p.method == http.MethodGet && p.path == read })
		if issue.testRecord == "" || at < 0 {
			r.fail("proxy", "UNKNOWN: the daemon's proxy logged no GET %s, the daemon's read of %s's test record %q at its tester's completion, among its %d requests, so its log cannot say what the daemon sent Dispatch",
				read, issue.key, issue.testRecord, len(proxied))
		}
		r.note("read back: the daemon's proxy logged the daemon's read of %s's test record at its tester's completion: %s", issue.key, proxied[at])
	}
	daemon := 0
	for _, request := range r.accessLog() {
		if !strings.HasPrefix(request["user_agent"], statesDaemonAgent) {
			continue
		}
		daemon++
		if host, _, _ := strings.Cut(request["peer"], ":"); host != statesProxyPeer {
			r.fail("proxy", "Dispatch served %s %s with the daemon's User-Agent %q to the peer %s, not to the daemon's proxy at %s: the daemon reached Dispatch past its proxy, whose log misses that request",
				request["method"], request["path"], request["user_agent"], request["peer"], statesProxyPeer)
		}
	}
	if daemon == 0 {
		r.fail("proxy", "UNKNOWN: Dispatch's access log holds no request whose User-Agent begins %q, so it cannot say the daemon reached Dispatch through its proxy alone", statesDaemonAgent)
	}
	r.note("read back: Dispatch's access log holds %d requests with the daemon's User-Agent, each from the proxy's address %s; the proxy logged %d requests of the daemon's", daemon, statesProxyPeer, len(proxied))
}

// logfmtFields is one line of slog's text handler, which cmd/dispatch logs through, as its fields
// by key: a value is bare, or quoted as strconv.Quote quotes it.
func logfmtFields(line string) map[string]string {
	fields := map[string]string{}
	rest := strings.TrimSpace(line)
	for rest != "" {
		key, after, found := strings.Cut(rest, "=")
		if !found || strings.ContainsAny(key, " \"") {
			break
		}
		var value string
		if strings.HasPrefix(after, `"`) {
			quoted, err := strconv.QuotedPrefix(after)
			if err != nil {
				break
			}
			value, _ = strconv.Unquote(quoted)
			rest = strings.TrimLeft(after[len(quoted):], " ")
		} else {
			value, rest, _ = strings.Cut(after, " ")
			rest = strings.TrimLeft(rest, " ")
		}
		fields[key] = value
	}
	return fields
}
