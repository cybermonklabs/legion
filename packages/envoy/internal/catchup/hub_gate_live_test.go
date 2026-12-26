//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
)

// The builds the hub tests' servers announce: the two patched builds their rules list, the earlier
// one a rollback's; builds of the listed one's version at an unlisted commit, with no commit, and
// at the earlier one's commit; the listed commit under another version; the minimum their rules
// set, a later release, and a version their rules refuse whatever the minimum. Each patched build
// is below the minimum.
var (
	listedBuild   = natsversion.HubBuild{Version: "2.15.4", GitCommit: "abc1234"}
	earlierBuild  = natsversion.HubBuild{Version: "2.15.3", GitCommit: "0ffee00"}
	unlistedBuild = natsversion.HubBuild{Version: "2.15.4", GitCommit: "def5678"}
	noCommitBuild = natsversion.HubBuild{Version: "2.15.4"}
	swappedBuild  = natsversion.HubBuild{Version: "2.15.4", GitCommit: "0ffee00"}
	crossedBuild  = natsversion.HubBuild{Version: "2.15.5", GitCommit: "abc1234"}
	minimumBuild  = natsversion.HubBuild{Version: "2.15.6", GitCommit: "1a2b3c4"}
	laterBuild    = natsversion.HubBuild{Version: "2.16.0", GitCommit: "5d6e7f8"}
	refusedBuild  = natsversion.HubBuild{Version: "2.15.7", GitCommit: "9a8b7c6"}
)

// hubBuilds are the builds the TestCatchupServesExactlyWhereTheSharedHubCheckPasses tests run
// against, by the name their subtests give each.
var hubBuilds = []struct {
	name  string
	build natsversion.HubBuild
}{
	{"listed", listedBuild},
	{"earlier", earlierBuild},
	{"unlisted", unlistedBuild},
	{"no_commit", noCommitBuild},
	{"swapped", swappedBuild},
	{"crossed", crossedBuild},
	{"minimum", minimumBuild},
	{"later", laterBuild},
	{"refused", refusedBuild},
}

// hubRule is the hub rule of one state of the table: General set or not; a hold that names
// catch-up and fan-out ("catchup"), names only the role service ("role"), or none ("none"); and
// the minimum set or not. Each lists the patched builds listedBuild and earlierBuild and refuses
// refusedBuild's version.
func hubRule(general bool, hold string, minimum bool) natsversion.HubRule {
	rule := natsversion.HubRule{Patched: []natsversion.HubBuild{listedBuild, earlierBuild}, Refused: []string{refusedBuild.Version}, General: general}
	switch hold {
	case "catchup":
		rule.Hold = []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut}
	case "role":
		rule.Hold = []natsversion.Service{natsversion.ServiceRoleService}
	}
	if minimum {
		rule.Minimum = minimumBuild.Version
	}
	return rule
}

// servesUnder is v45's table of where catch-up serves, as this test states it apart from the
// shared check: with no minimum, neither General nor a hold that names catch-up applies the list
// to catch-up, so the check stays held off and every build serves; where it applies, a listed
// patched build serves, by its version and commit together, and with a minimum set a release at or
// above it that the rule does not refuse serves too.
func servesUnder(general bool, hold string, minimum bool, build string) bool {
	if !minimum && !general && hold != "catchup" {
		return true
	}
	if build == "listed" || build == "earlier" {
		return true
	}
	return minimum && (build == "minimum" || build == "later")
}

// announced has a proxy name build in the first INFO of each connection that opens through it.
func announced(build natsversion.HubBuild) func(*testnats.Proxy) {
	return func(p *testnats.Proxy) { p.AnnounceBuild(build.Version, build.GitCommit) }
}

// unread has a proxy name, in the first INFO of each connection that opens through it, a build
// the hub check cannot read.
func unread(p *testnats.Proxy) { p.AnnounceUnreadableBuild() }

// hubConnections are what each connection kind of a replica first reads through its proxy.
type hubConnections struct {
	pinned, storage, answering func(*testnats.Proxy)
	// sending is nil where the replica dials its sending connections through the answering proxy, and
	// they read what that announces.
	sending func(*testnats.Proxy)
}

