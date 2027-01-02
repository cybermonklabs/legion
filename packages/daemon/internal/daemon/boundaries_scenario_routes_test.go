package daemon

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const (
	routesWorker  = "ses-worker-of-the-tree"
	routesHolder  = "ses-holder-of-the-child-task"
	routesCreator = "ses-creator-with-issue-create"
)

type routesRole int

const (
	routesUnproven routesRole = iota
	routesArchitect
	routesPerson
	routesController
	routesUnrelated
	routesWorkerRole
	routesHolderRole
	routesOtherController
	routesCreatorRole
)

type routesKind int

const (
	routesStatusKind routesKind = iota
	routesMoveKind
	routesUnlinkKind
	routesCreateKind
)

type routesSend func(t *testing.T, method, path string, body map[string]any) (int, []byte)

type routesWriter struct {
	role routesRole
	name string
	send routesSend
}

type routesPlace struct {
	Status string
	Parent *string
}

type routesTree struct {
	s              *boundariesRun
	db             *pgxpool.Pool
	transport      http.RoundTripper
	project, other string
	listed         bool
	root, away     string
	writers        []routesWriter
	creator        routesWriter
	person         routesSend
	daemon         routesSend
	claimProject   string
	lanes          []*routesLane
}

type routesLane struct {
	tree                          *routesTree
	child, target, sibling, grand string
	baseline                      map[string]routesPlace
	before                        string
}

type routesWrite struct {
	name         string
	kind         routesKind
	allowed      []routesRole
	code, reason string
	send         func(t *testing.T, l *routesLane, w routesWriter) (int, []byte)
	effect       func(t *testing.T, l *routesLane)
}

type routesStatusRoute struct {
	name, method, version, suffix string
	cascade, marked, state        bool
}

var routesStatusRoutes = []routesStatusRoute{
	{name: "PATCH /api/v1/issues/{key}", method: http.MethodPatch, version: "v1"},
	{name: "PATCH /api/v2/issues/{key}", method: http.MethodPatch, version: "v2"},
	{name: "POST /api/v1/issues/{key}/status-change with its children", method: http.MethodPost, version: "v1", suffix: "/status-change", cascade: true},
	{name: "PATCH /api/v2/issues/{key} with its children", method: http.MethodPatch, version: "v2", cascade: true},
	{name: "POST /api/v2/issues/{key}/status-writes", method: http.MethodPost, version: "v2", suffix: "/status-writes", marked: true},
	{name: "PUT /api/v2/issues/{key}/state", method: http.MethodPut, version: "v2", suffix: "/state", state: true},
	{name: "PUT /api/v2/issues/{key}/state with its children", method: http.MethodPut, version: "v2", suffix: "/state", state: true, cascade: true},
}

const (
	routesStatusRefusal = "only a person or the project's controller"
	routesLanes         = 10
)

func (s *boundariesRun) routes(t *testing.T) {
	db := s.routesPool(t)
	transport := http.DefaultTransport
	keep := s.routesKeep(t, db)
	trees := []*routesTree{
		s.routesTreeOf(t, db, transport, s.project, s.other, true),
		s.routesTreeOf(t, db, transport, s.other, s.project, false),
	}
	routesPhase(t, "each parent write while issue creation is open", trees, routesParentWrites(), false)
	t.Run("an implementer files an issue while issue creation is open", func(t *testing.T) {
		for _, tree := range trees {
			tree.openCreate(t)
		}
	})
	s.routesCreationScope(t)
	routesPhase(t, "each write in each project", trees, slices.Concat(routesStatusWrites(), routesParentWrites(), routesCreateWrites()), true)
	keep.require(t)
}

func routesPhase(t *testing.T, name string, trees []*routesTree, writes []routesWrite, last bool) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		for _, tree := range trees {
			t.Run(tree.name(), func(t *testing.T) {
				t.Parallel()
				queue := make(chan routesWrite, len(writes))
				for _, write := range writes {
					queue <- write
				}
				close(queue)
				var lanes sync.WaitGroup
				for _, l := range tree.lanes {
					l.before = ""
					lanes.Go(func() {
						for write := range queue {
							t.Run(write.name, func(t *testing.T) {
								l.ready(t)
								l.run(t, write)
							})
						}
					})
				}
				lanes.Wait()
				if last {
					for _, l := range tree.lanes {
						l.retire(t)
					}
					tree.retire(t)
				}
			})
		}
	})
}

