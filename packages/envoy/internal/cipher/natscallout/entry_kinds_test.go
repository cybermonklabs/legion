package natscallout

import (
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsgrant"
)

// answeredEntry is one row of the inventory of entry kinds: an entry of one kind and one scope
// config.ParseNATSServices accepts, written as BROKER_NATS_SERVICES writes it with its account
// left off (head), or a session's token, the operator once for each phase of the writer hold, and
// what the auth service answers it with.
type answeredEntry struct {
	head     string
	entry    config.NATSService
	decision Decision
	err      error
}

// The scopes and machine ids an entry is tried with: every kind's parse accepts one machine id
// form and some of the scopes, and the inventory keeps each entry it accepts.
var (
	inventoryMachineIDs = []string{"example-machine", "-"}
	inventoryScopes     = []string{"*", "-", "PRIV"}
)

// answeredEntries is every row of the inventory: each kind config's source declares, as
// declaredValues reads it for TestTheGateCountsEveryCalloutKindWhoseGrantPublishesANotificationSubject,
// with each machine id form and scope config.ParseNATSServices accepts for it, decided by Decide
// under one services list, with an exchange list that gives every account entryPerson and PRIV, and
// a Dispatch that answers entryPerson a full member who sees PRIV, read once as Start's first
// refresh reads it; the operator's entry decided under each phase of the writer hold; and a
// session's token.
func answeredEntries(t *testing.T) []answeredEntry {
	t.Helper()
	now := time.Now()
	var services []config.NATSService
	var heads []string
	for _, kind := range declaredValues[config.NATSServiceKind](t, kindConversion) {
		accepted := 0
		for _, machine := range inventoryMachineIDs {
			for _, scope := range inventoryScopes {
				head := string(kind) + "/" + machine + "/" + scope
				account := "system:serviceaccount:example-kinds:" + strings.ToLower(strings.NewReplacer("/", "-", "*", "all", "-", "x").Replace(head))
				parsed, err := config.ParseNATSServices(head + "=" + account)
				if err != nil {
					continue
				}
				services = append(services, parsed...)
				heads = append(heads, head)
				accepted++
			}
		}
		require.Positive(t, accepted, "config.ParseNATSServices accepts no entry of the kind %s with a machine id of %q and a scope of %q", kind, inventoryMachineIDs, inventoryScopes)
	}
	tokens := map[string]platformToken{}
	exchange := map[string][]string{}
	for _, entry := range services {
		tokens[entry.Account.Address] = platformToken{account: entry.Account.Address, issued: now, expiry: now.Add(time.Hour)}
		exchange[entry.Account.Address] = []string{"PRIV"}
	}
	dispatch := &dispatchAnswers{projects: map[string]bool{"PRIV": true}, private: map[string]bool{"PRIV": true}}
	a := newSession(t, "ses_a", 15*time.Minute)
	deps := heldDeps(t, tokens, exchange, dispatch, services)
	deps.Introspect = introspector(a)
	signer := newHoldSigner(t)
	var rows []answeredEntry
	for i, entry := range services {
		// The CONNECT user that asks for the entry: stepdown for a stepdown entry, service for any
		// other (config.NATSService.User).
		req := serviceRequest(entry.Account.Address)
		req.User = entry.User()
		if entry.Kind != config.NATSOperator {
			decision, err := Decide(t.Context(), deps, services, req)
			rows = append(rows, answeredEntry{head: heads[i], entry: entry, decision: decision, err: err})
			continue
		}
		for gen, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld} {
			stub := &holdStub{}
			stub.set(rowOf(signer.reading(t, uint64(gen+1), phase, "hold-1")))
			held := deps
			held.Hold = NewHoldView(stub.read, signer.HoldKeys, nil, nil)
			decision, err := Decide(t.Context(), held, services, req)
			rows = append(rows, answeredEntry{head: heads[i] + " (" + string(phase) + ")", entry: entry, decision: decision, err: err})
		}
	}
	decision, err := Decide(t.Context(), deps, services, a.request(t, "nonce"))
	return append(rows, answeredEntry{head: "session", decision: decision, err: err})
}

// admittedGrant is row's grant when the service admitted it, and the zero grant, which reaches
// nothing since no connection holds it, when it refused it.
func admittedGrant(row answeredEntry) natsgrant.Permissions {
	if row.err != nil {
		return natsgrant.Permissions{}
	}
	return row.decision.Grant
}