// all is hubConnections reading announce on every kind.
func all(announce func(*testnats.Proxy)) hubConnections {
	return hubConnections{pinned: announce, storage: announce, answering: announce}
}

// apply sets what each connection kind of p reads from its next connection on. The answering
// proxy sits in front of the storage proxy, so it announces what the answering connection reads
// whatever the storage proxy announces.
func (c hubConnections) apply(p *replica) {
	c.pinned(p.pinned)
	c.storage(p.proxy)
	c.answering(p.answer)
}

// hubReplica is a replica of the hub tests and its log.
type hubReplica struct {
	*replica
	logs *logtest.Buffer
	// taken is how many of the replica's publishes the test has read past (since).
	taken, pinnedTaken int
	// sending is the proxy of its sending connections, nil where they dial through the answering one.
	sending *testnats.Proxy
}

// launchHub starts a replica on member 0 under rule, whose connections first read what reads
// says, and returns once its Start returns, whether it then serves or not.
func (r *rig) launchHub(t *testing.T, rule natsversion.HubRule, reads hubConnections, config replicaConfig) *hubReplica {
	t.Helper()
	if err := rule.Invalid(); err != nil {
		t.Fatalf("the hub rule %+v is one no release may carry: %v", rule, err)
	}
	logs := &logtest.Buffer{}
	config.logger = slog.New(slog.NewJSONHandler(logs, nil))
	config.hubGate = catchuptest.HubGateWith(t, rule)
	config.announce = reads.apply
	var sending *testnats.Proxy
	if reads.sending != nil {
		sending = testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.ProxyRecordSubjects())
		reads.sending(sending)
		config.hooks.SendingURLs = []string{sending.URL()}
	}
	return &hubReplica{replica: r.on(t).launch("hub", 0, config), logs: logs, sending: sending}
}

// hubChecks is each run of the replica's hub check its log holds, in order.
func (h *hubReplica) hubChecks(t *testing.T) []map[string]any {
	t.Helper()
	var checks []map[string]any
	for _, line := range logtest.JSONLines(t, h.logs.String()) {
		if line["msg"] == catchup.HubCheckLine {
			checks = append(checks, line)
		}
	}
	return checks
}

// read is what check logged it read of the connection kind: the build its server's INFO named, or
// that it could read none.
func read(check map[string]any, kind string) (build natsversion.HubBuild, unreadable, logged bool) {
	connection, ok := check[kind].(map[string]any)
	if !ok {
		return natsversion.HubBuild{}, false, false
	}
	if _, failed := connection["error"]; failed {
		return natsversion.HubBuild{}, true, true
	}
	version, _ := connection["version"].(string)
	commit, _ := connection["git_commit"].(string)
	return natsversion.HubBuild{Version: version, GitCommit: commit}, false, true
}

// verdict is check's verdict: "passes", or the refusal it logged.
func verdict(check map[string]any) string {
	v, _ := check["verdict"].(string)
	return v
}

// requireRead fails t unless check logged, for each kind of kinds, the build want.
func requireRead(t *testing.T, check map[string]any, want natsversion.HubBuild, kinds ...string) {
	t.Helper()
	for _, kind := range kinds {
		if build, unreadable, logged := read(check, kind); !logged || unreadable || build != want {
			t.Errorf("the hub check logged, of the %s connection, %+v (unreadable %t, logged %t), want %+v: %v", kind, build, unreadable, logged, want, check)
		}
	}
}

// since is every subject the replica published on its connections since the last since, once the
// server has read everything its connections sent before the call.
func (h *hubReplica) since(t *testing.T) []string {
	t.Helper()
	if err := catchup.FlushForTest(testwait.Context(t), h.service); err != nil {
		t.Fatalf("flush the replica's connections: %v", err)
	}
	subjects, pinned := h.subjects(t), h.pinnedSubjects(t)
	fresh := slices.Concat(subjects[h.taken:], pinned[h.pinnedTaken:])
	h.taken, h.pinnedTaken = len(subjects), len(pinned)
	if h.sending != nil {
		fresh = append(fresh, h.sending.TakeSubjects(t)...)
	}
	return fresh
}