func (s *boundariesRun) routesCreationScope(t *testing.T) {
	t.Helper()
	if !s.r.dispatch.stop() {
		t.Fatalf("stop Dispatch to turn issue-create enforcement on")
	}
	s.r.dispatch.env = append(s.r.dispatch.env, "DISPATCH_ISSUE_CREATE_SCOPE=on")
	s.r.dispatch.start()
}

func (s *boundariesRun) routesPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(s.r.dispatch.database)
	if err != nil {
		t.Fatalf("read the scratch Dispatch database address: %v", err)
	}
	config.MaxConns = 48
	db, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	t.Cleanup(db.Close)
	return db
}

type routesKept struct {
	s       *boundariesRun
	db      *pgxpool.Pool
	child   string
	holders []map[string]any
}

func (s *boundariesRun) routesKeep(t *testing.T, db *pgxpool.Pool) *routesKept {
	t.Helper()
	k := &routesKept{s: s, db: db}
	k.child = routesRow(t, db, s.child)
	k.holders = s.routesHolders(t, s.root)
	return k
}

func (k *routesKept) require(t *testing.T) {
	t.Helper()
	if now := routesRow(t, k.db, k.s.child); now != k.child {
		t.Errorf("the write routes changed the existing child %s: before %s, after %s", k.s.child, k.child, now)
	}
	if now := k.s.routesHolders(t, k.s.root); !reflect.DeepEqual(now, k.holders) {
		t.Errorf("the role holders of %s are %v after the write routes, want the %v they had before", k.s.root, now, k.holders)
	}
}

func routesRow(t *testing.T, db *pgxpool.Pool, key string) string {
	t.Helper()
	var row string
	if err := db.QueryRow(t.Context(), `select jsonb_build_object('status', i.status, 'parent', i.parent_key, 'labels', i.labels,
		'project', i.project_key, 'events', (select count(*) from events e where e.issue_key = i.key))::text from issues i where i.key = $1`, key).Scan(&row); err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return row
}

func (s *boundariesRun) routesHolders(t *testing.T, issue string) []map[string]any {
	t.Helper()
	var set struct {
		Holders []struct {
			Role      string `json:"role"`
			Session   string `json:"session"`
			Claim     string `json:"claim"`
			WorksStep bool   `json:"works_step"`
		} `json:"holders"`
	}
	s.read(t, "/api/v2/issues/"+issue+"/role-holder-session-set", &set)
	holders := []map[string]any{}
	for _, h := range set.Holders {
		entry := map[string]any{"role": h.Role, "session": h.Session}
		if h.Claim != "" {
			entry["claim"], entry["works_step"] = h.Claim, h.WorksStep
		}
		holders = append(holders, entry)
	}
	return holders
}

func (s *boundariesRun) routesCredential(t *testing.T, transport http.RoundTripper, session, project, scope string) routesSend {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().store(ciphertest.Introspection{
		Active: true, Session: session, Person: scratchBrokerOperator, ProjectScope: "named", Projects: []string{project},
		Scope: scope, ClientID: "dispatch-token-exchange", Thumbprint: keyThumbprint(t, key), ExpiresAt: time.Now().Add(time.Hour).Unix(),
	})
	client := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, transport)}
	return func(t *testing.T, method, path string, body map[string]any) (int, []byte) {
		t.Helper()
		return dispatchAnswerWithClient(t, client, s.r.dispatch.base, method, path, body, func(request *http.Request) {
			request.Header.Set("Authorization", "DPoP "+token)
		})
	}
}

func (s *boundariesRun) routesPerson(transport http.RoundTripper) routesSend {
	client := &http.Client{Timeout: 10 * time.Second, Transport: transport}
	return func(t *testing.T, method, path string, body map[string]any) (int, []byte) {
		t.Helper()
		var sent any
		if body != nil {
			sent = body
		}
		return dispatchAnswerWithClient(t, client, s.r.dispatch.base, method, path, sent, func(request *http.Request) {
			request.Header.Set("X-Dispatch-User", boundariesPerson)
		})
	}
}

