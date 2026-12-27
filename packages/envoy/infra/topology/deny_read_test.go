package topology

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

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
}

func passingEnv(change map[string]string) map[string]string {
	env := map[string]string{
		"ENVOY_TOPOLOGY_AUTH_CONF":      "envoy/envoy-nats-config",
		"ENVOY_TOPOLOGY_ACCOUNTS_BLOCK": "none",
		"ENVOY_TOPOLOGY_REPORT":         "envoy/envoy-topology-report",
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

func (c readCase) run(t *testing.T) []familyVerdict {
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

func verdictsOf(judged []familyVerdict) map[string][]string {
	verdicts := map[string][]string{}
	for _, verdict := range judged {
		verdicts[verdict.family] = verdict.reasons
	}
	return verdicts
}

func sameVerdicts(got, want map[string][]string) bool {
	return maps.EqualFunc(got, want, func(a, b []string) bool { return slices.Equal(a, b) })
}

// The deny read finds a fault in a protected family that a run's captures add unless a row of the
// family table covers it and neither a builder nor a static user that the row does not name a
// writer can publish on the family, through an import of its account included; a writer may, and a
// deny that covers the family takes it out of an allow. A table with no row or no builder judges no
// family, and a capture of no protected family is judged by nothing. Each case's break is the rule
// it names dropped from the read.
func TestTheDenyReadFindsAFaultByEachRule(t *testing.T) {
	t.Parallel()
	empty := releasedFamilies()
	noBuilders := fixtureTable()
	noBuilders.builders = nil
	barrier := []string{"notifications.envoy.hold.barrier"}
	for _, c := range []readCase{
		{name: "a family with no fault", captures: barrier, env: passingEnv(nil), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.hold.barrier": nil}},
		{name: "a capture of no protected family, under the empty table and no input", captures: []string{"$KV.envoy_ci_state.>", "notifications.agent.>"},
			table: &empty, env: map[string]string{}, want: map[string][]string{}},
		{name: "a writer that can publish on its family", captures: []string{"notifications.envoy.mailbox.>"}, env: passingEnv(nil), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.mailbox.>": nil, "notifications.envoy.mailbox.hold.barrier": nil, "notifications.envoy.mailbox.role.hold.barrier": nil}},
		{name: "the role mailbox stream's capture", captures: []string{"notifications.envoy.mailbox.role.>"}, env: passingEnv(nil), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.mailbox.>": nil, "notifications.envoy.mailbox.role.hold.barrier": nil}},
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
			want: map[string][]string{"notifications.envoy.hold.barrier": nil}},
		{name: "a table with no builder", captures: barrier, table: &noBuilders, env: passingEnv(nil), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.hold.barrier": nil}},
		{name: "an unset auth.conf input", captures: barrier, env: passingEnv(map[string]string{"ENVOY_TOPOLOGY_AUTH_CONF": "<unset>"}), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.hold.barrier": {"ENVOY_TOPOLOGY_AUTH_CONF is unset, so the hub's static users are not read"}}},
		{name: "a failed auth.conf read", captures: barrier, env: passingEnv(map[string]string{"ENVOY_TOPOLOGY_AUTH_CONF": "envoy/missing"}), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.hold.barrier": {"read the hub's static users: read the ConfigMap envoy/missing: status 404"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if verdicts := verdictsOf(c.run(t)); !sameVerdicts(verdicts, c.want) {
				t.Fatalf("the deny read judged %v, want %v", verdicts, c.want)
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

// The owed reasons the record can write are exactly the strings the production check accepts, each
// owed kind of the reconciler mapping to one of them. The break it catches is an owed change written
// with any other reason.
func TestTheRecordWritesOnlyTheAgreedOwedReasons(t *testing.T) {
	t.Parallel()
	agreed := []string{"topology job", "lane key", "containment cut", "unresolved", "held update", "waiting for the auth service"}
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
	if want := []string{"held update", "lane key", "topology job", "unresolved", "waiting for the auth service"}; !slices.Equal(written, want) {
		t.Fatalf("the record writes the owed reasons %v, want %v", written, want)
	}
	o := outcomeOf([]reconcile.Change{{Stream: "ENVOY_NOTIFICATIONS", Owed: "of no kind"}}, nil)
	if len(o.owed) != 0 || len(o.failure) != 1 {
		t.Fatalf("an owed change of no kind made the outcome %+v, want no owed entry and one failure", o)
	}
}

// Each protected family the deny read gates meets a capture of a row of the table, and each
// mailbox stream's captures meet the mailbox family, so no run makes either stream while it waits.
// The breaks it catches are a family spelt so that no capture ever meets it, which would gate
// nothing, and a mailbox stream the family does not gate.
func TestEachGatedFamilyMeetsACaptureOfTheTable(t *testing.T) {
	t.Parallel()
	var captures []string
	for _, store := range topology.Declared() {
		subjects := store.Config().Subjects
		captures = append(captures, subjects...)
		if name := store.Name(); (name == topology.MailboxStream || name == topology.RoleMailboxStream) && !slices.Contains(gatedBy(subjects), "notifications.envoy.mailbox.>") {
			t.Errorf("%s's captures %v are gated by %v, not by the mailbox family", name, subjects, gatedBy(subjects))
		}
	}
	for _, family := range gatedFamilies {
		if !slices.ContainsFunc(captures, func(capture string) bool { return topology.SubjectsOverlap(capture, family) }) {
			t.Errorf("no row of the table captures a subject of the gated family %s", family)
		}
	}
}