// requireRefuses fails t unless the replica serves nothing, as v45 states a refusing hub check:
// member 0 lists no subscription of its endpoints or under $SRV.; $SRV.PING.envoy-catchup and a
// request of each type that catch-up answers have no responder; its connections published no write
// since the test last read them (since); /healthz answers 200 and /readyz 503, each healthy, since
// readiness reports the hub check beside the replica's own health; and envoy_catchup_start_waiting
// is 0, since a refusal is no wait.
func (h *hubReplica) requireRefuses(t *testing.T, r *rig) {
	t.Helper()
	h.requireServesNothing(t, r, "while its hub check refuses", http.StatusServiceUnavailable)
}

func (h *hubReplica) requireServesNothing(t *testing.T, r *rig, what string, readyz int, allowed ...string) {
	t.Helper()
	if subs := catchupSubscriptions(t, r.cluster, 0); len(subs) > 0 {
		t.Errorf("%s, member %s lists the replica's subscriptions %v, want none of catch-up's", what, r.cluster.Name(0), subs)
	}
	if answer, err := r.operator.RequestWithContext(testwait.Context(t), "$SRV.PING."+catchup.ServiceName, nil); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Errorf("%s, $SRV.PING.%s answered %v (%v), want no responder", what, catchup.ServiceName, answer, err)
	}
	answersNoRequest(t, r, what)
	writes := slices.DeleteFunc(startWrites(h.since(t)), func(subject string) bool { return slices.Contains(allowed, subject) })
	if len(writes) > 0 {
		t.Errorf("%s, the replica's connections published %v, want no write but those on %v", what, writes, allowed)
	}
	requireHealthAnswers(t, h.service, listenerwire.Health{Status: listenerwire.HealthHealthy}, http.StatusOK, readyz)
	if got := scrape(t, h.service).values[catchup.StartWaitingSeries]; got != 0 {
		t.Errorf("%s, %s is %d, want 0", what, catchup.StartWaitingSeries, got)
	}
}

// requireServes fails t unless the replica serves: every member holds the interest of each of its
// endpoints, $SRV.PING.envoy-catchup is answered, a request of each type that catch-up answers gets
// its result, the stored reads only where the rig gave the replica its slot clock, both health
// routes answer 200 healthy, and envoy_catchup_start_waiting is 0.
func (h *hubReplica) requireServes(t *testing.T, r *rig) {
	t.Helper()
	for _, subject := range catchuptest.EndpointSubjects() {
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, strings.ReplaceAll(subject, "*", "interest"))
	}
	if _, err := r.operator.RequestWithContext(testwait.Context(t), "$SRV.PING."+catchup.ServiceName, nil); err != nil {
		t.Errorf("$SRV.PING.%s: %v", catchup.ServiceName, err)
	}
	if h.slotRun != nil {
		r.on(t).cover(h.replica)
	}
	answersEachRequest(t, r, h.slotRun != nil)
	requireHealthAnswers(t, h.service, listenerwire.Health{Status: listenerwire.HealthHealthy}, http.StatusOK, http.StatusOK)
	if got := scrape(t, h.service).values[catchup.StartWaitingSeries]; got != 0 {
		t.Errorf("while the replica serves, %s is %d, want 0", catchup.StartWaitingSeries, got)
	}
}

// startCheck is the replica's hub check at its start: its first run, which Start has logged once
// it returns.
func (h *hubReplica) startCheck(t *testing.T) map[string]any {
	t.Helper()
	checks := h.hubChecks(t)
	if len(checks) == 0 {
		t.Fatalf("the replica logged no run of its hub check by the end of its Start:\n%s", h.logs.String())
	}
	return checks[0]
}