func routesMust(t *testing.T, what string, status int, answer []byte, into any) {
	t.Helper()
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("%s = %d %s", what, status, answerNote(answer))
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			t.Fatalf("decode %s: %v", what, err)
		}
	}
}

func (s *boundariesRun) routesTreeOf(t *testing.T, db *pgxpool.Pool, transport http.RoundTripper, project, other string, listed bool) *routesTree {
	t.Helper()
	named, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatalf("name the claim project of %s: %v", project, err)
	}
	tree := &routesTree{s: s, db: db, transport: transport, project: project, other: other, listed: listed, claimProject: named,
		person: s.routesPerson(transport), daemon: s.routesCredential(t, transport, dispatch.DaemonSession(project), project, "legion-status")}
	if listed {
		tree.root, tree.away = s.root, s.unrelated
		held := s.routesHolders(t, s.root)
		tree.publish(t, s.root, append(held, map[string]any{"role": "implementer", "session": routesWorker})...)
	} else {
		tree.root = tree.issue(t, "A root of the outside project", "", "in_progress", true)
		tree.publish(t, tree.root,
			map[string]any{"role": "architect", "session": s.architect.session},
			map[string]any{"role": "implementer", "session": routesWorker})
		tree.away = tree.issue(t, "Another root of the outside project", "", "in_progress", true)
		tree.publish(t, tree.away, map[string]any{"role": "architect", "session": s.unrelatedArchitect.session})
	}
	tree.writers = tree.writersOf(t)
	tree.creator = routesWriter{role: routesCreatorRole, name: "a session holding issue-create in the project",
		send: s.routesCredential(t, transport, routesCreator, project, "issue-create")}
	for range routesLanes {
		tree.lanes = append(tree.lanes, &routesLane{tree: tree})
	}
	return tree
}

func (tree *routesTree) name() string {
	if tree.listed {
		return "the project the parent-status rule lists"
	}
	return "the project the parent-status rule does not list"
}

func (tree *routesTree) issue(t *testing.T, title, parent, status string, legion bool) string {
	t.Helper()
	body := map[string]any{"project": tree.project, "title": title, "force": true}
	if legion {
		body["labels"] = []string{"legion"}
	}
	if parent != "" {
		body["parent"] = parent
	}
	var created scratchIssue
	code, answer := tree.person(t, http.MethodPost, "/api/v2/issues", body)
	routesMust(t, "the person creates "+title, code, answer, &created)
	if status != created.Status {
		code, answer = tree.person(t, http.MethodPatch, "/api/v2/issues/"+created.Key, map[string]any{"status": status})
		routesMust(t, "the person moves "+created.Key+" to "+status, code, answer, nil)
	}
	return created.Key
}

