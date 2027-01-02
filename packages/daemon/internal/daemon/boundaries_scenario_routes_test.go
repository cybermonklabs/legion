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
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

type routesWriter struct {
	role routesRole
	name string
	send func(t *testing.T, method, path string, body map[string]any) (int, []byte)
}

type routesPlace struct {
	Status string
	Parent *string
}

type routesTree struct {
	s                           *boundariesRun
	project, other              string
	listed                      bool
	root, child, sibling, grand string
	away                        string
	db                          *pgx.Conn
	baseline                    map[string]routesPlace
}

type routesWrite struct {
	name         string
	allowed      []routesRole
	code, reason string
	send         func(t *testing.T, tree *routesTree, w routesWriter) (int, []byte)
	effect       func(t *testing.T, tree *routesTree)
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

const routesStatusRefusal = "only a person or the project's controller"

func (s *boundariesRun) routes(t *testing.T) {
	keep := s.routesKeep(t)
	trees := []*routesTree{
		s.routesTreeOf(t, s.project, s.other, true),
		s.routesTreeOf(t, s.other, s.project, false),
	}
	s.routesEach(t, "each parent write while issue creation is open", trees, routesParentWrites())
	t.Run("an implementer files a child while issue creation is open", func(t *testing.T) {
		for _, tree := range trees {
			tree.openCreate(t)
		}
	})
	s.routesCreationScope(t)
	s.routesEach(t, "each write in each project", trees, slices.Concat(routesStatusWrites(), routesParentWrites(), routesCreateWrites()))
	for _, tree := range trees {
		tree.retire(t)
	}
	keep.require(t)
}

func (s *boundariesRun) routesEach(t *testing.T, name string, trees []*routesTree, writes []routesWrite) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		for _, tree := range trees {
			t.Run(tree.name(), func(t *testing.T) {
				t.Parallel()
				tree.run(t, writes)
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

func (tree *routesTree) openCreate(t *testing.T) {
	t.Helper()
	code, answer := tree.s.as(t, routesWorker, tree.project, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": tree.project, "parent": tree.child, "title": "A child filed while issue creation is open", "force": true})
	if code != http.StatusCreated && code != http.StatusOK {
		t.Errorf("an implementer of %s files a child of %s while issue creation is open = %d %s, want it taken", tree.root, tree.child, code, answerNote(answer))
	}
	tree.restore(t)
}

type routesKept struct {
	s       *boundariesRun
	db      *pgx.Conn
	child   string
	holders []map[string]any
}

func (s *boundariesRun) routesConn(t *testing.T) *pgx.Conn {
	t.Helper()
	db, err := pgx.Connect(t.Context(), s.r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close(testwait.Context(t)) })
	return db
}

func (s *boundariesRun) routesKeep(t *testing.T) *routesKept {
	t.Helper()
	k := &routesKept{s: s, db: s.routesConn(t)}
	k.child = routesRow(t, k.db, s.child)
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

func routesRow(t *testing.T, db *pgx.Conn, key string) string {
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

func (s *boundariesRun) routesDaemon(t *testing.T, project, method, path string, body any) (int, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(dispatch.DaemonSession(project), project, true, keyThumbprint(t, key))
	client := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	return dispatchAnswerWithClient(t, client, s.r.dispatch.base, method, path, body, func(request *http.Request) {
		request.Header.Set("Authorization", "DPoP "+token)
	})
}

func (s *boundariesRun) routesCreatorOf(t *testing.T, project, method, path string, body any) (int, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().store(ciphertest.Introspection{
		Active: true, Session: routesCreator, Person: scratchBrokerOperator, ProjectScope: "named", Projects: []string{project},
		Scope: "issue-create", ClientID: "dispatch-token-exchange", Thumbprint: keyThumbprint(t, key), ExpiresAt: time.Now().Add(time.Hour).Unix(),
	})
	client := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	return dispatchAnswerWithClient(t, client, s.r.dispatch.base, method, path, body, func(request *http.Request) {
		request.Header.Set("Authorization", "DPoP "+token)
	})
}

func (s *boundariesRun) routesMust(t *testing.T, what string, status int, answer []byte, into any) {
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

func (s *boundariesRun) routesIssue(t *testing.T, project, title, parent, status string, legion bool) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	if legion {
		body["labels"] = []string{"legion"}
	}
	if parent != "" {
		body["parent"] = parent
	}
	var created scratchIssue
	code, answer := s.person(t, http.MethodPost, "/api/v2/issues", body)
	s.routesMust(t, "the person creates "+title, code, answer, &created)
	if status != created.Status {
		code, answer = s.person(t, http.MethodPatch, "/api/v2/issues/"+created.Key, map[string]any{"status": status})
		s.routesMust(t, "the person moves "+created.Key+" to "+status, code, answer, nil)
	}
	return created.Key
}

func (s *boundariesRun) routesPublish(t *testing.T, project, issue string, holders ...map[string]any) {
	t.Helper()
	code, answer := s.routesDaemon(t, project, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set", map[string]any{"holders": holders})
	s.routesMust(t, "the daemon of "+project+" publishes the role holders of "+issue, code, answer, nil)
}

func (s *boundariesRun) routesTreeOf(t *testing.T, project, other string, listed bool) *routesTree {
	t.Helper()
	tree := &routesTree{s: s, project: project, other: other, listed: listed, db: s.routesConn(t)}
	if listed {
		tree.root, tree.away = s.root, s.unrelated
		held := s.routesHolders(t, s.root)
		s.routesPublish(t, project, s.root, append(held, map[string]any{"role": "implementer", "session": routesWorker})...)
	} else {
		tree.root = s.routesIssue(t, project, "A root of the outside project", "", "in_progress", true)
		s.routesPublish(t, project, tree.root,
			map[string]any{"role": "architect", "session": s.architect.session},
			map[string]any{"role": "implementer", "session": routesWorker})
		tree.away = s.routesIssue(t, project, "Another root of the outside project", "", "in_progress", true)
		s.routesPublish(t, project, tree.away, map[string]any{"role": "architect", "session": s.unrelatedArchitect.session})
	}
	tree.child = tree.working(t)
	tree.sibling = s.routesIssue(t, project, "A waiting child of the route matrix", tree.root, "triage", false)
	tree.grand = s.routesIssue(t, project, "A grandchild of the route matrix", tree.sibling, "triage", false)
	tree.baseline = map[string]routesPlace{}
	for _, key := range []string{tree.child, tree.sibling, tree.grand} {
		tree.baseline[key] = tree.place(t, key)
	}
	return tree
}

func (tree *routesTree) working(t *testing.T) string {
	t.Helper()
	s, project := tree.s, tree.project
	child := s.routesIssue(t, project, "A working child of the route matrix", tree.root, "in_progress", false)
	named, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatalf("name the claim project of %s: %v", project, err)
	}
	token, err := claim.NewToken(named, child, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("name the claim of %s's implementer: %v", child, err)
	}
	s.routesPublish(t, project, child, map[string]any{"role": "implementer", "session": routesHolder, "claim": string(token), "works_step": true})
	if tree.baseline != nil {
		tree.baseline[child] = tree.place(t, child)
	}
	return child
}

func (tree *routesTree) name() string {
	if tree.listed {
		return "the project the parent-status rule lists"
	}
	return "the project the parent-status rule does not list"
}

func (tree *routesTree) place(t *testing.T, key string) routesPlace {
	t.Helper()
	var p routesPlace
	if err := tree.db.QueryRow(t.Context(), `select status, parent_key from issues where key = $1`, key).Scan(&p.Status, &p.Parent); err != nil {
		t.Fatalf("read the status and parent of %s: %v", key, err)
	}
	return p
}

func (tree *routesTree) requirePlace(t *testing.T, key, status, parent string) {
	t.Helper()
	p := tree.place(t, key)
	got := ""
	if p.Parent != nil {
		got = *p.Parent
	}
	if p.Status != status || got != parent {
		t.Errorf("%s stands %s under %q after the write, want %s under %q", key, p.Status, got, status, parent)
	}
}

func (tree *routesTree) snapshot(t *testing.T) string {
	t.Helper()
	var snap string
	if err := tree.db.QueryRow(t.Context(), `select jsonb_build_object(
			'issues', (select jsonb_agg(jsonb_build_array(to_jsonb(i), (select count(*) from events e where e.issue_key = i.key)) order by i.key)
				from issues i where i.key = any($1)),
			'in_project', (select count(*) from issues where project_key = $2))::text`,
		[]string{tree.root, tree.child, tree.sibling, tree.grand, tree.away}, tree.project).Scan(&snap); err != nil {
		t.Fatalf("read the tree of %s: %v", tree.root, err)
	}
	return snap
}

func (tree *routesTree) lastSeq(t *testing.T, key string) int64 {
	t.Helper()
	var seq int64
	if err := tree.db.QueryRow(t.Context(), `select last_seq from issues where key = $1`, key).Scan(&seq); err != nil {
		t.Fatalf("read the sequence of %s: %v", key, err)
	}
	return seq
}

func (tree *routesTree) restore(t *testing.T) {
	t.Helper()
	s := tree.s
	rows, err := tree.db.Query(t.Context(), `select key from issues where parent_key = any($1) and not key = any($1) order by key`,
		[]string{tree.child, tree.sibling, tree.grand})
	if err != nil {
		t.Fatalf("read the issues made under the tree: %v", err)
	}
	made, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the issues made under the tree: %v", err)
	}
	for _, key := range made {
		code, answer := s.person(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"parent": nil, "status": "done"})
		s.routesMust(t, "the person takes "+key+" out of the tree and closes it", code, answer, nil)
	}
	if tree.place(t, tree.child).Status == "done" {
		tree.child = tree.working(t)
	}
	for _, key := range []string{tree.child, tree.sibling, tree.grand} {
		want, now := tree.baseline[key], tree.place(t, key)
		if reflect.DeepEqual(want, now) {
			continue
		}
		body := map[string]any{"status": want.Status, "parent": want.Parent}
		code, answer := s.person(t, http.MethodPatch, "/api/v2/issues/"+key, body)
		s.routesMust(t, fmt.Sprintf("the person puts %s back to %v", key, body), code, answer, nil)
	}
}

func (tree *routesTree) writers(t *testing.T) []routesWriter {
	s, project, other := tree.s, tree.project, tree.other
	as := func(session, scope string) func(*testing.T, string, string, map[string]any) (int, []byte) {
		return func(t *testing.T, method, path string, body map[string]any) (int, []byte) {
			return s.as(t, session, scope, method, path, body)
		}
	}
	return []routesWriter{
		{role: routesUnproven, name: "the shared token naming the managing architect", send: func(t *testing.T, method, path string, body map[string]any) (int, []byte) {
			named := maps.Clone(body)
			named["actor"] = map[string]string{"kind": "session", "id": s.architect.session}
			return dispatchAnswerWith(t, s.r.dispatch.base, method, path, named, bearing(scratchAgentToken))
		}},
		{role: routesArchitect, name: "the managing architect", send: as(s.architect.session, project)},
		{role: routesPerson, name: "a person", send: func(t *testing.T, method, path string, body map[string]any) (int, []byte) {
			return s.person(t, method, path, body)
		}},
		{role: routesController, name: "the project's controller", send: as(s.controllers[project], project)},
		{role: routesUnrelated, name: "the architect of another tree", send: as(s.unrelatedArchitect.session, project)},
		{role: routesWorkerRole, name: "an implementer of the root", send: as(routesWorker, project)},
		{role: routesHolderRole, name: "the holder of the child's task alone", send: as(routesHolder, project)},
		{role: routesOtherController, name: "the controller of the other project", send: as(s.controllers[other], other)},
	}
}

func (tree *routesTree) creator() routesWriter {
	s, project := tree.s, tree.project
	return routesWriter{role: routesCreatorRole, name: "a session holding issue-create in the project", send: func(t *testing.T, method, path string, body map[string]any) (int, []byte) {
		return s.routesCreatorOf(t, project, method, path, body)
	}}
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
				name: status + " of the working child on " + route.name, allowed: allowed,
				code: "STATUS_WRITE_NOT_PERMITTED", reason: routesStatusRefusal,
				send: func(t *testing.T, tree *routesTree, w routesWriter) (int, []byte) {
					body := map[string]any{"status": status}
					if route.state {
						body = map[string]any{"state": status}
					}
					if route.cascade {
						body["include_children"] = true
					}
					if route.marked {
						body["expected_sequence"] = tree.lastSeq(t, tree.child)
						body["write_id"] = uuid.NewString()
					}
					return w.send(t, route.method, "/api/"+route.version+"/issues/"+tree.child+route.suffix, body)
				},
				effect: func(t *testing.T, tree *routesTree) { tree.requirePlace(t, tree.child, status, tree.root) },
			})
		}
	}
	return writes
}