func servesWhereTheSharedCheckPasses(t *testing.T, part, parts int) {
	r := newRig(t, startCallers)
	setOrUnset := map[bool]string{true: "set", false: "unset"}
	row := 0
	for _, general := range []bool{false, true} {
		for _, hold := range []string{"catchup", "role", "none"} {
			for _, minimum := range []bool{false, true} {
				for _, build := range hubBuilds {
					row++
					if row%parts != part%parts {
						continue
					}
					name := fmt.Sprintf("general_%s_hold_%s_min_%s_%s", setOrUnset[general], hold, setOrUnset[minimum], build.name)
					t.Run(name, func(t *testing.T) {
						rule := hubRule(general, hold, minimum)
						want := servesUnder(general, hold, minimum, build.name)
						shared := rule.Refusal(testwait.Context(t), natsversion.ServiceCatchUp, func(context.Context) (natsversion.HubBuild, error) { return build.build, nil })
						if (shared == nil) != want {
							t.Fatalf("the shared check answers %v for %+v under %+v, where v45's table says catch-up serves: %t", shared, build.build, rule, want)
						}
						h := r.launchHub(t, rule, all(announced(build.build)), replicaConfig{})
						check := h.startCheck(t)
						requireRead(t, check, build.build, "pinned", "storage", "answering")
						if passes := verdict(check) == catchup.HubCheckPasses; passes != want {
							t.Errorf("the hub check's verdict is %q, want it to pass: %t", verdict(check), want)
						}
						if want {
							h.requireServes(t, r)
						} else {
							h.requireRefuses(t, r)
						}
					})
				}
			}
		}
	}
}

// Catch-up serves exactly where the shared hub check passes for service catch-up: over every
// combination of General set or unset, a hold that names catch-up and fan-out, names only the role
// service, or none, and a minimum set or unset, against servers that announce the listed patched
// build, an unlisted build of its version, the minimum, a later release and a refused version, the
// replica serves where v45's table says, which the shared check itself answers, and in each case
// its log names each connection's build and the verdict, and envoy_catchup_start_waiting is 0.
// The table's rows are dealt by their index into twelve parts, each a test on a rig of its own; this
// is the first.
func TestCatchupServesExactlyWhereTheSharedHubCheckPassesPart1Of12(t *testing.T) {
	servesWhereTheSharedCheckPasses(t, 1, 12)
}

func TestCatchupServesExactlyWhereTheSharedHubCheckPassesPart2Of12(t *testing.T) {
	servesWhereTheSharedCheckPasses(t, 2, 12)
}

func TestCatchupServesExactlyWhereTheSharedHubCheckPassesPart3Of12(t *testing.T) {
	servesWhereTheSharedCheckPasses(t, 3, 12)
}

func TestCatchupServesExactlyWhereTheSharedHubCheckPassesPart4Of12(t *testing.T) {
	servesWhereTheSharedCheckPasses(t, 4, 12)
}

func TestCatchupServesExactlyWhereTheSharedHubCheckPassesPart5Of12(t *testing.T) {
	servesWhereTheSharedCheckPasses(t, 5, 12)
}

func TestCatchupServesExactlyWhereTheSharedHubCheckPassesPart6Of12(t *testing.T) {
	servesWhereTheSharedCheckPasses(t, 6, 12)
}

func TestCatchupServesExactlyWhereTheSharedHubCheckPassesPart7Of12(t *testing.T) {
	servesWhereTheSharedCheckPasses(t, 7, 12)
}

func TestCatchupServesExactlyWhereTheSharedHubCheckPassesPart8Of12(t *testing.T) {
	servesWhereTheSharedCheckPasses(t, 8, 12)
}

func TestCatchupServesExactlyWhereTheSharedHubCheckPassesPart9Of12(t *testing.T) {
	servesWhereTheSharedCheckPasses(t, 9, 12)
}

func TestCatchupServesExactlyWhereTheSharedHubCheckPassesPart10Of12(t *testing.T) {
	servesWhereTheSharedCheckPasses(t, 10, 12)
}

func TestCatchupServesExactlyWhereTheSharedHubCheckPassesPart11Of12(t *testing.T) {
	servesWhereTheSharedCheckPasses(t, 11, 12)
}

func TestCatchupServesExactlyWhereTheSharedHubCheckPassesPart12Of12(t *testing.T) {
	servesWhereTheSharedCheckPasses(t, 12, 12)
}

// heldRule is a rule under which the hub check applies to catch-up: a hold that names catch-up and
// fan-out, on the listed patched build.
func heldRule() natsversion.HubRule { return hubRule(false, "catchup", false) }