func (tree *routesTree) publish(t *testing.T, issue string, holders ...map[string]any) {
	t.Helper()
	code, answer := tree.daemon(t, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set", map[string]any{"holders": holders})
	routesMust(t, "the daemon of "+tree.project+" publishes the role holders of "+issue, code, answer, nil)
}

func (tree *routesTree) custody(t *testing.T, issue string) {
	t.Helper()
	token, err := claim.NewToken(tree.claimProject, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("name the claim of %s's implementer: %v", issue, err)
	}
	tree.publish(t, issue, map[string]any{"role": "implementer", "session": routesHolder, "claim": string(token), "works_step": true})
}

func (tree *routesTree) writersOf(t *testing.T) []routesWriter {
	t.Helper()
	s, project, other, transport := tree.s, tree.project, tree.other, tree.transport
	return []routesWriter{
		{role: routesUnproven, name: "the shared token naming the managing architect", send: func(t *testing.T, method, path string, body map[string]any) (int, []byte) {
			named := maps.Clone(body)
			named["actor"] = map[string]string{"kind": "session", "id": s.architect.session}
			return dispatchAnswerWith(t, s.r.dispatch.base, method, path, named, bearing(scratchAgentToken))
		}},
		{role: routesArchitect, name: "the managing architect", send: s.routesCredential(t, transport, s.architect.session, project, "")},
		{role: routesPerson, name: "a person", send: tree.person},
		{role: routesController, name: "the project's controller", send: s.routesCredential(t, transport, s.controllers[project], project, "")},
		{role: routesUnrelated, name: "the architect of another tree", send: s.routesCredential(t, transport, s.unrelatedArchitect.session, project, "")},
		{role: routesWorkerRole, name: "an implementer of the root", send: s.routesCredential(t, transport, routesWorker, project, "")},
		{role: routesHolderRole, name: "the holder of the child's task alone", send: s.routesCredential(t, transport, routesHolder, project, "")},
		{role: routesOtherController, name: "the controller of the other project", send: s.routesCredential(t, transport, s.controllers[other], other, "")},
	}
}

func (tree *routesTree) openCreate(t *testing.T) {
	t.Helper()
	var created scratchIssue
	code, answer := tree.writers[5].send(t, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": tree.project, "title": "An issue filed while issue creation is open", "force": true})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Errorf("an implementer of %s files an issue while issue creation is open = %d %s, want it taken", tree.root, code, answerNote(answer))
		return
	}
	routesMust(t, "an implementer files an issue", code, answer, &created)
	code, answer = tree.person(t, http.MethodPatch, "/api/v2/issues/"+created.Key, map[string]any{"status": "done"})
	routesMust(t, "the person closes "+created.Key, code, answer, nil)
}

func (tree *routesTree) retire(t *testing.T) {
	t.Helper()
	s := tree.s
	if tree.listed {
		held := s.routesHolders(t, tree.root)
		if !slices.ContainsFunc(held, func(h map[string]any) bool { return h["session"] == routesWorker }) {
			t.Errorf("the implementer of %s was no longer published at the end of the matrix: %v", tree.root, held)
		}
		kept := slices.DeleteFunc(held, func(h map[string]any) bool { return h["session"] == routesWorker })
		tree.publish(t, tree.root, kept...)
		return
	}
	for _, key := range []string{tree.root, tree.away} {
		code, answer := tree.person(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": "done"})
		routesMust(t, "the person closes "+key, code, answer, nil)
	}
}

func (l *routesLane) keys() []string {
	var keys []string
	for _, key := range []string{l.child, l.target, l.sibling, l.grand} {
		if key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

func (l *routesLane) working(t *testing.T) string {
	t.Helper()
	tree := l.tree
	child := tree.issue(t, "A working child of the route matrix", tree.root, "in_progress", false)
	tree.custody(t, child)
	l.baseline[child] = l.place(t, child)
	return child
}

func (l *routesLane) ready(t *testing.T) {
	t.Helper()
	if l.baseline != nil {
		return
	}
	tree := l.tree
	l.baseline = map[string]routesPlace{}
	l.child = l.working(t)
	l.target = tree.issue(t, "A waiting child of the route matrix", tree.root, "triage", false)
	l.sibling = tree.issue(t, "A waiting child of the route matrix", tree.root, "triage", false)
	tree.custody(t, l.sibling)
	l.grand = tree.issue(t, "A grandchild of the route matrix", l.sibling, "triage", false)
	for _, key := range []string{l.target, l.sibling, l.grand} {
		l.baseline[key] = l.place(t, key)
	}
}

func (l *routesLane) place(t *testing.T, key string) routesPlace {
	t.Helper()
	var p routesPlace
	if err := l.tree.db.QueryRow(t.Context(), `select status, parent_key from issues where key = $1`, key).Scan(&p.Status, &p.Parent); err != nil {
		t.Fatalf("read the status and parent of %s: %v", key, err)
	}
	return p
}

func (l *routesLane) requirePlace(t *testing.T, key, status, parent string) {
	t.Helper()
	p := l.place(t, key)
	got := ""
	if p.Parent != nil {
		got = *p.Parent
	}
	if p.Status != status || got != parent {
		t.Errorf("%s stands %s under %q after the write, want %s under %q", key, p.Status, got, status, parent)
	}
}

func (l *routesLane) snapshot(t *testing.T) string {
	t.Helper()
	var snap string
	if err := l.tree.db.QueryRow(t.Context(), `select jsonb_build_object(
			'issues', (select jsonb_agg(jsonb_build_array(to_jsonb(i), (select count(*) from events e where e.issue_key = i.key)) order by i.key)
				from issues i where i.key = any($1)),
			'under', (select count(*) from issues where parent_key = any($1) and not key = any($1)),
			'roots', (select jsonb_agg(jsonb_build_array(key, status, parent_key) order by key) from issues where key = any($2)))::text`,
		l.keys(), []string{l.tree.root, l.tree.away}).Scan(&snap); err != nil {
		t.Fatalf("read the issues %v: %v", l.keys(), err)
	}
	return snap
}

func (l *routesLane) lastSeq(t *testing.T, key string) int64 {
	t.Helper()
	var seq int64
	if err := l.tree.db.QueryRow(t.Context(), `select last_seq from issues where key = $1`, key).Scan(&seq); err != nil {
		t.Fatalf("read the sequence of %s: %v", key, err)
	}
	return seq
}

func (l *routesLane) restore(t *testing.T) {
	t.Helper()
	tree := l.tree
	rows, err := tree.db.Query(t.Context(), `select key from issues where parent_key = any($1) and not key = any($1) order by key`, l.keys())
	if err != nil {
		t.Fatalf("read the issues made under %v: %v", l.keys(), err)
	}
	made, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the issues made under %v: %v", l.keys(), err)
	}
	for _, key := range made {
		code, answer := tree.person(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"parent": nil, "status": "done"})
		routesMust(t, "the person takes "+key+" out of the tree and closes it", code, answer, nil)
	}
	if l.child != "" && l.place(t, l.child).Status == "done" {
		l.child = l.working(t)
	}
	for _, key := range l.keys() {
		want, now := l.baseline[key], l.place(t, key)
		if reflect.DeepEqual(want, now) {
			continue
		}
		body := map[string]any{"status": want.Status, "parent": want.Parent}
		code, answer := tree.person(t, http.MethodPatch, "/api/v2/issues/"+key, body)
		routesMust(t, fmt.Sprintf("the person puts %s back to %v", key, body), code, answer, nil)
	}
}

func (l *routesLane) run(t *testing.T, write routesWrite) {
	writers := l.tree.writers
	if write.kind == routesCreateKind {
		writers = append(slices.Clone(writers), l.tree.creator)
	}
	if l.before == "" {
		l.before = l.snapshot(t)
	}
	for _, w := range writers {
		t.Run(w.name, func(t *testing.T) {
			code, answer := write.send(t, l, w)
			if slices.Contains(write.allowed, w.role) {
				if code != http.StatusOK && code != http.StatusCreated {
					t.Errorf("%s by %s = %d %s, want it taken", write.name, w.name, code, answerNote(answer))
				} else {
					write.effect(t, l)
				}
				l.restore(t)
				l.before = l.snapshot(t)
				return
			}
			if code != http.StatusForbidden || refusalCode(answer) != write.code || !strings.Contains(strings.ToLower(string(answer)), write.reason) {
				t.Errorf("%s by %s = %d %s; want 403 %s naming %q", write.name, w.name, code, answerNote(answer), write.code, write.reason)
			}
			after := l.snapshot(t)
			if after != l.before {
				t.Errorf("the refused write changed the issues of %s: before %s, after %s", write.name, l.before, after)
				l.restore(t)
				after = l.snapshot(t)
			}
			l.before = after
		})
	}
}

func (l *routesLane) retire(t *testing.T) {
	t.Helper()
	for _, key := range []string{l.grand, l.sibling, l.child, l.target} {
		if key == "" {
			continue
		}
		code, answer := l.tree.person(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"parent": nil, "status": "done"})
		routesMust(t, "the person takes "+key+" out of the tree and closes it", code, answer, nil)
	}
}

func routesStatusWrites() []routesWrite {
	var writes []routesWrite
	managers := []routesRole{routesPerson, routesController}
	for _, status := range []string{"backlog", "icebox", "triage", "done"} {
		allowed := managers
		if status == "backlog" {
			allowed = append(slices.Clone(managers), routesArchitect)
		}
		for _, route := range routesStatusRoutes {
			writes = append(writes, routesWrite{
				name: status + " of the working child on " + route.name, kind: routesStatusKind, allowed: allowed,
				code: "STATUS_WRITE_NOT_PERMITTED", reason: routesStatusRefusal,
				send: func(t *testing.T, l *routesLane, w routesWriter) (int, []byte) {
					body := map[string]any{"status": status}
					if route.state {
						body = map[string]any{"state": status}
					}
					if route.cascade {
						body["include_children"] = true
					}
					if route.marked {
						body["expected_sequence"] = l.lastSeq(t, l.child)
						body["write_id"] = uuid.NewString()
					}
					return w.send(t, route.method, "/api/"+route.version+"/issues/"+l.child+route.suffix, body)
				},
				effect: func(t *testing.T, l *routesLane) { l.requirePlace(t, l.child, status, l.tree.root) },
			})
		}
	}
	return writes
}

func routesParentWrites() []routesWrite {
	var writes []routesWrite
	managers := []routesRole{routesPerson, routesController}
	move := func(what, version string, allowed []routesRole, parent func(*routesLane) *string) routesWrite {
		return routesWrite{
			name: what + " on PATCH /api/" + version + "/issues/{key}", kind: routesMoveKind, allowed: allowed,
			code: "STATUS_WRITE_NOT_PERMITTED", reason: routesStatusRefusal,
			send: func(t *testing.T, l *routesLane, w routesWriter) (int, []byte) {
				return w.send(t, http.MethodPatch, "/api/"+version+"/issues/"+l.child, map[string]any{"parent": parent(l)})
			},
			effect: func(t *testing.T, l *routesLane) {
				want := ""
				if p := parent(l); p != nil {
					want = *p
				}
				l.requirePlace(t, l.child, "in_progress", want)
			},
		}
	}
	for _, version := range []string{"v1", "v2"} {
		writes = append(writes,
			move("the working child's parent cleared", version, managers, func(*routesLane) *string { return nil }),
			move("the working child moved under another child of its root", version, append(slices.Clone(managers), routesArchitect),
				func(l *routesLane) *string { return &l.target }),
			move("the working child moved under another tree's root", version, managers, func(l *routesLane) *string { return &l.tree.away }))
	}
	unlink := func(name, method, version, suffix string, body func(status string) map[string]any) routesWrite {
		return routesWrite{
			name: "the open children taken off their parent on " + name, kind: routesUnlinkKind, allowed: managers,
			code: "STATUS_WRITE_NOT_PERMITTED", reason: routesStatusRefusal,
			send: func(t *testing.T, l *routesLane, w routesWriter) (int, []byte) {
				return w.send(t, method, "/api/"+version+"/issues/"+l.sibling+suffix, body(l.baseline[l.sibling].Status))
			},
			effect: func(t *testing.T, l *routesLane) {
				l.requirePlace(t, l.grand, l.baseline[l.grand].Status, "")
				l.requirePlace(t, l.sibling, l.baseline[l.sibling].Status, l.tree.root)
			},
		}
	}
	return append(writes,
		unlink("POST /api/v1/issues/{key}/status-change", http.MethodPost, "v1", "/status-change",
			func(status string) map[string]any { return map[string]any{"status": status, "unlink_children": true} }),
		unlink("PATCH /api/v2/issues/{key}", http.MethodPatch, "v2", "",
			func(status string) map[string]any { return map[string]any{"status": status, "unlink_children": true} }),
		unlink("PUT /api/v2/issues/{key}/state", http.MethodPut, "v2", "/state",
			func(status string) map[string]any { return map[string]any{"state": status, "unlink_children": true} }))
}

func routesCreateWrites() []routesWrite {
	var writes []routesWrite
	for _, version := range []string{"v1", "v2"} {
		writes = append(writes, routesWrite{
			name: "a new issue under the working child on POST /api/" + version + "/issues", kind: routesCreateKind,
			allowed: []routesRole{routesPerson, routesCreatorRole}, code: "ISSUE_CREATE_SCOPE_REQUIRED", reason: "issue-create",
			send: func(t *testing.T, l *routesLane, w routesWriter) (int, []byte) {
				return w.send(t, http.MethodPost, "/api/"+version+"/issues", map[string]any{"project": l.tree.project, "parent": l.child,
					"title": "A new issue of the route matrix " + uuid.NewString()[:8], "force": true})
			},
			effect: func(t *testing.T, l *routesLane) {
				var made int
				if err := l.tree.db.QueryRow(t.Context(), `select count(*) from issues where parent_key = $1`, l.child).Scan(&made); err != nil {
					t.Fatalf("count the issues under %s: %v", l.child, err)
				}
				if made != 1 {
					t.Errorf("%s holds %d issues after the create, want 1", l.child, made)
				}
			},
		})
	}
	return writes
}
