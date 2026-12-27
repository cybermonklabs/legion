package topology

import (
	"context"
	"errors"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/conf"

	"github.com/sjawhar/envoy/internal/contracts"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/staticcensus"
	"github.com/sjawhar/envoy/topology"
)

func fixtureTable() familyTable {
	return tableOf([]staticcensus.Family{
		{Capture: "notifications.envoy.mailbox.>", Writers: []string{"kind:fanout", "Operator(held)"}},
		{Capture: "notifications.envoy.hold.barrier", Writers: []string{"Operator(held)", "static:holder"}},
		{Capture: "notifications.envoy.control.>", Writers: []string{"kind:catchup-store", "kind:fanout"}},
		{Capture: "notifications.envoy.kept.fence.>", Writers: []string{"Listener"}},
	}, map[string]natsgrant.Permissions{
		"Daemon":         {Publish: []string{"notifications.legion.>"}},
		"Operator(held)": {Publish: []string{"notifications.envoy.mailbox.>", "notifications.envoy.hold.barrier"}},
		"Listener":       {Publish: []string{"notifications.>"}, PublishDeny: []string{"notifications.envoy.mailbox.>", "notifications.envoy.hold.barrier", "notifications.envoy.control.>"}},
	})
}

type mapOf map[string]string

type configMapsInMemory map[string]mapOf

func (c configMapsInMemory) open(name configMapName) configMaps { return memoryConfigMap{c, name} }

type memoryConfigMap struct {
	all  configMapsInMemory
	name configMapName
}

func (m memoryConfigMap) read(context.Context) (recordObject, error) {
	data, ok := m.all[m.name.String()]
	if !ok {
		return recordObject{}, errors.New("read the ConfigMap " + m.name.String() + ": status 404")
	}
	return recordObject{data: maps.Clone(data), version: "1"}, nil
}

func (memoryConfigMap) write(context.Context, recordObject) error { return errors.New("no write") }

const (
	userA = "UCXQNI7DFELRJZHTK3AZZGYVZUMVD3DOMZRKU556A5KH6KETQM2B3P76"
	userB = "UAW7AQJF6AAVV62HZ2CTV34HOIEU76KJRQKMWG46CKLTYKJH3IH2M7NX"
	userC = "UCT7NX5PR44LRG5IZZSJWWKPSHSNAH64K744SSJ56Q5V4UFJTBZWP45E"
	userD = "UAV4FAALGMLOACJAT76XK7NLDHGPBLUEXR5OSBSU4HUBOEWSOD3FGMU5"
)

// authConfOf renders users as the hub render writes auth.conf: each user on one line beneath a
// comment naming it.
func authConfOf(users ...string) string {
	return "# envoy hub\nauthorization {\n  users: [\n" + strings.Join(users, "\n") + "\n  ]\n}\n"
}

func namedUser(name, key, allow string) string {
	return "    # " + name + "\n    {\"nkey\": \"" + key + "\", \"permissions\": {\"publish\": {\"allow\": [" + allow + "]}, \"subscribe\": {\"allow\": [\"_INBOX.>\"]}}}"
}