// requireUnread fails t unless check refused with natsversion.ErrHubUnread and logged that it
// could read no build of the connection kind.
func requireUnread(t *testing.T, check map[string]any, kind string) {
	t.Helper()
	if _, unreadable, _ := read(check, kind); !unreadable {
		t.Errorf("the hub check logged a build of the %s connection, want none it could read: %v", kind, check)
	}
	if !strings.Contains(verdict(check), natsversion.ErrHubUnread.Error()) {
		t.Errorf("the hub check's verdict is %q, want natsversion.ErrHubUnread", verdict(check))
	}
}

// replaced drops the connections behind proxy and lets them connect again once announce is what
// the proxy's new connections read: a storage or answering connection reconnects through it, and
// a pinned connection is dialled again through it, reaching the same server.
func replaced(proxy *testnats.Proxy, announce func(*testnats.Proxy)) {
	announce(proxy)
	proxy.Cut()
	proxy.Restore()
}

// replacedSeen answers, once taken before kind's connection of h is replaced, whether the replica
// has seen its replacement: the storage or answering client has connected again after a
// connection event, or a pinned client other than the one standing now stands.
func (h *hubReplica) replacedSeen(t *testing.T, kind string) func() bool {
	t.Helper()
	var client *bus.Client
	switch kind {
	case "pinned":
		before := catchup.PinnedClientForTest(h.service)
		return func() bool {
			now := catchup.PinnedClientForTest(h.service)
			return now != nil && now != before
		}
	case "storage":
		client = catchup.StoreClientForTest(h.service)
	default:
		client = catchup.AnswerClientForTest(h.service)
	}
	changed := client.ConnectionChanged()
	return func() bool {
		select {
		case <-changed:
			return client.Connected()
		default:
			return false
		}
	}
}

// afterEvent waits until the replica has logged a run of its hub check, past the first after runs,
// that read kind's connection as holds says, and answers that run. Where seen is not nil, the wait
// also ends once the replica has seen the connection replaced (replacedSeen) and answers a
// registration sent after that, which a replica that does not check the new connection does and
// one that checks it and refuses does not; it fails t then.
func (h *hubReplica) afterEvent(t *testing.T, r *rig, after int, kind string, holds func(check map[string]any) bool, seen func() bool) map[string]any {
	t.Helper()
	c := r.on(t).contextOf(0, rigSession, 1)
	var answered bool
	check := testwait.Until(t, "a run of the hub check that read the "+kind+" connection's new server", func() (map[string]any, bool) {
		checks := h.hubChecks(t)
		for _, check := range checks[min(after, len(checks)):] {
			if holds(check) {
				return check, true
			}
		}
		if seen == nil || !seen() {
			return nil, false
		}
		ctx, cancel := context.WithTimeout(testwait.Context(t), time.Second)
		defer cancel()
		_, err := c.conn.RequestWithContext(ctx, c.subject(listenerwire.CatchupVerbRegister), encode(t, c.registerRequest()))
		answered = err == nil
		return nil, answered
	})
	if answered {
		t.Fatalf("after its %s connection was replaced, the replica answered a registration with no run of its hub check that read the new server:\n%s", kind, h.logs.String())
	}
	return check
}

// unreadOn reads check as a run that could read no build of kind's connection.
func unreadOn(kind string) func(map[string]any) bool {
	return func(check map[string]any) bool {
		_, unreadable, _ := read(check, kind)
		return unreadable
	}
}

// readOn reads check as a run that read build on kind's connection.
func readOn(kind string, build natsversion.HubBuild) func(map[string]any) bool {
	return func(check map[string]any) bool {
		got, unreadable, logged := read(check, kind)
		return logged && !unreadable && got == build
	}
}

