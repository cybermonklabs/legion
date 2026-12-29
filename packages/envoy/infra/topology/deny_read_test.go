package topology

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/staticcensus"
)

func builtBy(builders ...natsgrant.Builder) *familyTable {
	table := releasedFamilies()
	table.builders = builders
	return &table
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

func grantedUser(name, key string, grant natsgrant.Permissions) string {
	publish := map[string][]string{"allow": grant.Publish}
	if len(grant.PublishDeny) > 0 {
		publish["deny"] = grant.PublishDeny
	}
	var entry strings.Builder
	encoder := json.NewEncoder(&entry)
	// nats-server's configuration reader refuses the \u003e that HTML escaping writes for ">".
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(map[string]any{"nkey": key, "permissions": map[string]any{"publish": publish}}); err != nil {
		panic(err)
	}
	return "    # " + name + "\n    " + entry.String()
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
	table := releasedFamilies()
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
// writer can publish on the family, through an import of its account included; a writer may, and
// denies that cover the family, one alone or several together, take it out of an allow. An
// auth.conf that the census refuses is a fault of each family. A capture of no protected family is
// judged by nothing. Each case's break is the rule it names dropped from the read.
func TestTheDenyReadFindsAFaultByEachRule(t *testing.T) {
	t.Parallel()
	barrier := []string{"notifications.envoy.hold.barrier"}
	control := []string{"notifications.envoy.control.>"}
	notice := []string{"notifications.envoy.notice.>"}
	listener := natsgrant.Listener("fixture")
	for _, c := range []readCase{
		{name: "a family with no fault", captures: barrier, env: passingEnv(nil), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.hold.barrier": nil}},
		{name: "a capture of no protected family, under no input", captures: []string{"$KV.envoy_ci_state.>", "notifications.agent.>"},
			env: map[string]string{}, want: map[string][]string{}},
		{name: "a family that a wider row covers", captures: []string{"notifications.envoy.mailbox.>"}, env: passingEnv(nil), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.mailbox.>": nil, "notifications.envoy.mailbox.hold.barrier": nil}},
		{name: "families that no row of the topology table captures yet", captures: []string{"notifications.envoy.mark.owner.>"}, env: passingEnv(nil), maps: harmlessUsers(),
			table: builtBy(natsgrant.Builder{Name: "Daemon", Grant: natsgrant.Permissions{Publish: []string{"notifications.envoy.mark.owner.>"}}}),
			want: map[string][]string{
				"notifications.envoy.mark.owner.>": {"the builder Daemon, no writer of notifications.envoy.mark.owner.>, can publish on it"},
				"notifications.envoy.mark.*.*":     {"the builder Daemon, no writer of notifications.envoy.mark.*.*, can publish on it"},
			}},
		{name: "a builder no writer of the family that can publish on it", captures: control, env: passingEnv(nil), maps: harmlessUsers(),
			table: builtBy(natsgrant.Builder{Name: "Listener", Grant: listener}),
			want:  map[string][]string{"notifications.envoy.control.>": {"the builder Listener, no writer of notifications.envoy.control.>, can publish on it"}}},
		{name: "a builder whose deny covers the family", captures: control, env: passingEnv(nil), maps: harmlessUsers(),
			table: builtBy(natsgrant.Builder{Name: "Listener", Grant: natsgrant.FamilyDeny(listener, natsgrant.FamilyGrantListener)}),
			want:  map[string][]string{"notifications.envoy.control.>": nil}},
		{name: "a builder whose denies cover the family only together", captures: control, env: passingEnv(nil), maps: harmlessUsers(),
			table: builtBy(natsgrant.Builder{Name: "Daemon", Grant: natsgrant.Permissions{Publish: []string{"notifications.envoy.>"},
				PublishDeny: []string{"notifications.envoy.control.*", "notifications.envoy.control.*.>"}}}),
			want: map[string][]string{"notifications.envoy.control.>": nil}},
		{name: "a builder whose denies leave a subject of the family", captures: control, env: passingEnv(nil), maps: harmlessUsers(),
			table: builtBy(natsgrant.Builder{Name: "Daemon", Grant: natsgrant.Permissions{Publish: []string{"notifications.envoy.>"},
				PublishDeny: []string{"notifications.envoy.control.*", "notifications.envoy.control.pass.>"}}}),
			want: map[string][]string{"notifications.envoy.control.>": {"the builder Daemon, no writer of notifications.envoy.control.>, can publish on it"}}},
		{name: "a builder the family names a writer", captures: notice, env: passingEnv(nil), maps: harmlessUsers(),
			table: builtBy(natsgrant.Builder{Name: "Listener", Grant: listener}),
			want:  map[string][]string{"notifications.envoy.notice.>": nil}},
		{name: "a static user no writer of the family that can publish on it", captures: notice, env: passingEnv(nil),
			maps: configMapsInMemory{"envoy/envoy-nats-config": {"auth.conf": authConfOf(grantedUser("edge-b", userB, listener))}},
			want: map[string][]string{"notifications.envoy.notice.>": {"the static user edge-b, no writer of notifications.envoy.notice.>, can publish on it"}}},
		{name: "a static user the family names a writer", captures: notice, env: passingEnv(nil),
			maps: configMapsInMemory{"envoy/envoy-nats-config": {"auth.conf": authConfOf(grantedUser("gke", userB, listener))}},
			want: map[string][]string{"notifications.envoy.notice.>": nil}},
		{name: "a static user auth.conf names no one", captures: barrier, env: passingEnv(nil),
			maps: configMapsInMemory{"envoy/envoy-nats-config": {"auth.conf": authConfOf("    {\"nkey\": \"" + userC + "\", \"permissions\": {\"publish\": {\"allow\": [\">\"]}}}")}},
			want: map[string][]string{"notifications.envoy.hold.barrier": {"the static user of nkey " + userC + ", whose name auth.conf does not give, no writer of notifications.envoy.hold.barrier, can publish on it"}}},
		{name: "a static user an import of its account carries onto the family", captures: barrier, env: passingEnv(nil),
			maps: configMapsInMemory{"envoy/envoy-nats-config": {"auth.conf": authConfOf(namedUser("edge-a", userA, `"notifications.agent.>"`)) +
				"accounts {\n  CLIENTS {\n" +
				`    imports: [{"service": {"account": "JETSTREAM", "subject": "notifications.envoy.hold.barrier"}, "to": "harmless.barrier"}]` + "\n" +
				"    users: [\n" + namedUser("edge-c", userD, `"harmless.>"`) + "\n    ]\n  }\n  JETSTREAM {\n" +
				`    exports: [{"service": "notifications.envoy.hold.barrier"}]` + "\n  }\n}\n"}},
			want: map[string][]string{"notifications.envoy.hold.barrier": {"the static user edge-c, no writer of notifications.envoy.hold.barrier, can publish on it"}}},
		{name: "a family no row covers", captures: []string{"notifications.envoy.agentinput.cut"}, env: passingEnv(nil), maps: harmlessUsers(),
			table: &familyTable{builders: natsgrant.Builders()},
			want:  map[string][]string{"notifications.envoy.agentinput.cut": {"no row of the release's family table covers it"}}},
		{name: "an unset auth.conf input", captures: barrier, env: passingEnv(map[string]string{"ENVOY_TOPOLOGY_AUTH_CONF": "<unset>"}), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.hold.barrier": {"ENVOY_TOPOLOGY_AUTH_CONF is unset, so the hub's static users are not read"}}},
		{name: "a failed auth.conf read", captures: barrier, env: passingEnv(map[string]string{"ENVOY_TOPOLOGY_AUTH_CONF": "envoy/missing"}), maps: harmlessUsers(),
			want: map[string][]string{"notifications.envoy.hold.barrier": {"read the hub's static users: read the ConfigMap envoy/missing: status 404"}}},
		{name: "an auth.conf with an account key the census does not know", captures: barrier, env: passingEnv(nil),
			maps: configMapsInMemory{"envoy/envoy-nats-config": {"auth.conf": authConfOf(namedUser("edge-a", userA, `"notifications.agent.>"`)) +
				"accounts {\n  CLIENTS {\n    mappings: {\"harmless.>\": \"notifications.envoy.hold.barrier\"}\n  }\n}\n"}},
			want: map[string][]string{"notifications.envoy.hold.barrier": {"read the key auth.conf of the ConfigMap envoy/envoy-nats-config: accounts.CLIENTS holds the key mappings, which the census does not know"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if verdicts := verdictsOf(c.run(t)); !sameVerdicts(verdicts, c.want) {
				t.Fatalf("the deny read judged %v, want %v", verdicts, c.want)
			}
		})
	}
}

// The release's own rows cover every gated family, and none of its builders reaches one it does not
// write, so a run that captures them all finds a fault in none. The breaks it catches are a gated
// family with no row, an empty table and a builder of the release that reaches one.
func TestTheReleasesOwnTableFindsNoFaultInAnyGatedFamily(t *testing.T) {
	t.Parallel()
	want := map[string][]string{}
	for _, family := range gatedFamilies {
		want[family] = nil
	}
	got := readCase{captures: []string{">"}, env: passingEnv(nil), maps: harmlessUsers()}.run(t)
	if verdicts := verdictsOf(got); !sameVerdicts(verdicts, want) {
		t.Fatalf("the deny read judged %v, want %v", verdicts, want)
	}
}

// The deny read judges each builder of the release: on a row that captures every subject and names
// no writer, it names each one. The break it catches is a builder left out of its table.
func TestTheDenyReadJudgesEachBuilderOfTheRelease(t *testing.T) {
	t.Parallel()
	table := releasedFamilies()
	table.families = []staticcensus.Family{{Capture: ">"}}
	var want []string
	for _, builder := range natsgrant.Builders() {
		want = append(want, "the builder "+builder.Name+", no writer of >, can publish on it")
	}
	if got := (&denyRead{table: table}).familyReasons(">", staticcensus.StaticUsers{}); !slices.Equal(got, want) {
		t.Fatalf("the deny read names %q, want %q", got, want)
	}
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

// Each family left out of the gate is a protected family by its own name, and a subject that every
// released listener's stream carries covers it. The breaks it catches are a family left out that
// production does not capture, which a run would then capture with no deny read, and a name that
// fits no protected family.
func TestEachFamilyLeftOutOfTheGateIsOneProductionCaptures(t *testing.T) {
	t.Parallel()
	for _, family := range capturedFamilies {
		if !slices.ContainsFunc(natsgrant.ProtectedFamilies(), func(row natsgrant.ProtectedFamily) bool { return row.Capture == family }) {
			t.Errorf("%s is no family of natsgrant.ProtectedFamilies", family)
		}
		if !slices.ContainsFunc(bus.StreamCarriedSubjects(), func(subject string) bool { return contracts.FilterCovers(subject, family) }) {
			t.Errorf("the listener's stream does not carry %s, so production does not capture it", family)
		}
	}
}