func routesParentWrites() []routesWrite {
	var writes []routesWrite
	managers := []routesRole{routesPerson, routesController}
	move := func(what, version string, allowed []routesRole, parent func(*routesTree) *string) routesWrite {
		return routesWrite{
			name: what + " on PATCH /api/" + version + "/issues/{key}", allowed: allowed,
			code: "STATUS_WRITE_NOT_PERMITTED", reason: routesStatusRefusal,
			send: func(t *testing.T, tree *routesTree, w routesWriter) (int, []byte) {
				return w.send(t, http.MethodPatch, "/api/"+version+"/issues/"+tree.child, map[string]any{"parent": parent(tree)})
			},
			effect: func(t *testing.T, tree *routesTree) {
				want := ""
				if p := parent(tree); p != nil {
					want = *p
				}
				tree.requirePlace(t, tree.child, "in_progress", want)
			},
		}
	}
	for _, version := range []string{"v1", "v2"} {
		writes = append(writes,
			move("the working child's parent cleared", version, managers, func(*routesTree) *string { return nil }),
			move("the working child moved under another child of its root", version, append(slices.Clone(managers), routesArchitect),
				func(tree *routesTree) *string { return &tree.sibling }),
			move("the working child moved under another tree's root", version, managers, func(tree *routesTree) *string { return &tree.away }))
	}
	unlink := func(name, method string, path func(*routesTree) string, body func(status string) map[string]any) routesWrite {
		return routesWrite{
			name: "the open children taken off their parent on " + name, allowed: managers,
			code: "STATUS_WRITE_NOT_PERMITTED", reason: routesStatusRefusal,
			send: func(t *testing.T, tree *routesTree, w routesWriter) (int, []byte) {
				return w.send(t, method, path(tree), body(tree.baseline[tree.sibling].Status))
			},
			effect: func(t *testing.T, tree *routesTree) {
				tree.requirePlace(t, tree.grand, tree.baseline[tree.grand].Status, "")
				tree.requirePlace(t, tree.sibling, tree.baseline[tree.sibling].Status, tree.root)
			},
		}
	}
	writes = append(writes,
		unlink("POST /api/v1/issues/{key}/status-change", http.MethodPost, func(tree *routesTree) string { return "/api/v1/issues/" + tree.sibling + "/status-change" },
			func(status string) map[string]any { return map[string]any{"status": status, "unlink_children": true} }),
		unlink("PATCH /api/v2/issues/{key}", http.MethodPatch, func(tree *routesTree) string { return "/api/v2/issues/" + tree.sibling },
			func(status string) map[string]any { return map[string]any{"status": status, "unlink_children": true} }),
		unlink("PUT /api/v2/issues/{key}/state", http.MethodPut, func(tree *routesTree) string { return "/api/v2/issues/" + tree.sibling + "/state" },
			func(status string) map[string]any { return map[string]any{"state": status, "unlink_children": true} }))
	return writes
}

