package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestParentRuleDispatchCheck is the Dispatch half of v-parent-rule. It checks which writes
// each project accepts, the atomic ancestor reopen and its rollback, and the repair at startup.
func TestParentRuleDispatchCheck(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var binary string
	for _, actor := range []string{"person", "controller"} {
		t.Run(actor, func(t *testing.T) {
			for step := 1; step <= 14; step++ {
				t.Run(fmt.Sprintf("write-%02d", step), func(t *testing.T) {
					// The SQL fault and any committed writes it exposes belong to this copy only.
					controller := newParentRuleCheckController(t)
					if binary == "" {
						binary = parentRuleCheckBinary(t, dir)
					}
					rig := ruleRig{database: controller.database}
					databaseURL := rig.database.Pool.Config().ConnConfig.ConnString()
					brokerURL := controller.broker.Server.URL
					accountToken := accountTokenFile(t, credentialTestAccountToken)
					var process *cmdtest.Process
					boot := func(projects string) {
						t.Helper()
						if process != nil {
							process.Terminate(t)
							process.WaitExit(t, "SIGTERM")
							if !process.Cmd.ProcessState.Success() {
								t.Fatalf("stop Dispatch before listing %q: %s\n%s", projects, process.Cmd.ProcessState, process.Output.String())
							}
						}
						rig.handler, process = startParentRuleCheckServer(t, binary, databaseURL, brokerURL, accountToken, projects)
						controller.handler = rig.handler
					}
					// A project must exist before Dispatch will boot with it on the list.
					boot("")
					createTestProject(t, rig.handler, brokerTestProject, otherControllerProject)
					if step != 6 {
						boot(brokerTestProject)
					}
					for _, project := range []string{brokerTestProject, otherControllerProject} {
						session := "controller-" + project
						controller.saySession(project, project, session)
						controller.publishRevision(t, project, &session, 1)
					}
					send := func(project string, write ruleWrite) *httptest.ResponseRecorder {
						if actor == "person" {
							return rig.send(t, write)
						}
						return controller.send(t, project, write.method, write.path, write.body)
					}
					trees := fileParentRuleCheckTrees(t, rig)
					set := func(issue, status string) *httptest.ResponseRecorder {
						row := trees.issues[issue]
						return send(row.project, patchOf(row.key, map[string]any{"status": status}))
					}
					take := func(issue, status string) {
						t.Helper()
						requireTaken(t, "set "+issue+" to "+status, set(issue, status), http.StatusOK)
						trees.status(issue, status)
					}
					create := func(under string) *httptest.ResponseRecorder {
						write := createUnder(trees.key(under), t.Name()+" new issue")
						write.body["project"] = brokerTestProject
						return send(brokerTestProject, write)
					}
					addUnderS := func() {
						t.Helper()
						reply := create("S")
						requireTaken(t, "create a child of S in L", reply, http.StatusCreated)
						trees.issues["new child of S"] = parentRuleCheckIssue{key: decodeBody[model.Issue](t, reply).Key,
							project: brokerTestProject, status: "triage", parent: trees.key("S")}
					}
					key := trees.key
					check := func() { t.Helper(); trees.check(t, rig) }
					switch step {
					case 1:
						trees.requireCloseRefused(t, set("P", "done"), "P", "Q", "R")
					case 2:
						take("V", "done")
					case 3:
						trees.requireParentRefusal(t, create("B"), "the new issue")
					case 4:
						reply := send(brokerTestProject, patchOf(key("Q"), map[string]any{"parent": key("B")}))
						trees.requireParentRefusal(t, reply, key("Q"))
					case 5:
						take("P", "backlog")
					case 6:
						// Set up the prior hold with the rule off so control 1 can refuse write 6 itself.
						setIssueStatus(t, rig.handler, key("P"), "backlog")
						trees.status("P", "backlog")
						check()
						boot(brokerTestProject)
						check()
						take("Q", "testing")
						check()
						take("Q", "needs_review")
					case 7:
						seq := issueLastSeqs(t, rig.database, key("A"), key("B"), key("C"))
						take("C", "todo")
						trees.status("B", "in_progress")
						trees.status("A", "in_progress")
						check()
						var xid string
						for _, issue := range []string{"C", "B", "A"} {
							events := ruleStatusEvents(t, rig.database, key(issue), seq[key(issue)])
							if len(events) != 1 || events[0].status != trees.issues[issue].status || !events[0].reopens {
								t.Fatalf("write 7: %s's status events = %+v, want one reopen to %s", issue, events, trees.issues[issue].status)
							}
							if xid == "" {
								xid = events[0].xmin
							} else if xid != events[0].xmin {
								t.Fatalf("write 7: %s reopened in transaction %s, not C's %s", issue, events[0].xmin, xid)
							}
						}
						return
					case 8:
						seq := issueLastSeqs(t, rig.database, key("A"), key("B"), key("C"))
						trees.faultAfterB(t, rig)
						requireRefused(t, set("C", "todo"), http.StatusInternalServerError, "INTERNAL")
						var fired bool
						if err := rig.database.Pool.QueryRow(t.Context(), `select is_called from parent_rule_fault_seen`).Scan(&fired); err != nil || !fired {
							t.Errorf("write 8: injected fault reached after B's status changed = %t (%v), want true", fired, err)
						}
						check()
						for _, issue := range []string{"A", "B", "C"} {
							if got := issueLastSeq(t, rig.database, key(issue)); got != seq[key(issue)] {
								t.Errorf("write 8: %s sequence changed to %d, want %d", issue, got, seq[key(issue)])
							}
						}
						return
					case 9:
						take("K", "todo")
						trees.status("M", "in_progress")
					case 10:
						trees.requireCloseRefused(t, set("G", "done"), "G", "H")
					case 11:
						take("S2", "done")
					case 12:
						take("T", "todo")
					case 13:
						addUnderS()
					case 14:
						take("V", "done")
						check()
						take("T", "todo")
						check()
						addUnderS()
						check()
						boot(brokerTestProject + "," + otherControllerProject)
						trees.status("V", "in_progress")
						trees.status("S", "in_progress")
					}
					check()
				})
			}
		})
	}
}