// Every kind of entry config declares, in each scope its parse accepts, and a session's token, is
// answered with its kind's answer: an entry written with * with its kind's natsgrant answer whole,
// held to no project (Dispatch's, a listener's and the webhook listener's with every project's
// private form, a daemon's natsgrant.DaemonAnswer of its account, the measurement job's, the
// JetStream reader's and the operator's with the private projects bucket's stream denied, the
// operator's of each phase of the writer hold, the leader step-down service's natsgrant.StepDown,
// asked for with the CONNECT user stepdown, the private projects bucket's reader's
// natsgrant.PrivateProjects, the probe's natsgrant.HoldProbe); a daemon entry written with - with
// the daemon's grant held to its exchange projects (natsgrant.WithinProjects); an edge listener's
// entry refused edge_listener; and a dispatch, listener or webhook-listener entry written with -
// refused held_to_projects. The kinds are read from config's source (declaredValues), so a kind
// added there with no row here fails this test, and so does a row config no longer accepts.
func TestEveryEntryKindGetsItsAnswer(t *testing.T) {
	session := must(natsgrant.Session("ses_a"))
	admitted := func(grant func(config.NATSService) natsgrant.Permissions) func(config.NATSService) (natsgrant.Permissions, string, string) {
		return func(entry config.NATSService) (natsgrant.Permissions, string, string) { return grant(entry), "", "" }
	}
	heldToProjects := func(entry config.NATSService) (natsgrant.Permissions, string, string) {
		return natsgrant.Permissions{}, labelHeldToProjects, "held to exchange projects, which this broker cannot read: service " + entry.Name()
	}
	operator := func(phase natsgrant.OperatorPhase) func(config.NATSService) (natsgrant.Permissions, string, string) {
		return admitted(func(config.NATSService) natsgrant.Permissions { return natsgrant.OperatorAnswer(phase) })
	}
	want := map[string]func(config.NATSService) (natsgrant.Permissions, string, string){
		"session":                            admitted(func(config.NATSService) natsgrant.Permissions { return session }),
		"dispatch/example-machine/*":         admitted(func(e config.NATSService) natsgrant.Permissions { return natsgrant.DispatchAnswer(e.MachineID) }),
		"dispatch/example-machine/-":         heldToProjects,
		"listener/example-machine/*":         admitted(func(e config.NATSService) natsgrant.Permissions { return natsgrant.ListenerAnswer(e.MachineID) }),
		"listener/example-machine/-":         heldToProjects,
		"webhook-listener/example-machine/*": admitted(func(e config.NATSService) natsgrant.Permissions { return natsgrant.WebhookListenerAnswer(e.MachineID) }),
		"webhook-listener/example-machine/-": heldToProjects,
		"edge-listener/example-machine/PRIV": func(e config.NATSService) (natsgrant.Permissions, string, string) {
			return natsgrant.Permissions{}, labelEdgeListener, "edge listener refused: no grant serves an edge listener: service " + e.Name()
		},
		"daemon/-/*": admitted(func(e config.NATSService) natsgrant.Permissions { return natsgrant.DaemonAnswer(e.Account.Address) }),
		"daemon/-/-": admitted(func(e config.NATSService) natsgrant.Permissions {
			return must(natsgrant.WithinProjects(natsgrant.Daemon(), []string{"PRIV"}, e.Account.Address))
		}),
		"measure/-/*":             admitted(func(config.NATSService) natsgrant.Permissions { return natsgrant.MeasureAnswer() }),
		"jsread/-/*":              admitted(func(config.NATSService) natsgrant.Permissions { return natsgrant.JSReadAnswer() }),
		"stepdown/-/*":            admitted(func(config.NATSService) natsgrant.Permissions { return natsgrant.StepDown() }),
		"private-projects/-/*":    admitted(func(config.NATSService) natsgrant.Permissions { return natsgrant.PrivateProjects() }),
		"operator/-/* (released)": operator(natsgrant.OperatorPhaseReleased),
		"operator/-/* (prepare)":  operator(natsgrant.OperatorPhasePrepare),
		"operator/-/* (held)":     operator(natsgrant.OperatorPhaseHeld),
		"probe/-/*":               admitted(func(config.NATSService) natsgrant.Permissions { return natsgrant.HoldProbe() }),
	}
	rows := answeredEntries(t)
	var answered []string
	for _, row := range rows {
		answered = append(answered, row.head)
		t.Run(row.head, func(t *testing.T) {
			answer, ok := want[row.head]
			require.True(t, ok, "config accepts the entry %s, and no row of this test says what it is answered with", row.head)
			grant, label, reason := answer(row.entry)
			if label != "" {
				require.Error(t, row.err, "%s was admitted: %+v", row.head, row.decision)
				requireRefused(t, row.err, label, reason)
				return
			}
			require.NoError(t, row.err, "%s was refused", row.head)
			require.Equal(t, grant, row.decision.Grant, "%s's answer", row.head)
			if row.head != "session" {
				require.Equal(t, row.entry.Name(), row.decision.Name)
			}
		})
	}
	for head := range want {
		require.Contains(t, answered, head, "this test answers %s, which config no longer accepts", head)
	}
}

