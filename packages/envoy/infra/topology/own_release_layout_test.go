package topology

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natslayout"
)

const (
	layoutFamily     = "notifications.envoy.hold.barrier"
	layoutCredential = "not-a-secret-example"
)

type layoutFixture struct {
	serviceKey, edgeKey, otherKey, issuer, xKey string
}

func publicKey(t *testing.T, create func() (nkeys.KeyPair, error)) string {
	t.Helper()
	pair, err := create()
	if err != nil {
		t.Fatal(err)
	}
	key, err := pair.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func newLayoutFixture(t *testing.T) layoutFixture {
	t.Helper()
	return layoutFixture{
		serviceKey: publicKey(t, nkeys.CreateUser),
		edgeKey:    publicKey(t, nkeys.CreateUser),
		otherKey:   publicKey(t, nkeys.CreateUser),
		issuer:     publicKey(t, nkeys.CreateAccount),
		xKey:       publicKey(t, nkeys.CreateCurveKeys),
	}
}

func (f layoutFixture) edgeUser() string {
	return `{"nkey": "` + f.edgeKey + `", "permissions": {"publish": {"allow": ["notifications.agent.>"]}, "subscribe": {"allow": ["_INBOX.>"]}}}`
}

func (f layoutFixture) authorization() core.Authorization {
	return core.Authorization{
		Users: []core.User{
			{Name: "example-auth", NKey: f.serviceKey, HasSeed: true,
				Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}}},
			{Name: "edge-a", NKey: f.edgeKey, HasSeed: true,
				Publish: &core.Rules{Allow: []string{"notifications.agent.>"}}, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}},
		},
		Callout: &core.AuthCallout{Issuer: f.issuer, XKey: f.xKey, ServiceUser: "example-auth"},
	}
}

