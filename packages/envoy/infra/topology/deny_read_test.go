package topology

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/infra/topologyrecord"
	"github.com/sjawhar/envoy/internal/contracts"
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

func (c configMapsInMemory) open(name topologyrecord.Name) topologyrecord.ConfigMap {
	return memoryConfigMap{c, name}
}

type memoryConfigMap struct {
	all  configMapsInMemory
	name topologyrecord.Name
}

func (m memoryConfigMap) Read(context.Context) (topologyrecord.Object, error) {
	data, ok := m.all[m.name.String()]
	if !ok {
		return topologyrecord.Object{}, errors.New("read the ConfigMap " + m.name.String() + ": status 404")
	}
	return topologyrecord.Object{Data: maps.Clone(data), Version: "1"}, nil
}

func (memoryConfigMap) Write(context.Context, topologyrecord.Object) error {
	return errors.New("no write")
}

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
	empty := releasedFamilies()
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

// The release's own family table, until natsgrant exports its rows, is empty, and the deny read
// refuses every protected family under it, with every input passing. The break it catches is a
// seam that falls back to passing a family it holds no row of.
func TestTheReleasedFamilyTableFailsClosed(t *testing.T) {
	t.Parallel()
	released := releasedFamilies()
	got := readCase{captures: []string{"notifications.envoy.control.>", "notifications.envoy.mailbox.>"}, table: &released, env: passingEnv(nil), maps: harmlessUsers()}.run(t)
	if !got.refused() || len(got.families) != 3 {
		t.Fatalf("under the release's table the deny read judged %v, want each of the three families refused", verdictsOf(got))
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

func TestWaitingDenyInputsAreNotFamilies(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"wait", "wait:cipherd"} {
		denied, err := readDeniedFamilies(func(string) (string, bool) { return input, true })
		if err != nil || !denied.wait || len(denied.families) != 0 || denied.input != input {
			t.Fatalf("waiting input %q parsed as %+v: %v", input, denied, err)
		}
	}
	for _, input := range []string{"wait,cipherd", "wait:cipherd,", "wait:cipherd,zzz", "wait:other", "b,a", "a,a", "a, b", "a,"} {
		if _, err := readDeniedFamilies(func(string) (string, bool) { return input, true }); err == nil {
			t.Errorf("malformed deny input %q was accepted", input)
		}
	}
}

func TestTopologySettingsUseTheHeldRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		record map[string]string
		lanes  bool
		age    string
	}{
		{"no held record", nil, false, "4h0m0s"},
		{"held values", map[string]string{"lanes": "on", "session-max-age": "3h0m0s"}, true, "3h0m0s"},
		{"held age without lanes", map[string]string{"session-max-age": "90m"}, false, "1h30m0s"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input, err := readPodInput(func(key string) (string, bool) {
				value, ok := map[string]string{
					"ENVOY_LANES":                     "on",
					"ENVOY_LANES_COMMITTED":           "on",
					"ENVOY_SESSION_MAX_AGE":           "8h",
					"ENVOY_SESSION_MAX_AGE_COMMITTED": "4h",
				}[key]
				return value, ok
			})
			if err != nil {
				t.Fatal(err)
			}
			effective, err := input.recordedSettings(row.record)
			if err != nil || effective.lanes != row.lanes || effective.sessionMaxAge.String() != row.age {
				t.Fatalf("effective settings %+v: %v, want lanes %t and age %s", effective, err, row.lanes, row.age)
			}
		})
	}
}

func TestTopologySettingsRefuseMalformedValuesWithoutEchoingThem(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"ENVOY_LANES", "ENVOY_LANES_COMMITTED", "ENVOY_SESSION_MAX_AGE", "ENVOY_SESSION_MAX_AGE_COMMITTED"} {
		t.Run(key, func(t *testing.T) {
			const secret = "not-a-value-secret"
			_, err := readPodInput(func(name string) (string, bool) {
				if name == key {
					return secret, true
				}
				return "", false
			})
			if err == nil || !strings.Contains(err.Error(), key) || strings.Contains(err.Error(), secret) {
				t.Fatalf("input %s refusal %v must name only the input", key, err)
			}
		})
	}
}