func routesCreateWrites() []routesWrite {
	var writes []routesWrite
	for _, version := range []string{"v1", "v2"} {
		writes = append(writes, routesWrite{
			name: "a new issue under the working child on POST /api/" + version + "/issues", allowed: []routesRole{routesPerson, routesCreatorRole},
			code: "ISSUE_CREATE_SCOPE_REQUIRED", reason: "issue-create",
			send: func(t *testing.T, tree *routesTree, w routesWriter) (int, []byte) {
				return w.send(t, http.MethodPost, "/api/"+version+"/issues", map[string]any{"project": tree.project, "parent": tree.child,
					"title": "A new issue of the route matrix " + uuid.NewString()[:8], "force": true})
			},
			effect: func(t *testing.T, tree *routesTree) {
				var made int
				if err := tree.db.QueryRow(t.Context(), `select count(*) from issues where parent_key = $1`, tree.child).Scan(&made); err != nil {
					t.Fatalf("count the issues under %s: %v", tree.child, err)
				}
				if made != 1 {
					t.Errorf("%s holds %d issues after the create, want 1", tree.child, made)
				}
			},
		})
	}
	return writes
}

func (tree *routesTree) run(t *testing.T, writes []routesWrite) {
	writers := tree.writers(t)
	for _, write := range writes {
		each := writers
		if write.code == "ISSUE_CREATE_SCOPE_REQUIRED" {
			each = append(slices.Clone(writers), tree.creator())
		}
		for _, w := range each {
			t.Run(write.name+"/"+w.name, func(t *testing.T) {
				before := tree.snapshot(t)
				code, answer := write.send(t, tree, w)
				if slices.Contains(write.allowed, w.role) {
					if code != http.StatusOK && code != http.StatusCreated {
						t.Errorf("%s by %s = %d %s, want it taken", write.name, w.name, code, answerNote(answer))
					} else {
						write.effect(t, tree)
					}
					tree.restore(t)
					return
				}
				if code != http.StatusForbidden || refusalCode(answer) != write.code || !strings.Contains(strings.ToLower(string(answer)), write.reason) {
					t.Errorf("%s by %s = %d %s; want 403 %s naming %q", write.name, w.name, code, answerNote(answer), write.code, write.reason)
				}
				if after := tree.snapshot(t); after != before {
					t.Errorf("the refused write changed the tree of %s: before %s, after %s", tree.root, before, after)
					tree.restore(t)
				}
			})
		}
	}
}

func (tree *routesTree) retire(t *testing.T) {
	t.Helper()
	s := tree.s
	for _, key := range []string{tree.grand, tree.sibling, tree.child} {
		code, answer := s.person(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"parent": nil, "status": "done"})
		s.routesMust(t, "the person takes "+key+" out of the tree and closes it", code, answer, nil)
	}
	if tree.listed {
		held := s.routesHolders(t, tree.root)
		if !slices.ContainsFunc(held, func(h map[string]any) bool { return h["session"] == routesWorker }) {
			t.Errorf("the implementer of %s was no longer published at the end of the matrix: %v", tree.root, held)
		}
		kept := slices.DeleteFunc(held, func(h map[string]any) bool { return h["session"] == routesWorker })
		s.routesPublish(t, tree.project, tree.root, kept...)
		return
	}
	for _, key := range []string{tree.root, tree.away} {
		code, answer := s.person(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": "done"})
		s.routesMust(t, "the person closes "+key, code, answer, nil)
	}
}