func newParentRuleCheckController(t *testing.T) *controllerAPIRig {
	t.Helper()
	database := storetest.Open(t)
	broker := ciphertokentest.NewStubBroker(t)
	caller := newBrokerCaller(t)
	for _, project := range []string{brokerTestProject, otherControllerProject} {
		broker.Says("daemon-"+project, liveDaemonTokenOf(caller.jkt, project))
	}
	return &controllerAPIRig{brokerTokenRig: &brokerTokenRig{database: database, broker: broker}, caller: caller}
}

func parentRuleCheckBinary(t *testing.T, dir string) string {
	t.Helper()
	if os.Getenv("ENVOY_TEST_BINARIES") != "" {
		return cmdtest.Build(t, "envoy-dispatch")
	}
	binary := filepath.Join(dir, "envoy-dispatch")
	command := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-o", binary, "./cmd/dispatch")
	command.Dir = "../../.."
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build the branch's Dispatch: %v\n%s", err, output)
	}
	return binary
}

func startParentRuleCheckServer(t *testing.T, binary, databaseURL, brokerURL, accountToken, projects string) (http.Handler, *cmdtest.Process) {
	t.Helper()
	port := cmdtest.HoldPort(t)
	home := t.TempDir()
	base := "http://" + port.Addr
	command := exec.Command(binary)
	command.Dir = home
	command.Env = []string{
		"HOME=" + home,
		"DATABASE_URL=" + databaseURL,
		"DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_NATS_DISABLED=1",
		"DISPATCH_WEB_DIST=" + home,
		"DISPATCH_SERVER_URL=" + base,
		"DISPATCH_AGENT_SECRETS_URL=" + brokerURL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + accountToken,
		"DISPATCH_PROOF_ORIGINS=" + testServerURL,
		"DISPATCH_PARENT_STATUS_RULE_PROJECTS=" + projects,
	}
	port.Pass(command, "DISPATCH_LISTEN_FD")
	process := cmdtest.Start(t, fmt.Sprintf("Dispatch with parent-status projects %q", projects), command)
	process.WaitForOutput(t, "dispatch: listening")
	proxy := &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(&url.URL{Scheme: "http", Host: port.Addr})
		},
		Transport: &http.Transport{DisableKeepAlives: true},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		proxy.ServeHTTP(w, request.WithContext(testwait.Context(t)))
	}), process
}

type parentRuleCheckIssue struct {
	key, title, project, status, parent string
}

type parentRuleCheckTrees struct {
	issues map[string]parentRuleCheckIssue
}