// The publish lanes a grant denies to a kind that may not publish them, and the private form of
// each (contracts.PrivateSubject of every project).
var (
	laneDenies        = []string{bus.DispatchTopicPrefix + ">", "notifications.github.>"}
	privateLaneDenies = []string{contracts.PrivateSubject("*", laneDenies[0]), contracts.PrivateSubject("*", laneDenies[1])}
)

// Every answer the auth service gives that denies a publish on Dispatch's lane or GitHub's lane
// denies that lane's private form too, over the inventory of entry kinds
// TestEveryEntryKindGetsItsAnswer reads, so a kind config gains is held to it as it is answered.
// The control drops a private deny from an answer (natsgrant.ListenerAnswer's
// private.*.notifications.dispatch.>): the listener's row fails, naming it.
func TestEveryAnswerThatDeniesALaneDeniesItsPrivateForm(t *testing.T) {
	require.Equal(t, []string{"notifications.dispatch.>", "notifications.github.>"}, laneDenies)
	require.Equal(t, []string{"private.*.notifications.dispatch.>", "private.*.notifications.github.>"}, privateLaneDenies)
	denying := 0
	for _, row := range answeredEntries(t) {
		grant := admittedGrant(row)
		for i, lane := range laneDenies {
			if slices.Contains(grant.PublishDeny, lane) {
				denying++
				require.Contains(t, grant.PublishDeny, privateLaneDenies[i], "%s's answer denies %s and not its private form", row.head, lane)
			}
		}
	}
	require.Positive(t, denying, "no answer denies a lane: the inventory read no answer that this test holds")
}

// The private projects bucket and what reaches it: a key of it, every JetStream API call that names
// its stream or a consumer of it, the acknowledgements and flow control of its consumers, and the
// reply subject of a listener's watch of it, which nats.go's KV delivers to an inbox of the
// listener's own, _INBOX.<nuid>.
var (
	privateProjectsKey    = "$KV." + bus.PrivateProjectsBucket + ".k"
	privateProjectsStream = "KV_" + bus.PrivateProjectsBucket
	privateProjectsCalls  = []string{
		"$JS.API.STREAM.INFO." + privateProjectsStream,
		"$JS.API.STREAM.CREATE." + privateProjectsStream,
		"$JS.API.STREAM.UPDATE." + privateProjectsStream,
		"$JS.API.STREAM.DELETE." + privateProjectsStream,
		"$JS.API.STREAM.PURGE." + privateProjectsStream,
		"$JS.API.STREAM.SNAPSHOT." + privateProjectsStream,
		"$JS.API.STREAM.RESTORE." + privateProjectsStream,
		"$JS.API.STREAM.MSG.GET." + privateProjectsStream,
		"$JS.API.STREAM.MSG.DELETE." + privateProjectsStream,
		"$JS.API.STREAM.LEADER.STEPDOWN." + privateProjectsStream,
		"$JS.API.STREAM.PEER.REMOVE." + privateProjectsStream,
		"$JS.API.DIRECT.GET." + privateProjectsStream,
		"$JS.API.DIRECT.GET." + privateProjectsStream + "." + privateProjectsKey,
		"$JS.API.CONSUMER.CREATE." + privateProjectsStream + ".watch",
		"$JS.API.CONSUMER.CREATE." + privateProjectsStream + ".watch." + privateProjectsKey,
		"$JS.API.CONSUMER.DURABLE.CREATE." + privateProjectsStream + ".watch",
		"$JS.API.CONSUMER.INFO." + privateProjectsStream + ".watch",
		"$JS.API.CONSUMER.NAMES." + privateProjectsStream,
		"$JS.API.CONSUMER.LIST." + privateProjectsStream,
		"$JS.API.CONSUMER.MSG.NEXT." + privateProjectsStream + ".watch",
		"$JS.API.CONSUMER.DELETE." + privateProjectsStream + ".watch",
		"$JS.API.CONSUMER.PAUSE." + privateProjectsStream + ".watch",
		"$JS.API.CONSUMER.LEADER.STEPDOWN." + privateProjectsStream + ".watch",
		"$JS.ACK." + privateProjectsStream + ".watch.1.1.1.1.0",
		"$JS.FC." + privateProjectsStream + ".watch.1",
	}
	privateProjectsRead        = "$JS.API.DIRECT.GET." + privateProjectsStream + "." + privateProjectsKey
	privateProjectsWatchCreate = "$JS.API.CONSUMER.CREATE." + privateProjectsStream + ".watch." + privateProjectsKey
)

