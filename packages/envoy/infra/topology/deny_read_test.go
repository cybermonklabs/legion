package topology

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func fixtureTable() familyTable {
	return tableOf([]Family{
		{"notifications.envoy.mailbox.>", []string{"kind:fanout", "Operator(held)"}},
		{"notifications.envoy.hold.barrier", []string{"Operator(held)", "static:holder"}},
		{"notifications.envoy.control.>", []string{"kind:catchup-store", "kind:fanout"}},
		{"notifications.envoy.kept.fence.>", []string{"Listener"}},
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
	userE = "UDLC6ALKD36R4T67PE7LILGYIRY6DOU7BTYE2EUHWXGHD5QWFB6LRY4B"
)

// authConfOf renders users as the hub render writes auth.conf: each user on one line beneath a
// comment naming it.
func authConfOf(users ...string) string {
	return "# envoy hub\nauthorization {\n  users: [\n" + strings.Join(users, "\n") + "\n  ]\n}\n"
}

func namedUser(name, key, allow string) string {
	return "    # " + name + "\n    {\"nkey\": \"" + key + "\", \"permissions\": {\"publish\": {\"allow\": [" + allow + "]}, \"subscribe\": {\"allow\": [\"_INBOX.>\"]}}}"
}

func accountsOf(accounts ...string) string {
	return "accounts {\n" + strings.Join(accounts, "\n") + "\n}\n"
}

func accountOf(name, rules string, users ...string) string {
	return "  " + name + " {\n" + rules + "    users: [\n" + strings.Join(users, "\n") + "\n    ]\n  }"
}

func clientsOf(allow, rules string) string {
	return accountOf("CLIENTS", rules, namedUser("edge-c", userD, allow))
}

func storeOf(rules string) string {
	return accountOf("JETSTREAM", rules, namedUser("store", userE, `"$JS.API.>"`))
}

func serviceImport(account, subject, to string) string {
	return `    imports: [{service: {account: ` + account + `, subject: "` + subject + `"}, to: "` + to + `"}]` + "\n"
}

func exportOf(kind, subject string) string {
	return `    exports: [{` + kind + `: "` + subject + `"}]` + "\n"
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
				accountsOf(clientsOf(`"harmless.>"`, serviceImport("JETSTREAM", "notifications.envoy.hold.barrier", "harmless.barrier")),
					storeOf(exportOf("service", "notifications.envoy.hold.barrier")))}},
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

type censusCase struct {
	name     string
	authConf string
	families []Family
	captured []string
	want     map[string][]string
	refused  []string
}

// v45Captured is every subject a stream of the topology table of release legion-envoy-v45.0.0
// captures, read from topology.Declared() at that tag (packages/envoy/topology/topology.go and
// intake.go, with cievidence's subjects from packages/envoy/cievidence/names.go): no protected
// family among them.
var v45Captured = []string{
	"$KV.envoy_listener.>",
	"envoy-measure.>",
	"$KV.legion_tasks.>",
	"$KV.envoy_private_projects.>",
	"notifications.ci.>",
	"envoy.intake.deliveries.github.>",
	"envoy.intake.deliveries.slack.>",
	"envoy.intake.deliveries.fence",
	"$O.envoy_intake_bodies.C.>",
	"$O.envoy_intake_bodies.M.>",
	"envoy.ci.copies.>",
	"envoy.ci.receipts.>",
}

func censusTable(alsoWriters ...string) []Family {
	return []Family{
		{Capture: "notifications.envoy.hold.barrier", Writers: append([]string{"Operator(held)", "static:holder"}, alsoWriters...)},
		{Capture: "notifications.envoy.control.>", Writers: append([]string{"kind:fanout"}, alsoWriters...)},
	}
}

func stackUsers(more ...string) string {
	return authConfOf(append([]string{namedUser("holder", userA, `"notifications.envoy.hold.barrier"`), namedUser("edge-a", userB, `"notifications.agent.>"`)}, more...)...)
}

func refusedOf(capture string, users ...string) []string {
	refused := make([]string, len(users))
	for i, user := range users {
		refused[i] = user + ", no writer of " + capture + ", can publish on it"
	}
	return refused
}

// The census of one stack's rendered static users judges each row of the family table whose
// capture overlaps a subject the stack captures, a wider capture included, and no other row: a
// user that allows notifications.> is judged on no row of the captures of legion-envoy-v45.0.0,
// which hold no protected family, and on the mailbox row where notifications.envoy.mailbox.> or
// notifications.envoy.> is captured. For each judged row it lists each static user that can publish
// on it: whose publish allow minus deny reaches the capture, or reaches the local subject of a
// service import of its account whose subject, or a mapping of that subject in the exporting
// account, reaches it, or the subject of a stream import another account takes from its account
// onto it, or a chain of those; a mapping's placeholder widens the subject from that token on. It
// refuses each one the row does not name a writer, and a user auth.conf names no one whatever the
// row names, and still returns the census; a user each row names, a deny that covers the captures,
// a user whose only rights on a capturing stream are its configuration calls
// ($JS.API.STREAM.CREATE, UPDATE and INFO of the stream), which publish under no capture, an import
// whose local subject the user cannot publish on and a mapping of the user's own account onto a
// subject its allow does not reach, which nats-server checks the allow against, pass. An empty
// table, no captured subject, an auth.conf it cannot read and an import of neither a service nor a
// stream are refused. Each case's break is the rule it names dropped from the census.
func TestTheStaticUserCensusRefusesEachPublisherTheTableDoesNotName(t *testing.T) {
	t.Parallel()
	edgeB := namedUser("edge-b", userC, `">"`)
	unnamed := "    {\"nkey\": \"" + userC + "\", \"permissions\": {\"publish\": {\"allow\": [\">\"]}}}"
	const hold, control, mailbox = "notifications.envoy.hold.barrier", "notifications.envoy.control.>", "notifications.envoy.mailbox.>"
	bothRows := []string{hold, control}
	listener := namedUser("listener", userC, `"notifications.>"`)
	mailboxTable := append(censusTable(), Family{Capture: mailbox, Writers: []string{"kind:fanout", "Operator(held)"}})
	for _, c := range []censusCase{
		{name: "a passing stack", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"harmless.>"`, serviceImport("JETSTREAM", "jobs.run", "harmless.run")), storeOf(exportOf("service", "jobs.run"))),
			want:     map[string][]string{hold: {"static:holder"}, control: nil}},
		{name: "a rendered user the inventory does not name", families: censusTable(), authConf: stackUsers(edgeB),
			want:    map[string][]string{hold: {"static:holder", "static:edge-b"}, control: {"static:edge-b"}},
			refused: append(refusedOf(hold, "the static user edge-b"), refusedOf(control, "the static user edge-b")...)},
		{name: "that user once each row names it a writer", families: censusTable("static:edge-b"), authConf: stackUsers(edgeB),
			want: map[string][]string{hold: {"static:holder", "static:edge-b"}, control: {"static:edge-b"}}},
		{name: "a user auth.conf names no one, whatever the rows name", families: censusTable("nkey:"+userC, "static:", ""), authConf: stackUsers(unnamed),
			want: map[string][]string{hold: {"static:holder", "nkey:" + userC}, control: {"nkey:" + userC}},
			refused: append(refusedOf(hold, "the static user of nkey "+userC+", whose name auth.conf does not give"),
				refusedOf(control, "the static user of nkey "+userC+", whose name auth.conf does not give")...)},
		{name: "a deny that covers the captures", families: censusTable(),
			authConf: stackUsers("    # edge-b\n    {\"nkey\": \"" + userC + "\", \"permissions\": {\"publish\": {\"allow\": [\">\"], \"deny\": [\"notifications.envoy.>\"]}}}"),
			want:     map[string][]string{hold: {"static:holder"}, control: nil}},
		{name: "stream configuration calls of the capturing stream, CREATE, UPDATE and INFO, are no publish under its capture", families: censusTable(),
			authConf: stackUsers(namedUser("stream-maker", userC,
				`"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS", "$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS", "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"`)),
			want: map[string][]string{hold: {"static:holder"}, control: nil}},
		{name: "a service import that carries a publish onto a capture", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"harmless.>"`, serviceImport("JETSTREAM", "notifications.envoy.control.jobs", "harmless.jobs")),
				storeOf(exportOf("service", "notifications.envoy.control.jobs"))),
			want:    map[string][]string{hold: {"static:holder"}, control: {"static:edge-c"}},
			refused: refusedOf(control, "the static user edge-c")},
		{name: "a service import whose local subject the user cannot publish on", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"other.>"`, serviceImport("JETSTREAM", "notifications.envoy.control.jobs", "harmless.jobs")),
				storeOf(exportOf("service", "notifications.envoy.control.jobs"))),
			want: map[string][]string{hold: {"static:holder"}, control: nil}},
		{name: "a mapping of the exporting account", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"harmless.>"`, serviceImport("JETSTREAM", "jobs.in", "harmless.jobs")),
				storeOf(exportOf("service", "jobs.in")+`    mappings: {"jobs.in": "`+hold+`"}`+"\n")),
			want:    map[string][]string{hold: {"static:holder", "static:edge-c"}, control: nil},
			refused: refusedOf(hold, "the static user edge-c")},
		{name: "a mapping whose destination takes a wildcard, widened past it", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"harmless.>"`, serviceImport("JETSTREAM", "jobs.hold", "harmless.jobs")),
				storeOf(exportOf("service", "jobs.*")+`    mappings: {"jobs.*": [{destination: "notifications.envoy.{{wildcard(1)}}.barrier", weight: 100}]}`+"\n")),
			want:    map[string][]string{hold: {"static:holder", "static:edge-c"}, control: {"static:edge-c"}},
			refused: append(refusedOf(hold, "the static user edge-c"), refusedOf(control, "the static user edge-c")...)},
		{name: "a mapping of the user's own account, whose destination its allow does not reach", families: censusTable(),
			authConf: stackUsers() + accountsOf(
				clientsOf(`"harmless.>"`, exportOf("stream", "notifications.envoy.control.x")+`    mappings: {"harmless.jobs": "notifications.envoy.control.x"}`+"\n"),
				storeOf(`    imports: [{stream: {account: CLIENTS, subject: "notifications.envoy.control.x"}}]`+"\n")),
			want: map[string][]string{hold: {"static:holder"}, control: nil}},
		{name: "a stream import another account takes from the user's account", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"events.>"`, exportOf("stream", "events.>")),
				storeOf(`    imports: [{stream: {account: CLIENTS, subject: "events.>"}, prefix: "notifications.envoy.control"}]`+"\n")),
			want:    map[string][]string{hold: {"static:holder"}, control: {"static:edge-c"}},
			refused: refusedOf(control, "the static user edge-c")},
		{name: "a chain of service imports", families: censusTable(),
			authConf: stackUsers() + accountsOf(
				clientsOf(`"harmless.>"`, serviceImport("RELAY", "relay.in", "harmless.relay")),
				storeOf(exportOf("service", hold)),
				accountOf("RELAY", exportOf("service", "relay.in")+serviceImport("JETSTREAM", hold, "relay.in"))),
			want:    map[string][]string{hold: {"static:holder", "static:edge-c"}, control: nil},
			refused: refusedOf(hold, "the static user edge-c")},
		{name: "legion-envoy-v45.0.0 captures no protected family, so a user that allows notifications.> is judged on no row",
			families: mailboxTable, authConf: stackUsers(listener), captured: v45Captured, want: map[string][]string{}},
		{name: "a captured notifications.envoy.mailbox.> judges the mailbox row alone",
			families: mailboxTable, authConf: stackUsers(listener), captured: append(slices.Clone(v45Captured), mailbox),
			want: map[string][]string{mailbox: {"static:listener"}}, refused: refusedOf(mailbox, "the static user listener")},
		{name: "a wider captured notifications.envoy.> judges each row under it",
			families: mailboxTable, authConf: stackUsers(listener), captured: append(slices.Clone(v45Captured), "notifications.envoy.>"),
			want:    map[string][]string{hold: {"static:holder", "static:listener"}, control: {"static:listener"}, mailbox: {"static:listener"}},
			refused: slices.Concat(refusedOf(hold, "the static user listener"), refusedOf(control, "the static user listener"), refusedOf(mailbox, "the static user listener"))},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			captured := c.captured
			if captured == nil {
				captured = bothRows
			}
			census, err := StaticUserCensus(c.authConf, c.families, captured)
			got := map[string][]string{}
			var judged []string
			for _, row := range census {
				judged = append(judged, row.Capture)
				got[row.Capture] = row.Publishers
			}
			var wantJudged []string
			for _, row := range c.families {
				if _, judges := c.want[row.Capture]; judges {
					wantJudged = append(wantJudged, row.Capture)
				}
			}
			var refused []string
			if err != nil {
				refused = strings.Split(err.Error(), "\n")
			}
			if !slices.Equal(judged, wantJudged) || !sameVerdicts(got, c.want) || !slices.Equal(refused, c.refused) {
				t.Fatalf("the census judged %v as %v, refusing %q; want %v in the table's order as %v, refusing %q", judged, got, refused, wantJudged, c.want, c.refused)
			}
		})
	}
	for _, c := range []struct {
		name, authConf string
		families       []Family
		captured       []string
		refusal        string
	}{
		{name: "an empty family table", authConf: stackUsers(edgeB), captured: bothRows,
			refusal: "the family table is empty, so the census judges no capture's writers"},
		{name: "no captured subject", authConf: stackUsers(listener), families: mailboxTable, captured: []string{},
			refusal: "no subject is captured, so the census judges no capture's writers"},
		{name: "an auth.conf it cannot read", authConf: "authorization {\n", families: censusTable(), captured: bothRows,
			refusal: "read the static users of auth.conf: "},
		{name: "an import of neither a service nor a stream", families: censusTable(), captured: bothRows,
			authConf: stackUsers() + accountsOf(clientsOf(`"harmless.>"`, `    imports: [{to: "harmless.jobs"}]`+"\n")),
			refusal:  "read the static users of auth.conf: accounts.CLIENTS imports[0] is no import of one service or one stream that names its account and subject"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			census, err := StaticUserCensus(c.authConf, c.families, c.captured)
			if err == nil || census != nil || !strings.HasPrefix(err.Error(), c.refusal) {
				t.Fatalf("the census is %v, refusing %v; want no census and a refusal starting %q", census, err, c.refusal)
			}
		})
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