func fileParentRuleCheckTrees(t *testing.T, rig ruleRig) *parentRuleCheckTrees {
	t.Helper()
	l, u := brokerTestProject, otherControllerProject
	trees := &parentRuleCheckTrees{issues: make(map[string]parentRuleCheckIssue, 18)}
	for _, row := range []struct{ name, project, status, parent string }{
		{"A", l, "in_progress", ""}, {"B", l, "in_progress", "A"}, {"C", l, "done", "B"},
		{"P", l, "in_progress", ""}, {"Q", l, "in_progress", "P"}, {"R", l, "backlog", "P"},
		{"N", l, "in_progress", ""}, {"M", l, "in_progress", "N"}, {"K", l, "done", "M"},
		{"V", u, "in_progress", ""}, {"W", u, "in_progress", "V"},
		{"G", l, "in_progress", ""}, {"H", u, "in_progress", "G"},
		{"S", u, "in_progress", ""}, {"T", l, "done", "S"},
		{"S2", u, "in_progress", ""}, {"T2", l, "in_progress", "S2"},
	} {
		title := t.Name() + " " + row.name
		parent := trees.key(row.parent)
		key := rig.fileIn(t, row.project, title, row.status, parent)
		trees.issues[row.name] = parentRuleCheckIssue{key, title, row.project, row.status, parent}
	}
	for _, issue := range []string{"B", "A", "M", "S"} {
		setIssueStatus(t, rig.handler, trees.key(issue), "done")
		trees.status(issue, "done")
	}
	setIssueStatus(t, rig.handler, trees.key("N"), "triage")
	trees.status("N", "triage")
	trees.check(t, rig)
	return trees
}

func (trees *parentRuleCheckTrees) key(issue string) string { return trees.issues[issue].key }

func (trees *parentRuleCheckTrees) status(issue, status string) {
	row := trees.issues[issue]
	row.status = status
	trees.issues[issue] = row
}

func (trees *parentRuleCheckTrees) check(t *testing.T, rig ruleRig) {
	t.Helper()
	keys := make([]string, 0, len(trees.issues))
	for name, want := range trees.issues {
		keys = append(keys, want.key)
		reply := rig.send(t, ruleWrite{http.MethodGet, "/api/v1/issues/" + want.key, nil})
		requireTaken(t, "read "+name, reply, http.StatusOK)
		got := decodeBody[model.Issue](t, reply)
		if got.Key != want.key || got.Project != want.project || got.Status != want.status || deref(got.Parent) != want.parent {
			t.Errorf("%s (%s): project %s, status %s, parent %q; want project %s, status %s, parent %q",
				name, got.Key, got.Project, got.Status, deref(got.Parent), want.project, want.status, want.parent)
		}
	}
	if removed := countRows(t, rig.database, `select count(*) from events where issue_key = any($1) and type = 'child.removed'`, keys); removed != 0 {
		t.Errorf("the writes removed %d links, want none", removed)
	}
}

func (trees *parentRuleCheckTrees) requireCloseRefused(t *testing.T, reply *httptest.ResponseRecorder, parent string, children ...string) {
	t.Helper()
	holders := make([]ruleHolder, 0, len(children))
	for _, name := range children {
		child := trees.issues[name]
		holders = append(holders, ruleHolder{child.key, child.title, child.status, "child",
			fmt.Sprintf("%s (%s) is a child of %s and is not done", child.key, child.status, trees.key(parent))})
	}
	requireRuleRefusal(t, "close "+parent, reply, holders)
}

func (trees *parentRuleCheckTrees) requireParentRefusal(t *testing.T, reply *httptest.ResponseRecorder, issue string) {
	t.Helper()
	b := trees.issues["B"]
	requireRuleRefusal(t, "put "+issue+" under B", reply, []ruleHolder{{b.key, b.title, "done", "parent",
		b.key + " (done) is the parent of " + issue + " and is done"}})
}

// An AFTER row trigger sees all rows the update statement wrote, even if PostgreSQL visits A
// before B. A sequence proves the fault ran even though the failed transaction leaves no rows.
func (trees *parentRuleCheckTrees) faultAfterB(t *testing.T, rig ruleRig) {
	t.Helper()
	a, b := trees.key("A"), trees.key("B")
	if strings.ContainsAny(a+b, "'\\") {
		t.Fatalf("unexpected issue keys in the PostgreSQL fixture: %q, %q", a, b)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), fmt.Sprintf(`
		create sequence parent_rule_fault_seen;
		create function fault_after_b() returns trigger language plpgsql as $$
		begin
			if (select status from issues where key = '%s') = 'in_progress' then
				perform nextval('parent_rule_fault_seen');
			end if;
			raise exception 'injected fault after B status update';
		end $$;
		create trigger fault_after_b after update of status on issues
		for each row when (old.key = '%s' and old.status = 'done' and new.status = 'in_progress')
		execute function fault_after_b();`, b, a)); err != nil {
		t.Fatalf("install write 8's PostgreSQL fault: %v", err)
	}
}