// publishes reports whether grant may publish subject: an allow entry matches it and no deny entry
// does.
func publishes(grant natsgrant.Permissions, subject string) bool {
	return matchesAny(grant.Publish, subject) && !matchesAny(grant.PublishDeny, subject)
}

// subscribes reports whether grant may subscribe a subject that subject is delivered on: an allow
// entry, its queue group aside, matches it and no deny entry does.
func subscribes(grant natsgrant.Permissions, subject string) bool {
	return matchesAny(grant.Subscribe, subject) && !matchesAny(grant.SubscribeDeny, subject)
}

// matchesAny reports whether one of entries, each a subject and an optional queue group, matches
// subject.
func matchesAny(entries []string, subject string) bool {
	return slices.ContainsFunc(entries, func(entry string) bool {
		fields := strings.Fields(entry)
		return len(fields) > 0 && natsserver.SubjectMatchesFilter(subject, fields[0])
	})
}

// bucketReach is what of the private projects bucket a grant reaches: a key, by publish or by
// subscribe; a JetStream call on its stream or a consumer of it (privateProjectsCalls); and the
// replies of a listener's watch of it, an inbox of nats.go's own (a two-token nuid inbox), or any
// subscribe entry under _INBOX. whose nuid token is a wildcard, which would take every client's.
type bucketReach struct{ key, call, watch bool }

func reachOf(grant natsgrant.Permissions) bucketReach {
	watch := subscribes(grant, nats.NewInbox()+".x") || slices.ContainsFunc(grant.Subscribe, func(entry string) bool {
		fields := strings.Fields(entry)
		if len(fields) == 0 {
			return false
		}
		tokens := strings.Split(fields[0], ".")
		return len(tokens) >= 2 && (tokens[0] == "_INBOX" || tokens[0] == "*") && (tokens[1] == "*" || tokens[1] == ">")
	})
	return bucketReach{
		key:   publishes(grant, privateProjectsKey) || subscribes(grant, privateProjectsKey),
		call:  slices.ContainsFunc(privateProjectsCalls, func(call string) bool { return publishes(grant, call) }),
		watch: watch,
	}
}