// A replica whose pinned, storage or answering connection is on a server whose build the shared
// check cannot read serves nothing, as for a refused build, under a hold that names catch-up: in
// turn for each kind at the start; after a reconnect of the storage or the answering connection;
// and after a new dial of the pinned connection that reaches the same server, whose ID the check
// read before. A later reconnect or dial to a passing server serves again.
func TestAnUnreadServerOnAnyConnectionStopsServing(t *testing.T) {
	r := newRig(t, startCallers)
	// The rows after a reconnect or a new dial run first: a build that checks only at its start
	// answers a registration there, which fails the row at once, where a row at the start would wait
	// out its bound for a run of the check that never comes. So the rows at the start run only once
	// those pass.
	for _, row := range []struct{ name, kind string }{
		{"storage_after_reconnect", "storage"},
		{"answering_after_reconnect", "answering"},
		{"pinned_after_a_new_dial_to_the_same_server", "pinned"},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := r.launchHub(t, heldRule(), passingBut(row.kind, announced(listedBuild)), replicaConfig{})
			if v := verdict(h.startCheck(t)); v != catchup.HubCheckPasses {
				t.Fatalf("the hub check at the start refused: %q", v)
			}
			h.requireServes(t, r)
			var server string
			if row.kind == "pinned" {
				first, err := catchup.PinnedForTest(h.service)
				if err != nil {
					t.Fatalf("the serving replica has no pinned connection: %v", err)
				}
				server = first.Connection().ConnectedServerId()
			}

			after := len(h.hubChecks(t))
			seen := h.replacedSeen(t, row.kind)
			replaced(h.proxyOf(row.kind), unread)
			requireUnread(t, h.afterEvent(t, r, after, row.kind, unreadOn(row.kind), seen), row.kind)
			if row.kind == "pinned" {
				again := catchup.PinnedClientForTest(h.service)
				if again == nil || again.Connection().ConnectedServerId() != server {
					t.Fatalf("the new pinned dial reached another server than %s", server)
				}
			}
			h.since(t)
			h.requireRefuses(t, r)

			after = len(h.hubChecks(t))
			replaced(h.proxyOf(row.kind), announced(listedBuild))
			if v := verdict(h.afterEvent(t, r, after, row.kind, readOn(row.kind, listedBuild), nil)); v != catchup.HubCheckPasses {
				t.Errorf("the hub check after the %s connection reached a passing server refused: %q", row.kind, v)
			}
			h.requireServes(t, r)
		})
	}
	if t.Failed() {
		return
	}
	for _, kind := range []string{"pinned", "storage", "answering"} {
		t.Run(kind+"_at_start", func(t *testing.T) {
			h := r.launchHub(t, heldRule(), passingBut(kind, unread), replicaConfig{})
			requireUnread(t, h.startCheck(t), kind)
			h.requireRefuses(t, r)

			after := len(h.hubChecks(t))
			replaced(h.proxyOf(kind), announced(listedBuild))
			check := h.afterEvent(t, r, after, kind, readOn(kind, listedBuild), nil)
			if verdict(check) != catchup.HubCheckPasses {
				t.Errorf("the hub check after the %s connection reached a passing server refused: %q", kind, verdict(check))
			}
			h.requireServes(t, r)
		})
	}
}