func (f layoutFixture) accountFreeRender(t *testing.T) string {
	t.Helper()
	text, err := f.authorization().ServerConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func (f layoutFixture) stepRender(t *testing.T, step natslayout.Step, edgeMachines ...string) string {
	t.Helper()
	authorization := f.authorization()
	authorization.Layout, authorization.EdgeMachines = step, edgeMachines
	text, err := authorization.Render(nil)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func (f layoutFixture) declareLayout(t *testing.T, setup string, step natslayout.Step, edgeMachines ...string) {
	t.Helper()
	held := setupLayouts[setup]
	setupLayouts[setup] = setupLayout{step: step, edgeMachines: edgeMachines, users: f.authorization().Users}
	t.Cleanup(func() { setupLayouts[setup] = held })
}

func edited(t *testing.T, text, old, with string) string {
	t.Helper()
	if held := strings.Count(text, old); held != 1 {
		t.Fatalf("the render holds %q %d times, want once", old, held)
	}
	return strings.Replace(text, old, with, 1)
}

func ownReleaseRead(t *testing.T, setup, block, text string) (*denyRead, string) {
	t.Helper()
	render := filepath.Join(t.TempDir(), "rendered.conf")
	if err := os.WriteFile(render, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	env := ownReleaseEnv(render, map[string]string{"ENVOY_TOPOLOGY_SETUP": setup, "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK": block})
	pod, err := readPodInput(func(key string) (string, bool) {
		value, ok := env[key]
		return value, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	pod.denied.families = fixtureDenied
	return &denyRead{table: fixtureTable(), pod: pod, configMap: configMapsInMemory{}.open}, render
}

func requireLayoutPassed(t *testing.T, read *denyRead) {
	t.Helper()
	got := read.judge(t.Context(), []string{layoutFamily})
	if want := (map[string][]string{layoutFamily: nil}); got.waiting || !sameVerdicts(verdictsOf(got), want) {
		t.Fatalf("the deny read judged %v, want %v", verdictsOf(got), want)
	}
}

func requireLayoutRefused(t *testing.T, read *denyRead, difference string) {
	t.Helper()
	got := read.judge(t.Context(), []string{layoutFamily})
	reasons := strings.Join(verdictsOf(got)[layoutFamily], "; ")
	if !got.refused() || !strings.Contains(reasons, "the layout gate refuses: ") || !strings.Contains(reasons, difference) {
		t.Errorf("the deny read judged %q, want a layout refusal that names %s", reasons, difference)
	}
	if strings.Contains(reasons, layoutCredential) {
		t.Errorf("the refusal %q prints a credential the render holds", reasons)
	}
}

func TestOwnReleasePassesARenderWithNoAccounts(t *testing.T) {
	t.Parallel()
	fixture := newLayoutFixture(t)
	for _, setup := range []string{"compose", "aws"} {
		for _, block := range []string{"<unset>", "none", blockA} {
			for name, accounts := range map[string]string{"absent": "", "empty": "accounts {}\n"} {
				t.Run(setup+" "+block+" "+name, func(t *testing.T) {
					t.Parallel()
					read, _ := ownReleaseRead(t, setup, block, fixture.accountFreeRender(t)+accounts)
					requireLayoutPassed(t, read)
				})
			}
		}
	}
}

func TestOwnReleaseRefusesALayoutItsSetupDoesNotDeclare(t *testing.T) {
	t.Parallel()
	fixture := newLayoutFixture(t)
	for _, setup := range []string{"compose", "aws"} {
		for _, c := range []struct {
			name, layout, difference string
		}{
			{"one empty account", "accounts { EXTRA {} }\n", "accounts.EXTRA"},
			{"a block in capitals", "ACCOUNTS { EXTRA {} }\n", "ACCOUNTS"},
			{"a block in capitals beside an empty one", "accounts {}\nACCOUNTS { EXTRA {} }\n", "ACCOUNTS"},
			{"a word for the block", "accounts: EXTRA\n", "accounts"},
			{"a list of names", "accounts: [EXTRA]\n", "accounts"},
			{"an empty list", "accounts: []\n", "accounts"},
			{"an account that is no block", "accounts { EXTRA: " + layoutCredential + " }\n", "accounts.EXTRA"},
			{"a mapping of the global account", "mappings: {\"fixture.old\": \"fixture.new\"}\n", "mappings"},
			{"a mapping of the global account by its other name", "maps: {\"fixture.old\": \"fixture.new\"}\n", "maps"},
			{"a mapping in capitals, which nats-server lowers from U+0130 too", "MAPP\u0130NGS: {\"fixture.old\": \"fixture.new\"}\n", "MAPP\u0130NGS"},
		} {
			t.Run(setup+" "+c.name, func(t *testing.T) {
				t.Parallel()
				read, _ := ownReleaseRead(t, setup, "none", fixture.accountFreeRender(t)+c.layout)
				requireLayoutRefused(t, read, c.difference)
			})
		}
		t.Run(setup+" a whole canonical layout", func(t *testing.T) {
			t.Parallel()
			read, _ := ownReleaseRead(t, setup, "none", fixture.stepRender(t, natslayout.StepFirstHold))
			requireLayoutRefused(t, read, "accounts.")
		})
	}
}

//nolint:paralleltest // it changes the layout a setup declares.
func TestOwnReleasePassesTheLayoutItsSetupDeclares(t *testing.T) {
	fixture := newLayoutFixture(t)
	steps := []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment}
	renders := map[natslayout.Step]string{natslayout.StepNone: fixture.accountFreeRender(t)}
	for _, step := range steps {
		renders[step] = fixture.stepRender(t, step)
	}
	for _, setup := range []string{"compose", "aws"} {
		for _, declared := range steps {
			for _, rendered := range append(steps[:len(steps):len(steps)], natslayout.StepNone) {
				t.Run(setup+" at "+string(declared)+", rendered at "+string(rendered), func(t *testing.T) {
					fixture.declareLayout(t, setup, declared)
					read, _ := ownReleaseRead(t, setup, "<unset>", renders[rendered])
					if rendered == declared {
						requireLayoutPassed(t, read)
						return
					}
					requireLayoutRefused(t, read, "accounts.")
				})
			}
		}
	}
}

//nolint:paralleltest // it changes the layout a setup declares.
func TestOwnReleaseComparesTheEdgeMachinesItsSetupDeclares(t *testing.T) {
	fixture := newLayoutFixture(t)
	fixture.declareLayout(t, "compose", natslayout.StepFirstHold, "edge-a")
	for _, c := range []struct {
		name     string
		machines []string
		passes   bool
	}{
		{"the declared machine", []string{"edge-a"}, true},
		{"no machine", nil, false},
		{"another machine", []string{"edge-b"}, false},
		{"another machine too", []string{"edge-a", "edge-b"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			read, _ := ownReleaseRead(t, "compose", "<unset>", fixture.stepRender(t, natslayout.StepFirstHold, c.machines...))
			if c.passes {
				requireLayoutPassed(t, read)
				return
			}
			requireLayoutRefused(t, read, "accounts.CLIENTS.imports[")
		})
	}
}

//nolint:paralleltest // it changes the layout a setup declares.
func TestOwnReleaseRefusesEachChangeOfADeclaredLayout(t *testing.T) {
	const (
		githubImport = `{"service": {"account": "JETSTREAM", "subject": "notifications.github.>"}}`
		githubExport = `{"accounts": ["CLIENTS"], "service": "notifications.github.>"}`
		inboxImport  = `{"stream": {"account": "JETSTREAM", "subject": "_INBOX.>"}}`
		clients      = "  CLIENTS {\n"
	)
	fixture := newLayoutFixture(t)
	edgeUser := fixture.edgeUser()
	edgeEntry := "      # edge-a\n      " + edgeUser + "\n"
	fixture.declareLayout(t, "compose", natslayout.StepFirstHold)
	canonical := fixture.stepRender(t, natslayout.StepFirstHold)
	control, _ := ownReleaseRead(t, "compose", "none", canonical)
	requireLayoutPassed(t, control)
	for _, c := range []struct {
		name       string
		changes    [][2]string
		difference string
	}{
		{"an import of another subject", [][2]string{{githubImport, strings.Replace(githubImport, "github.>", "github.other", 1)}}, "accounts.CLIENTS.imports["},
		{"an import from another account", [][2]string{{githubImport, strings.Replace(githubImport, "JETSTREAM", "SERVING", 1)}}, "accounts.CLIENTS.imports["},
		{"an import left out", [][2]string{{githubImport + "\n", ""}}, "accounts.CLIENTS.imports["},
		{"an import added", [][2]string{{githubImport, githubImport + "\n" + strings.Replace(githubImport, "github.>", "github.other", 1)}}, "accounts.CLIENTS.imports["},
		{"an import that shares its connection", [][2]string{{githubImport, strings.TrimSuffix(githubImport, "}") + `, "share": true}`}}, "].share"},
		{"an export to another account too", [][2]string{{githubExport, strings.Replace(githubExport, `["CLIENTS"]`, `["CLIENTS", "SERVING"]`, 1)}}, "accounts.JETSTREAM.exports["},
		{"an export to every account", [][2]string{{githubExport, `{"service": "notifications.github.>"}`}}, "accounts.JETSTREAM.exports["},
		{"an export of another subject", [][2]string{{githubExport, strings.Replace(githubExport, "github.>", "github.other", 1)}}, "accounts.JETSTREAM.exports["},
		{"an export of another response type", [][2]string{{githubExport, strings.TrimSuffix(githubExport, "}") + `, "response_type": "stream"}`}}, "].response_type"},
		{"an export left out", [][2]string{{githubExport + "\n", ""}}, "accounts.JETSTREAM.exports["},
		{"a service import mapped onto another subject", [][2]string{{githubImport, strings.TrimSuffix(githubImport, "}") + `, "to": "fixture.github.>"}`}}, "].to"},
		{"a stream import mapped under a prefix", [][2]string{{inboxImport, strings.TrimSuffix(inboxImport, "}") + `, "prefix": "fixture"}`}}, "].prefix"},
		{"a mapping of an account", [][2]string{{clients, clients + "    mappings: {\"fixture.old\": \"fixture.new\"}\n"}}, "accounts.CLIENTS.mappings"},
		{"a mapping of the global account", [][2]string{{"accounts {\n", "mappings: {\"fixture.old\": \"fixture.new\"}\naccounts {\n"}}, "mappings"},
		{"JetStream in an account that holds no store", [][2]string{{clients, clients + "    jetstream: enabled\n"}}, "accounts.CLIENTS.jetstream"},
		{"an account added", [][2]string{{"accounts {\n", "accounts {\n  EXTRA {}\n"}}, "accounts.EXTRA"},
		{"an account of another name", [][2]string{{"  CATCHUP_STORE {\n", "  EXTRA {\n"}}, "accounts.CATCHUP_STORE"},
		{"a user moved to another account", [][2]string{{edgeEntry, ""}, {"    jetstream: enabled\n", "    jetstream: enabled\n    users: [\n" + edgeEntry + "    ]\n"}}, "accounts.CLIENTS.users["},
		{"a user moved to the authorization block", [][2]string{{edgeEntry, ""}, {"authorization {\n", "authorization {\n  users: [\n" + edgeEntry + "  ]\n"}}, "accounts.CLIENTS.users["},
		{"a user that signs in with a password", [][2]string{{edgeUser, strings.Replace(edgeUser, `"nkey": "`+fixture.edgeKey+`"`, `"user": "edge-a", "password": "not-a-secret-example"`, 1)}}, "accounts.CLIENTS.users["},
		{"a user with no publish permission", [][2]string{{edgeUser, strings.Replace(edgeUser, `"publish": {"allow": ["notifications.agent.>"]}`, `"publish": {"deny": [">"]}`, 1)}}, "accounts.CLIENTS.users["},
		{"a user with no subscribe permission", [][2]string{{edgeUser, strings.Replace(edgeUser, `, "subscribe": {"allow": ["_INBOX.>"]}`, "", 1)}}, "accounts.CLIENTS.users["},
		{"a user with a subject that is no UTF-8", [][2]string{{edgeUser, strings.Replace(edgeUser, `notifications.agent.>`, `notifications.agent.\xff`, 1)}}, "accounts.CLIENTS.users["},
		{"a user of another key", [][2]string{{edgeUser, strings.Replace(edgeUser, fixture.edgeKey, fixture.otherKey, 1)}}, "].nkey"},
		{"a user with another harmless publish grant", [][2]string{{edgeUser, strings.Replace(edgeUser, `notifications.agent.>`, `notifications.agent.other`, 1)}}, "].permissions.publish.allow["},
		{"a user with another harmless subscribe grant", [][2]string{{edgeUser, strings.Replace(edgeUser, `_INBOX.>`, `_INBOX.other`, 1)}}, "].permissions.subscribe.allow["},
		{"a harmless user added", [][2]string{{edgeEntry, edgeEntry + "      # edge-b\n      " + strings.Replace(edgeUser, fixture.edgeKey, fixture.otherKey, 1) + "\n"}}, "accounts.CLIENTS.users["},
		{"a harmless user added to the authorization block", [][2]string{{"authorization {\n", "authorization {\n  users: [\n    # edge-b\n    " + strings.Replace(edgeUser, fixture.edgeKey, fixture.otherKey, 1) + "\n  ]\n"}}, "authorization.users"},
		{"a user left out", [][2]string{{edgeEntry, ""}}, "accounts.CLIENTS.users["},
	} {
		t.Run(c.name, func(t *testing.T) {
			text := canonical
			for _, change := range c.changes {
				text = edited(t, text, change[0], change[1])
			}
			read, _ := ownReleaseRead(t, "compose", "none", text)
			requireLayoutRefused(t, read, c.difference)
		})
	}
}

func TestOwnReleaseJudgesTheUsersAndTheLayoutOfOneText(t *testing.T) {
	t.Parallel()
	accountFree := newLayoutFixture(t).accountFreeRender(t)
	holding := accountFree + "accounts { EXTRA {} }\n"
	for _, c := range []struct {
		name, first, later string
		judge              func(*testing.T, *denyRead)
	}{
		{"accounts added later", accountFree, holding, requireLayoutPassed},
		{"accounts removed later", holding, accountFree, func(t *testing.T, read *denyRead) { requireLayoutRefused(t, read, "accounts.EXTRA") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			read, render := ownReleaseRead(t, "compose", "none", c.first)
			if _, err := read.staticUsers(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(render, []byte(c.later), 0o600); err != nil {
				t.Fatal(err)
			}
			c.judge(t, read)
		})
	}
}

func TestOwnReleaseResolvesNothingForTheLayoutOfARefusedRender(t *testing.T) {
	// Not parallel: t.Chdir and t.Setenv.
	t.Chdir(t.TempDir())
	t.Setenv("OWN_RELEASE_ACCOUNTS", "{ RESOLVED {} }")
	if err := os.WriteFile("accounts.conf", []byte("accounts { RESOLVED {} }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	accountFree := newLayoutFixture(t).accountFreeRender(t)
	for name, accounts := range map[string]string{"an include": "include \"accounts.conf\"\n", "a variable": "accounts: $OWN_RELEASE_ACCOUNTS\n"} {
		t.Run(name, func(t *testing.T) {
			read, _ := ownReleaseRead(t, "compose", "<unset>", accountFree+accounts)
			got := read.judge(t.Context(), []string{layoutFamily})
			reasons := strings.Join(verdictsOf(got)[layoutFamily], "; ")
			if !got.refused() || strings.Contains(reasons, "RESOLVED") {
				t.Errorf("the deny read judged %q, want a refusal that names no account of the resolved text", reasons)
			}
		})
	}
}