// Only Dispatch, the listeners and the private projects bucket's reader reach the private projects
// bucket (c-private-projects-bucket), over the inventory of entry kinds
// TestEveryEntryKindGetsItsAnswer reads (the session, the held daemon, the * daemon, Dispatch, the
// listener, the webhook listener, the measurement job, the JetStream reader, the leader step-down
// service, the private projects bucket's reader, the operator in each of the three phases, the
// probe, and the refused entries): each entry of each answer is asked whether it reaches a key of
// the bucket, a JetStream call on its stream, or the replies of a listener's watch of it, with each
// deny counted (bucketReach). Dispatch writes and deletes keys and watches them; the listener and
// the webhook listener read and watch them and write none; the private projects bucket's reader
// reads and watches them through its own inbox (natsgrant.PrivateProjectsInbox), writes none and
// takes no reply of another client's watch; every other answer reaches none of the three, the
// measurement job's, the JetStream reader's and the operator's by their deny of the bucket's
// stream. A control subtest holds the check to the faults it must find. The negative controls,
// each run by hand: give the session's or a daemon's answer $KV.envoy_private_projects.>, a call
// on KV_envoy_private_projects, or _INBOX.>, and its row fails.
func TestOnlyDispatchAndTheListenersReachThePrivateProjectsBucket(t *testing.T) {
	writers := []string{"dispatch/example-machine/*"}
	readers := []string{"listener/example-machine/*", "webhook-listener/example-machine/*"}
	bucketReaders := []string{"private-projects/-/*"}
	rows := answeredEntries(t)
	for _, row := range rows {
		t.Run(row.head, func(t *testing.T) {
			grant := admittedGrant(row)
			reach := reachOf(grant)
			switch {
			case slices.Contains(writers, row.head):
				require.True(t, publishes(grant, privateProjectsKey), "Dispatch's answer cannot write a key of %s", bus.PrivateProjectsBucket)
				require.True(t, publishes(grant, privateProjectsWatchCreate), "Dispatch's answer cannot list the keys of %s", bus.PrivateProjectsBucket)
				require.True(t, reach.watch, "Dispatch's answer takes no reply of its watch of %s", bus.PrivateProjectsBucket)
			case slices.Contains(readers, row.head):
				require.False(t, reach.key, "%s's answer writes or reads a key of %s outside the KV calls", row.head, bus.PrivateProjectsBucket)
				require.True(t, publishes(grant, privateProjectsRead), "%s's answer cannot read a key of %s", row.head, bus.PrivateProjectsBucket)
				require.True(t, publishes(grant, privateProjectsWatchCreate), "%s's answer cannot watch %s", row.head, bus.PrivateProjectsBucket)
				require.True(t, reach.watch, "%s's answer takes no reply of its watch of %s", row.head, bus.PrivateProjectsBucket)
			case slices.Contains(bucketReaders, row.head):
				require.False(t, reach.key, "%s's answer writes or reads a key of %s outside the KV calls", row.head, bus.PrivateProjectsBucket)
				require.True(t, publishes(grant, privateProjectsRead), "%s's answer cannot read a key of %s", row.head, bus.PrivateProjectsBucket)
				require.True(t, publishes(grant, privateProjectsWatchCreate), "%s's answer cannot watch %s", row.head, bus.PrivateProjectsBucket)
				require.False(t, reach.watch, "%s's answer takes the replies of another client's watch of %s", row.head, bus.PrivateProjectsBucket)
			default:
				require.Equal(t, bucketReach{}, reach, "%s's answer reaches %s (key, call, watch)", row.head, bus.PrivateProjectsBucket)
			}
		})
	}
	t.Run("control: the check finds each fault it is for", func(t *testing.T) {
		session := must(natsgrant.Session("ses_a"))
		daemon := natsgrant.DaemonAnswer(daemonAccount)
		held := must(natsgrant.WithinProjects(natsgrant.Daemon(), []string{"PRIV"}, daemonAccount))
		with := func(grant natsgrant.Permissions, publish, subscribe string) natsgrant.Permissions {
			grant.Publish, grant.Subscribe = slices.Clone(grant.Publish), slices.Clone(grant.Subscribe)
			if publish != "" {
				grant.Publish = append(grant.Publish, publish)
			}
			if subscribe != "" {
				grant.Subscribe = append(grant.Subscribe, subscribe)
			}
			return grant
		}
		for name, faulty := range map[string]natsgrant.Permissions{
			"a session that writes a key":          with(session, "$KV."+bus.PrivateProjectsBucket+".>", ""),
			"a * daemon that reads the stream":     with(daemon, "$JS.API.STREAM.INFO."+privateProjectsStream, ""),
			"a * daemon that takes every inbox":    with(daemon, "", nats.InboxPrefix+">"),
			"a held daemon that takes every inbox": with(held, "", nats.InboxPrefix+">"),
			"a session that subscribes a key":      with(session, "", "$KV."+bus.PrivateProjectsBucket+".>"),
			"a held daemon that reads the stream":  with(held, "$JS.API.DIRECT.GET."+privateProjectsStream+".>", ""),
			"a session that takes another's inbox": with(session, "", "_INBOX.*.x"),
		} {
			require.NotEqual(t, bucketReach{}, reachOf(faulty), "the check misses %s", name)
		}
		require.Equal(t, bucketReach{}, reachOf(session), "the check finds a fault in the session's own answer")
		require.Equal(t, bucketReach{}, reachOf(daemon), "the check finds a fault in the * daemon's own answer")
		require.Equal(t, bucketReach{}, reachOf(held), "the check finds a fault in the held daemon's own answer")
	})

	t.Run("blank subscription entries do not reach the bucket", func(t *testing.T) {
		require.Equal(t, bucketReach{}, reachOf(natsgrant.Permissions{Subscribe: []string{"", " \t "}}))
	})
}