func TestTheHubCheckLogsTheSocketItJudgedBeforeEndpointRegistration(t *testing.T) {
	r := newRig(t, startCallers)
	entered, release := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	defer free()
	var armed atomic.Bool
	reads := all(announced(listedBuild))
	reads.sending = announced(listedBuild)
	h := r.launchHub(t, heldRule(), reads, replicaConfig{
		hooks: catchup.Hooks{
			EndpointsFlush: func(ctx context.Context, flush func(context.Context) error) error {
				if armed.CompareAndSwap(true, false) {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return flush(ctx)
			},
		},
	})
	h.requireServes(t, r)
	after := len(h.hubChecks(t))
	replaced(h.answer, announced(unlistedBuild))
	refused := h.afterEvent(t, r, after, "answering", readOn("answering", unlistedBuild), nil)
	if verdict(refused) == catchup.HubCheckPasses {
		t.Fatalf("the unlisted answering socket passed: %v", refused)
	}
	h.since(t)
	h.requireRefuses(t, r)

	armed.Store(true)
	after = len(h.hubChecks(t))
	replaced(h.answer, announced(listedBuild))
	testwait.Receive(t, "endpoint registration after the passing hub judgment", entered)
	seen := h.replacedSeen(t, "answering")
	replaced(h.answer, announced(unlistedBuild))
	now, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	client := catchup.AnswerClientForTest(h.service)
	testwait.Until(t, "the unlisted answering socket to replace the judged socket", func() (natsversion.HubBuild, bool) {
		build, err := client.HubBuild(now)
		return build, seen() && err == nil && build == unlistedBuild
	})
	free()
	refused = h.afterEvent(t, r, after, "answering", readOn("answering", unlistedBuild), nil)
	if verdict(refused) == catchup.HubCheckPasses {
		t.Errorf("the new socket was logged beside the previous socket's passing verdict: %v", refused)
	}
	passed := false
	for _, check := range h.hubChecks(t)[after:] {
		build, unreadable, logged := read(check, "answering")
		if verdict(check) == catchup.HubCheckPasses {
			if !logged || unreadable || build != listedBuild {
				t.Errorf("the passing judgment logged %+v (unreadable %t, logged %t), want its listed socket: %v", build, unreadable, logged, check)
			}
			passed = true
		}
	}
	if !passed {
		t.Error("the passing judgment before endpoint registration was not logged")
	}
}

// A replica whose pinned connection ends keeps serving while it dials the next, under a hold that
// names catch-up: the closed connection leaves the hub check until its new dial, which the test
// holds past a slot renewal's due time, 5 seconds, and inside a slot's 15-second cutoff. Meanwhile
// member 0 keeps listing its endpoints, /readyz answers ready, a request of each type that catch-up
// answers is answered, and the replica admits the session's and the daemon's stored read; the runs
// of the check name no pinned connection. Once the dial reaches a passing server, the next run reads
// its build and passes, and the replica serves.
func TestAReplicaServesAgainAfterItsPinnedConnectionIsDialledToAPassingServer(t *testing.T) {
	r := newRig(t, startCallers)
	h := r.launchHub(t, heldRule(), all(announced(listedBuild)), replicaConfig{})
	h.requireServes(t, r)
	r.cover(h.replica)
	c := r.on(t).contextOf(0, rigSession, 1)
	c.registered(betaTopic)
	before := len(h.hubChecks(t))
	h.pinned.Cut()
	cut := h.slotRun.Now()
	testwait.Until(t, "the replica to drop its ended pinned connection", func() (bool, bool) {
		client, err := catchup.PinnedForTest(h.service)
		return client == nil && err != nil, client == nil && err != nil
	})
	asked := false
	for held := cut + 7*time.Second; h.slotRun.Now() < held; h.slotRun.Step(t, slotStep) {
		if subs := catchupSubscriptions(t, r.cluster, 0); len(subs) == 0 {
			t.Fatalf("while its pinned connection is dialled again, the replica holds no endpoint subscription on member %s:\n%s", r.cluster.Name(0), h.logs.String())
		}
		requireHealthAnswers(t, h.service, listenerwire.Health{Status: listenerwire.HealthHealthy}, http.StatusOK, http.StatusOK)
		if !asked && h.slotRun.Now()-cut > catchup.SlotRenewal {
			kinds := []string{string(listenerwire.CatchupStoredReadSession), listenerwire.CatchupDaemonReadKind}
			admitted := map[string]int64{}
			for _, kind := range kinds {
				admitted[kind] = admittedReads(t, h.service, kind)
			}
			for _, request := range startRequests(t, r.on(t), c) {
				request.ask(t, c)
			}
			for _, kind := range kinds {
				if n := admittedReads(t, h.service, kind) - admitted[kind]; n != 1 {
					t.Errorf("while the pinned connection is dialled again, the replica admitted %d %s reads, want the one sent", n, kind)
				}
			}
			asked = true
		}
	}
	for _, check := range h.hubChecks(t)[before:] {
		if _, _, logged := read(check, "pinned"); logged {
			t.Errorf("a run of the hub check while the pinned connection was closed read it: %v", check)
		}
		if verdict(check) != catchup.HubCheckPasses {
			t.Errorf("a run of the hub check while the pinned connection was closed refused: %q", verdict(check))
		}
	}
	after := len(h.hubChecks(t))
	h.pinned.Restore()
	check := testwait.Until(t, "a run of the hub check that read the new pinned connection", func() (map[string]any, bool) {
		checks := h.hubChecks(t)
		for _, check := range checks[min(after, len(checks)):] {
			if readOn("pinned", listedBuild)(check) {
				return check, true
			}
		}
		return nil, false
	})
	if verdict(check) != catchup.HubCheckPasses {
		t.Errorf("the hub check of the new pinned dial refused: %q", verdict(check))
	}
	h.requireServes(t, r)
}

// No collection pass runs while the hub check refuses: a replica serves under a hold that names
// catch-up and runs its first pass; then a creation record is written 73 hours before by the
// replica's clock, which a pass deletes, and its storage connection reconnects to a server that
// announces an unlisted build. Once the hub check refuses it, the test fires the wait before the
// next pass, and the replica logs that it starts no pass: it asks for no pass's hour mark, its
// connections publish no write and the creation record stays.
func TestNoCollectionPassRunsWhileTheCheckRefuses(t *testing.T) {
	r := newRig(t, startCallers)
	clock := &collectionClock{}
	// The replica's clock moves only when the test moves it, so each pass and each skipped pass is
	// followed by a wait of the whole passEvery, which the run asks the hook for, and the run stays
	// parked there until the test fires it.
	base := time.Now()
	held := func() time.Time { return base.Add(time.Duration(clock.offset.Load())) }
	timers := newPassTimers()
	const every = time.Millisecond
	h := r.launchHub(t, heldRule(), all(announced(listedBuild)), replicaConfig{now: held, passEvery: every, hooks: catchup.Hooks{PassTimer: timers.hook}})
	h.requireServes(t, r)
	timers.firstPassMark(t, every)
	wait := timers.take(t, "the wait after the first pass")

	cid := contextIDOf(t, rigSession, 0)
	r.writer.Landed(rigSession, cid, r.writer.WriteHead(rigSession, cid, listenerwire.CatchupContextCreation{Create: true}, 0))
	key, err := native.ContextHeadKey(rigSession, cid)
	if err != nil {
		t.Fatal(err)
	}
	clock.advance(73 * time.Hour)
	creation, _ := collectionKey(t, r, key)
	after := len(h.hubChecks(t))
	seen := h.replacedSeen(t, "storage")
	replaced(h.proxy, announced(unlistedBuild))
	if v := verdict(h.afterEvent(t, r, after, "storage", readOn("storage", unlistedBuild), seen)); v == catchup.HubCheckPasses {
		t.Fatalf("the hub check passed the unlisted build under a hold that names catch-up")
	}
	h.since(t)
	skipped := strings.Count(h.logs.String(), catchup.PassSkippedLine)
	wait.fire <- time.Now()
	var hourMark *passTimer
	testwait.Until(t, "the replica to decide its pass while the hub check refuses, or a write of the creation record's key", func() (string, bool) {
		if strings.Count(h.logs.String(), catchup.PassSkippedLine) > skipped {
			return "skipped", true
		}
		select {
		case timer := <-timers.asked:
			close(timer.resume)
			// The run logs a skipped pass before it asks for the wait after it, so a timer asked
			// with no such line yet is a pass's hour mark.
			if strings.Count(h.logs.String(), catchup.PassSkippedLine) > skipped {
				return "skipped", true
			}
			hourMark = &timer
			return fmt.Sprintf("a timer of %s", timer.d), true
		default:
		}
		msg, held := collectionKey(t, r, key)
		return fmt.Sprintf("%+v", msg), !held || msg.Sequence != creation.Sequence
	})
	if hourMark != nil {
		t.Errorf("while its hub check refuses, the replica started a collection pass, which asked for its hour mark (%s):\n%s", hourMark.d, h.logs.String())
	}
	h.requireRefuses(t, r)
	if msg, held := collectionKey(t, r, key); !held || msg.Sequence != creation.Sequence {
		t.Errorf("a collection pass ran while the hub check refused: the creation record's key is now %+v, want the creation record at %d", msg, creation.Sequence)
	}
}