const (
	blockA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	blockB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type readCase struct {
	name     string
	captures []string
	table    *familyTable
	env      map[string]string
	maps     configMapsInMemory
	want     map[string][]string
	waiting  bool
	released []string
}

func passingEnv(change map[string]string) map[string]string {
	env := map[string]string{
		"ENVOY_TOPOLOGY_DENIED_FAMILIES": "notifications.envoy.control.>,notifications.envoy.hold.barrier,notifications.envoy.mailbox.>",
		"ENVOY_TOPOLOGY_AUTH_CONF":       "envoy/envoy-nats-config",
		"ENVOY_TOPOLOGY_ACCOUNTS_BLOCK":  "none",
		"ENVOY_TOPOLOGY_REPORT":          "envoy/envoy-topology-report",
	}
	for key, value := range change {
		if value == "<unset>" {
			delete(env, key)
			continue
		}
		env[key] = value
	}
	return env
}

func harmlessUsers() configMapsInMemory {
	return configMapsInMemory{"envoy/envoy-nats-config": {"auth.conf": authConfOf(namedUser("edge-a", userA, `"notifications.agent.>"`))}}
}

func (c readCase) run(t *testing.T) judgment {
	t.Helper()
	pod, err := readPodInput(func(key string) (string, bool) {
		value, ok := c.env[key]
		return value, ok
	})
	if err != nil {
		t.Fatalf("%s: the pod input %v: %v", c.name, c.env, err)
	}
	if c.released != nil {
		pod.denied.families = c.released
	}
	table := fixtureTable()
	if c.table != nil {
		table = *c.table
	}
	read := &denyRead{table: table, pod: pod, configMap: c.maps.open}
	return read.judge(context.Background(), c.captures)
}

func verdictsOf(j judgment) map[string][]string {
	verdicts := map[string][]string{}
	for _, verdict := range j.families {
		verdicts[verdict.family] = verdict.reasons
	}
	return verdicts
}

func sameVerdicts(got, want map[string][]string) bool {
	return maps.EqualFunc(got, want, func(a, b []string) bool { return slices.Equal(a, b) })
}

// The deny read passes a protected family that a run's captures add only where a row of the
// family table covers it, the auth service's list denies that row's capture, and neither a builder
// nor a static user that the row does not name a writer can publish on the family, through an
// import of its account included; a writer may, and a deny that covers the family takes it out of
// an allow. A capture of no protected family is judged by nothing and passes whatever the input,
// the empty table included. Each case's break is the rule it names dropped from the read.
func TestTheDenyReadPassesAFamilyOnlyByEachRule(t *testing.T) {
	t.Parallel()
	empty := familyTable{}
	noBuilders := fixtureTable()
	noBuilders.builders = nil
	barrier := []string{"notifications.envoy.hold.barrier"}
	for _, c := range []readCase{
		{name: "a passing family", captures: barrier, env: passingEnv(nil), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.hold.barrier": nil}},
		{name: "a capture of no protected family, under the empty table and no input", captures: []string{"$KV.envoy_ci_state.>", "notifications.agent.>"},
			table: &empty, env: map[string]string{}, want: map[string][]string{}},
		{name: "a writer that can publish on its family", captures: []string{"notifications.envoy.mailbox.>"}, env: passingEnv(nil), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.mailbox.>": nil, "notifications.envoy.mailbox.hold.barrier": nil}},
		{name: "a list that lacks the family", captures: barrier, maps: harmlessUsers(),
			env:  passingEnv(map[string]string{"ENVOY_TOPOLOGY_DENIED_FAMILIES": "notifications.envoy.control.>,notifications.envoy.mailbox.>"}),
			want: map[string][]string{"notifications.envoy.hold.barrier": {"the auth service does not deny notifications.envoy.hold.barrier: ENVOY_TOPOLOGY_DENIED_FAMILIES lacks it"}}},
		{name: "an unset list", captures: barrier, maps: harmlessUsers(), env: passingEnv(map[string]string{"ENVOY_TOPOLOGY_DENIED_FAMILIES": "<unset>"}),
			want: map[string][]string{"notifications.envoy.hold.barrier": {"ENVOY_TOPOLOGY_DENIED_FAMILIES is unset, so the auth service's denies are not known"}}},
		{name: "an empty list", captures: barrier, maps: harmlessUsers(), env: passingEnv(map[string]string{"ENVOY_TOPOLOGY_DENIED_FAMILIES": ""}),
			want: map[string][]string{"notifications.envoy.hold.barrier": {"the auth service does not deny notifications.envoy.hold.barrier: ENVOY_TOPOLOGY_DENIED_FAMILIES lacks it"}}},
		{name: "a builder whose deny covers the family", captures: []string{"notifications.envoy.control.>"}, env: passingEnv(nil), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.control.>": nil}},
		{name: "a static user no writer of the family that can publish on it", captures: barrier, env: passingEnv(nil),
			maps: configMapsInMemory{"envoy/envoy-nats-config": {"auth.conf": authConfOf(namedUser("edge-b", userB, `">"`))}},
			want: map[string][]string{"notifications.envoy.hold.barrier": {"the static user edge-b, no writer of notifications.envoy.hold.barrier, can publish on it"}}},
		{name: "a static user the family names a writer", captures: barrier, env: passingEnv(nil),
			maps: configMapsInMemory{"envoy/envoy-nats-config": {"auth.conf": authConfOf(namedUser("holder", userB, `"notifications.envoy.hold.barrier"`))}},
			want: map[string][]string{"notifications.envoy.hold.barrier": nil}},
		{name: "a static user auth.conf names no one", captures: barrier, env: passingEnv(nil),
			maps: configMapsInMemory{"envoy/envoy-nats-config": {"auth.conf": authConfOf("    {\"nkey\": \"" + userC + "\", \"permissions\": {\"publish\": {\"allow\": [\">\"]}}}")}},
			want: map[string][]string{"notifications.envoy.hold.barrier": {"the static user of nkey " + userC + ", whose name auth.conf does not give, no writer of notifications.envoy.hold.barrier, can publish on it"}}},
		{name: "a static user an import of its account carries onto the family", captures: barrier, env: passingEnv(nil),
			maps: configMapsInMemory{"envoy/envoy-nats-config": {"auth.conf": authConfOf(namedUser("edge-a", userA, `"notifications.agent.>"`)) +
				"accounts {\n  CLIENTS {\n" +
				`    imports: [{service: {account: JETSTREAM, subject: "notifications.envoy.hold.barrier"}, to: "harmless.barrier"}]` + "\n" +
				"    users: [\n" + namedUser("edge-c", userD, `"harmless.>"`) + "\n    ]\n  }\n  JETSTREAM {\n" +
				`    exports: [{service: "notifications.envoy.hold.barrier"}]` + "\n  }\n}\n"}},
			want: map[string][]string{"notifications.envoy.hold.barrier": {"the static user edge-c, no writer of notifications.envoy.hold.barrier, can publish on it"}}},
		{name: "a family no row covers", captures: []string{"notifications.envoy.agentinput.cut"}, env: passingEnv(nil), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.agentinput.cut": {"no row of the release's family table covers it"}}},
		{name: "the empty table", captures: barrier, table: &empty, env: passingEnv(nil), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.hold.barrier": {"the release's family table is empty, so it judges no family's writers"}}},
		{name: "the empty table under wait", captures: barrier, table: &empty, env: passingEnv(map[string]string{"ENVOY_TOPOLOGY_DENIED_FAMILIES": "wait"}), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.hold.barrier": {"the release's family table is empty, so it judges no family's writers"}}},
		{name: "a table with no builder", captures: barrier, table: &noBuilders, env: passingEnv(nil), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.hold.barrier": {"the release's family table is empty, so it judges no family's writers"}}},
		{name: "an unset auth.conf input", captures: barrier, env: passingEnv(map[string]string{"ENVOY_TOPOLOGY_AUTH_CONF": "<unset>"}), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.hold.barrier": {"ENVOY_TOPOLOGY_AUTH_CONF is unset, so the hub's static users are not read"}}},
		{name: "a failed auth.conf read", captures: barrier, env: passingEnv(map[string]string{"ENVOY_TOPOLOGY_AUTH_CONF": "envoy/missing"}), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.hold.barrier": {"read the hub's static users: read the ConfigMap envoy/missing: status 404"}}},
		{name: "wait", captures: barrier, env: passingEnv(map[string]string{"ENVOY_TOPOLOGY_DENIED_FAMILIES": "wait"}), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.hold.barrier": nil}, waiting: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := c.run(t)
			if verdicts := verdictsOf(got); !sameVerdicts(verdicts, c.want) || got.waiting != c.waiting {
				t.Fatalf("the deny read judged %v (waiting %t), want %v (waiting %t)", verdicts, got.waiting, c.want, c.waiting)
			}
		})
	}
	t.Run("a builder no writer of the family that can publish on it", func(t *testing.T) {
		t.Parallel()
		reaching := fixtureTable()
		reaching.builders["Daemon"] = natsgrant.Permissions{Publish: []string{"notifications.envoy.>"}}
		got := readCase{captures: []string{"notifications.envoy.hold.barrier"}, table: &reaching, env: passingEnv(nil), maps: harmlessUsers()}.run(t)
		want := map[string][]string{"notifications.envoy.hold.barrier": {"the builder Daemon, no writer of notifications.envoy.hold.barrier, can publish on it"}}
		if verdicts := verdictsOf(got); !sameVerdicts(verdicts, want) {
			t.Fatalf("the deny read judged %v, want %v", verdicts, want)
		}
	})
}

// The layout gate enables a capture with no gate where the render holds no accounts block, and
// where it holds one only while the key layout of envoy-deny-proofs names the applied block: an
// absent key, another block or an unset input refuses. Each case's break is the gate's reading of
// that case dropped.
func TestTheLayoutGateEnablesACaptureOnlyByItsRecord(t *testing.T) {
	t.Parallel()
	barrier := []string{"notifications.envoy.hold.barrier"}
	withProofs := func(layout map[string]string) configMapsInMemory {
		all := harmlessUsers()
		if layout != nil {
			all["envoy/envoy-deny-proofs"] = layout
		}
		return all
	}
	for _, c := range []readCase{
		{name: "no accounts block, no key", captures: barrier, env: passingEnv(nil), maps: withProofs(nil),
			want: map[string][]string{"notifications.envoy.hold.barrier": nil}},
		{name: "the applied block named", captures: barrier, env: passingEnv(map[string]string{"ENVOY_TOPOLOGY_ACCOUNTS_BLOCK": blockA}), maps: withProofs(mapOf{"layout": blockA}),
			want: map[string][]string{"notifications.envoy.hold.barrier": nil}},
		{name: "the key absent", captures: barrier, env: passingEnv(map[string]string{"ENVOY_TOPOLOGY_ACCOUNTS_BLOCK": blockA}), maps: withProofs(mapOf{"other": blockA}),
			want: map[string][]string{"notifications.envoy.hold.barrier": {"the layout gate refuses: the key layout of the ConfigMap envoy/envoy-deny-proofs is absent"}}},
		{name: "another block named", captures: barrier, env: passingEnv(map[string]string{"ENVOY_TOPOLOGY_ACCOUNTS_BLOCK": blockA}), maps: withProofs(mapOf{"layout": blockB}),
			want: map[string][]string{"notifications.envoy.hold.barrier": {"the layout gate refuses: the key layout of the ConfigMap envoy/envoy-deny-proofs names the accounts block " + blockB + ", not the applied " + blockA}}},
		{name: "neither the digest nor none", captures: barrier, env: passingEnv(map[string]string{"ENVOY_TOPOLOGY_ACCOUNTS_BLOCK": "<unset>"}), maps: withProofs(mapOf{"layout": blockA}),
			want: map[string][]string{"notifications.envoy.hold.barrier": {"the layout gate refuses: ENVOY_TOPOLOGY_ACCOUNTS_BLOCK is unset, so the run enables no capture"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if verdicts := verdictsOf(c.run(t)); !sameVerdicts(verdicts, c.want) {
				t.Fatalf("the deny read judged %v, want %v", verdicts, c.want)
			}
		})
	}
}

func ownReleaseEnv(file string, change map[string]string) map[string]string {
	input := map[string]string{
		"ENVOY_TOPOLOGY_SETUP":           "compose",
		"ENVOY_TOPOLOGY_DENIED_FAMILIES": "own-release",
		"ENVOY_TOPOLOGY_AUTH_CONF":       "<unset>",
		"ENVOY_TOPOLOGY_AUTH_CONF_FILE":  file,
		"ENVOY_TOPOLOGY_REPORT":          "<unset>",
	}
	maps.Copy(input, change)
	return passingEnv(input)
}

var fixtureDenied = []string{"notifications.envoy.control.>", "notifications.envoy.hold.barrier", "notifications.envoy.kept.fence.>", "notifications.envoy.mailbox.>"}

func TestOwnReleaseKeepsEachRuleOfTheDenyRead(t *testing.T) {
	t.Parallel()
	reaching := fixtureTable()
	reaching.builders["Daemon"] = natsgrant.Permissions{Publish: []string{"notifications.envoy.>"}}
	harmless := namedUser("edge-a", userA, `"notifications.agent.>"`)
	barrier := []string{"notifications.envoy.hold.barrier"}
	for _, c := range []struct {
		readCase
		user   string
		change map[string]string
	}{
		{readCase: readCase{name: "a safe render on Compose", captures: barrier,
			want: map[string][]string{"notifications.envoy.hold.barrier": nil}}, user: harmless},
		{readCase: readCase{name: "a safe render on AWS", captures: barrier,
			want: map[string][]string{"notifications.envoy.hold.barrier": nil}}, user: harmless, change: map[string]string{"ENVOY_TOPOLOGY_SETUP": "aws"}},
		{readCase: readCase{name: "a render whose one static user can publish nothing", captures: barrier,
			want: map[string][]string{"notifications.envoy.hold.barrier": nil}},
			user: "    # edge-a\n    {\"nkey\": \"" + userA + "\", \"permissions\": {\"publish\": {\"deny\": [\">\"]}}}"},
		{readCase: readCase{name: "a static user no writer of the family that can publish on it", captures: barrier,
			want: map[string][]string{"notifications.envoy.hold.barrier": {"the static user edge-b, no writer of notifications.envoy.hold.barrier, can publish on it"}}},
			user: namedUser("edge-b", userB, `">"`)},
		{readCase: readCase{name: "a builder no writer of the family that can publish on it", captures: barrier, table: &reaching,
			want: map[string][]string{"notifications.envoy.hold.barrier": {"the builder Daemon, no writer of notifications.envoy.hold.barrier, can publish on it"}}}, user: harmless},
		{readCase: readCase{name: "a family no row covers", captures: []string{"notifications.envoy.agentinput.cut"},
			want: map[string][]string{"notifications.envoy.agentinput.cut": {"no row of the release's family table covers it"}}}, user: harmless},
		{readCase: readCase{name: "no accounts block input", captures: barrier,
			want: map[string][]string{"notifications.envoy.hold.barrier": nil}},
			user: harmless, change: map[string]string{"ENVOY_TOPOLOGY_ACCOUNTS_BLOCK": "<unset>"}},
		{readCase: readCase{name: "an accounts block input beside a render with no accounts", captures: barrier,
			want: map[string][]string{"notifications.envoy.hold.barrier": nil}},
			user: harmless, change: map[string]string{"ENVOY_TOPOLOGY_ACCOUNTS_BLOCK": blockA}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			render := filepath.Join(t.TempDir(), "rendered.conf")
			if err := os.WriteFile(render, []byte(authConfOf(c.user)), 0o600); err != nil {
				t.Fatal(err)
			}
			c.env, c.released = ownReleaseEnv(render, c.change), fixtureDenied
			if verdicts := verdictsOf(c.run(t)); !sameVerdicts(verdicts, c.want) {
				t.Fatalf("the deny read judged %v, want %v", verdicts, c.want)
			}
		})
	}
}

func TestOwnReleaseRefusesARenderItCannotJudge(t *testing.T) {
	t.Parallel()
	password := strconv.FormatUint(math.MaxUint64, 10)
	quoted := "authorization {\n  users: [{user: edge-a, password: " + password + "}]\n}\n"
	if _, err := conf.Parse(quoted); err == nil || !strings.Contains(err.Error(), password) {
		t.Fatalf("control: nats-server's parser gives the error %v, want one that quotes the password", err)
	}
	holding := func(text string) func(string) error {
		return func(path string) error { return os.WriteFile(path, []byte(text), 0o600) }
	}
	for _, c := range []struct {
		name  string
		write func(path string) error
	}{
		{"no file", func(string) error { return nil }},
		{"a directory", func(path string) error { return os.Mkdir(path, 0o700) }},
		{"an empty file", holding("")},
		{"comments alone", holding("# envoy hub\n")},
		{"no authorization", holding("port: 4222\n")},
		{"an authorization with no static user", holding(authConfOf())},
		{"a render cut short", holding("authorization {\n")},
		{"a password the parser's error quotes", holding(quoted)},
		{"an included file that holds an unsafe static user", func(path string) error {
			included := "accounts {\n  CLIENTS {\n    users: [\n" + namedUser("edge-b", userB, `">"`) + "\n    ]\n  }\n}\n"
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), "included-static-users.conf"), []byte(included), 0o600); err != nil {
				return err
			}
			return holding(authConfOf(namedUser("edge-a", userA, `"notifications.agent.>"`)) + "include \"included-static-users.conf\"\n")(path)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			render := filepath.Join(t.TempDir(), "rendered.conf")
			if err := c.write(render); err != nil {
				t.Fatal(err)
			}
			got := readCase{name: c.name, captures: []string{"notifications.envoy.hold.barrier"}, env: ownReleaseEnv(render, nil), released: fixtureDenied}.run(t)
			reasons := strings.Join(verdictsOf(got)["notifications.envoy.hold.barrier"], "; ")
			if !got.refused() || !strings.Contains(reasons, "ENVOY_TOPOLOGY_AUTH_CONF_FILE") {
				t.Errorf("the deny read judged %q, want a refusal that names ENVOY_TOPOLOGY_AUTH_CONF_FILE", reasons)
			}
			if strings.Contains(reasons, password) {
				t.Errorf("the refusal %q prints the password the render holds", reasons)
			}
		})
	}
}

func TestOwnReleaseRefusesARenderThatIsNotWhole(t *testing.T) {
	// Not parallel: t.Chdir and t.Setenv.
	t.Chdir(t.TempDir())
	t.Setenv("OWN_RELEASE_SUBJECTS", `">"`)
	const family = "notifications.envoy.hold.barrier"
	const users = `users: [{user: edge-b, permissions: {publish: ">"}}]`
	for _, file := range [][2]string{
		{"harmless.conf", "port: 4222\n"},
		{"users.conf", users + "\n"},
		{"accounts.conf", "accounts {CLIENTS {" + users + "}}\n"},
	} {
		if err := os.WriteFile(file[0], []byte(file[1]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	harmless := authConfOf(namedUser("edge-a", userA, `"notifications.agent.>"`))
	reached := []string{"the static user edge-b, no writer of " + family + ", can publish on it"}
	for _, c := range []struct {
		name, render string
		resolved     []string
	}{
		{"an include of a static user that can publish on the family", harmless + "include \"accounts.conf\"\n", reached},
		{"an include in the authorization block", "authorization {\n  include users.conf\n}\n", reached},
		{"an include of no static user", harmless + "include \"harmless.conf\"\n", nil},
		{"an include in a block a later key replaces", "accounts {\n  CLIENTS {\n    include users.conf\n  }\n}\naccounts {}\n" + harmless, nil},
		{"an include in capitals, which nats-server lowers from U+0130 too", harmless + "\u0130NCLUDE \"accounts.conf\"\n", reached},
		{"an include after the word in a comment and in a string", harmless + "# include\nserver_name: \"include \"\ninclude \"accounts.conf\"\n", reached},
		{"an allow from the environment", authConfOf(namedUser("edge-b", userB, "$OWN_RELEASE_SUBJECTS")), reached},
		{"a deny from the environment", authConfOf(`    {user: edge-b, permissions: {publish: {allow: ">", deny: $OWN_RELEASE_SUBJECTS}}}`), nil},
		{"a variable the render defines", "REACH: \">\"\n" + authConfOf(namedUser("edge-b", userB, "$REACH")), reached},
	} {
		t.Run(c.name, func(t *testing.T) {
			want := map[string][]string{family: c.resolved}
			held := configMapsInMemory{"envoy/envoy-nats-config": {"auth.conf": c.render}}
			if verdicts := verdictsOf(readCase{captures: []string{family}, env: passingEnv(nil), maps: held}.run(t)); !sameVerdicts(verdicts, want) {
				t.Fatalf("control: the deny read of the ConfigMap judged %v, want %v", verdicts, want)
			}
			render := filepath.Join(t.TempDir(), "rendered.conf")
			if err := os.WriteFile(render, []byte(c.render), 0o600); err != nil {
				t.Fatal(err)
			}
			got := readCase{captures: []string{family}, env: ownReleaseEnv(render, nil), released: fixtureDenied}.run(t)
			reasons := strings.Join(verdictsOf(got)[family], "; ")
			if !got.refused() || !strings.Contains(reasons, "ENVOY_TOPOLOGY_AUTH_CONF_FILE") {
				t.Errorf("the deny read judged %q, want a refusal that names ENVOY_TOPOLOGY_AUTH_CONF_FILE", reasons)
			}
		})
	}
}

func TestOwnReleaseJudgesARenderThatSpellsIncludeOrADollarAsText(t *testing.T) {
	t.Parallel()
	const family = "notifications.envoy.hold.barrier"
	harmless := authConfOf(namedUser("edge-a", userA, `"notifications.agent.>"`))
	reached := func(user string) []string {
		return []string{"the static user " + user + ", no writer of " + family + ", can publish on it"}
	}
	for _, c := range []struct {
		name, render string
		want         []string
	}{
		{"both in a comment", "# include \"absent.conf\"\n// include absent.conf for $ABSENT\n" + harmless, nil},
		{"include as the comment that names a user", authConfOf(namedUser("include", userB, `">"`)), reached("include")},
		{"include as a user's name in no quotes", authConfOf(`    {user: include , permissions: {publish: ">"}}`), reached("include")},
		{"include as a line of a string", harmless + "server_name: \"hub\ninclude absent.conf\n\"\n", nil},
		{"both in single quotes", harmless + "server_name: 'include absent.conf'\ncluster_name: '$ABSENT'\n", nil},
		{"include as a key", harmless + "include: \"absent.conf\"\n\"include\" \"absent.conf\"\nnot-include \"absent.conf\"\n", nil},
		{"include as a key of a map", harmless + "mqtt {\n  include: \"absent.conf\"\n  \"include\" \"absent.conf\"\n  not-include \"absent.conf\"\n}\n", nil},
		{"a dollar that starts a subject in quotes", authConfOf(namedUser("edge-a", userA, `"$JS.API.>"`)), nil},
		{"a dollar that starts a key", harmless + "accounts {\n  $G {\n    users: [\n" + namedUser("edge-b", userB, `">"`) + "\n    ]\n  }\n}\n", reached("edge-b")},
		{"a dollar inside a value in no quotes", harmless + "server_name: hub$ABSENT\n", nil},
		{"a bcrypt hash in no quotes", authConfOf(`    {user: edge-b, password: $2a$11$example, permissions: {publish: ">"}}`), reached("edge-b")},
		{"a mapping's placeholder", harmless + "accounts {\n  CLIENTS {\n" +
			`    imports: [{service: {account: JETSTREAM, subject: "jobs.hold"}, to: "harmless.hold"}]` + "\n" +
			"    users: [\n" + namedUser("edge-c", userD, `"harmless.>"`) + "\n    ]\n  }\n  JETSTREAM {\n" +
			`    exports: [{service: "jobs.*"}]` + "\n" +
			`    mappings: {"jobs.*": "notifications.envoy.hold.$1"}` + "\n  }\n}\n", reached("edge-c")},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			render := filepath.Join(t.TempDir(), "rendered.conf")
			if err := os.WriteFile(render, []byte(c.render), 0o600); err != nil {
				t.Fatal(err)
			}
			read := &denyRead{pod: podInput{denied: deniedFamilies{ownRelease: true}, authConfFile: render}}
			users, err := read.staticUsers(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, refused := users.Judge(staticcensus.Family{Capture: family}, family); !slices.Equal(refused, c.want) {
				t.Fatalf("the static users are refused %q, want %q", refused, c.want)
			}
		})
	}
}

func TestTheReleasedFamilyTableJudgesEachGatedFamily(t *testing.T) {
	t.Parallel()
	released := releasedFamilies()
	denied := natsgrant.DeniedFamilies(natsgrant.ProtectedFamilies(), natsgrant.Builders())
	slices.Sort(denied)
	env := passingEnv(map[string]string{"ENVOY_TOPOLOGY_DENIED_FAMILIES": strings.Join(denied, ",")})
	passed := map[string][]string{}
	for _, family := range gatedFamilies {
		passed[family] = nil
	}
	safe := readCase{captures: gatedFamilies, table: &released, env: env, maps: harmlessUsers()}.run(t)
	if verdicts := verdictsOf(safe); !sameVerdicts(verdicts, passed) {
		t.Errorf("under the release's table the deny read judged %v, want each gated family passed", verdicts)
	}
	verdicts := verdictsOf(readCase{captures: gatedFamilies, table: &released, env: env,
		maps: configMapsInMemory{"envoy/envoy-nats-config": {"auth.conf": authConfOf(namedUser("edge-b", userB, `">"`))}}}.run(t))
	for _, family := range gatedFamilies {
		if !strings.Contains(strings.Join(verdicts[family], "; "), "the static user edge-b, no writer of ") {
			t.Errorf("under the release's table the deny read judged %s %q, want the static user edge-b refused", family, verdicts[family])
		}
	}
}

// The owed reasons the record can write are exactly the strings the production check accepts, each
// owed kind of the reconciler mapping to one of them. The break it catches is an owed change written
// with any other reason.
func TestTheRecordWritesOnlyTheAgreedOwedReasons(t *testing.T) {
	t.Parallel()
	agreed := []string{"topology job", "lane key", "containment cut", "unresolved", "held update", "waiting for the auth service", "deny read"}
	var written []string
	for kind := reconcile.Owing(0); kind < 64; kind++ {
		reason := owedReason(kind)
		if reason == "" {
			continue
		}
		if !slices.Contains(agreed, reason) {
			t.Fatalf("the owed kind %d writes the reason %q, which is none of %v", kind, reason, agreed)
		}
		written = append(written, reason)
	}
	slices.Sort(written)
	if want := []string{"deny read", "held update", "lane key", "topology job", "unresolved", "waiting for the auth service"}; !slices.Equal(written, want) {
		t.Fatalf("the record writes the owed reasons %v, want %v", written, want)
	}
	o := outcomeOf([]reconcile.Change{{Stream: "ENVOY_NOTIFICATIONS", Owed: "of no kind"}}, nil)
	if len(o.owed) != 0 || len(o.failure) != 1 {
		t.Fatalf("an owed change of no kind made the outcome %+v, want no owed entry and one failure", o)
	}
}

// Each protected family the deny read gates is a capture of a row of the table. The break it
// catches is a family spelt so that no capture ever meets it, which would gate nothing.
func TestEachGatedFamilyIsACaptureOfTheTable(t *testing.T) {
	t.Parallel()
	var captures []string
	for _, store := range topology.Declared() {
		captures = append(captures, store.Config().Subjects...)
	}
	for _, family := range gatedFamilies {
		if !slices.ContainsFunc(captures, func(capture string) bool { return contracts.FilterCovers(capture, family) }) {
			t.Errorf("no row of the table captures the gated family %s", family)
		}
	}
}
