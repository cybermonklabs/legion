//go:build linux

package holddriver

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Each runtime case passes only on its own observation, and any other outcome but a failure it
// observed is UNKNOWN. The refusals are the stderr the runtime cases' buckets restore printed.

const refusalPrefix = "envoy-infra buckets restore: "

const (
	unchangedDigest = "sha256:71cc3c6094f3d6cdb19e111bcaeb01dc0fe02f525d2101a08cac3a1ad713a29d"
	changedDigest   = "sha256:c80182c1ca1255b98f2f04a7f2c6b5d294503392884fa38d84bcfee7cc4fecfd"
)

var (
	verdictServers  = []string{"envoy-nats-0", "envoy-nats-1", "envoy-nats-2"}
	verdictReplicas = []string{"broker-0", "broker-1"}
)

// verdictRow changes a fresh observation and names the outcome its verdict must have.
type verdictRow[O any] struct {
	name   string
	change func(*O)
	want   string
}

func checkVerdicts[O any](t *testing.T, base func() O, decide func(O) verdict, rows []verdictRow[O]) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			o := base()
			if row.change != nil {
				row.change(&o)
			}
			if got := decide(o); got.status != row.want {
				t.Fatalf("verdict = %s %s: %s; want %s", got.status, got.label, got.detail, row.want)
			}
		})
	}
}

// refusedEvery is a server's observation when each of its dials was refused authorization.
func refusedEvery(server string, dials int) serverProbeObservation {
	return serverProbeObservation{Server: server, Dials: dials, Refused: dials, LastError: "nats: Authorization Violation"}
}

// unreachable is a server's observation when its one dial failed without an authorization
// refusal, as a server that is down answers.
func unreachable(server string) serverProbeObservation {
	return serverProbeObservation{Server: server, Dials: 1, LastError: "nats: no servers available for connection"}
}

// admittedOnce is a server's observation when its one dial was admitted.
func admittedOnce(server string) serverProbeObservation {
	return serverProbeObservation{Server: server, Dials: 1, Admitted: 1}
}

// refusals is each auth replica's count of service refusals for reason; a zero count is no decision.
func refusals(reason string, broker0, broker1 uint64) map[string]map[string]uint64 {
	deltas := map[string]map[string]uint64{"broker-0": {}, "broker-1": {}}
	for replica, count := range map[string]uint64{"broker-0": broker0, "broker-1": broker1} {
		if count > 0 {
			deltas[replica]["kind=service,outcome=refused,reason="+reason] = count
		}
	}
	return deltas
}

// probeOf is the aggregate probeAllServersAndReplicas returns for these observations of the
// declared servers and these auth-replica decision deltas.
func probeOf(deltas map[string]map[string]uint64, observations ...serverProbeObservation) clusterProbeResult {
	res := clusterProbeResult{Servers: map[string]*serverProbeObservation{}, ReplicaDeltas: deltas}
	for _, obs := range observations {
		res.Servers[obs.Server] = &obs
		res.TotalDials += obs.Dials
		res.AnyAdmitted = res.AnyAdmitted || obs.Admitted > 0
		res.AnyRefused = res.AnyRefused || obs.Refused > 0
		res.AnyWriteSucceeded = res.AnyWriteSucceeded || obs.WriteSucceeded
	}
	res.summarize(verdictServers, verdictReplicas)
	return res
}

// heldRefusedEverywhere is a probe whose one dial of each server the auth replicas refused as held.
func heldRefusedEverywhere() clusterProbeResult {
	return probeOf(refusals("held", 2, 1),
		refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), refusedEvery("envoy-nats-2", 1))
}

func TestProbeAggregateCountsARefusalNotADial(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                                  string
		observations                          []serverProbeObservation
		deltas                                map[string]map[string]uint64
		wantProbed, wantRefused, wantObserved bool
	}{
		{
			name: "every dial of every server was refused",
			observations: []serverProbeObservation{
				refusedEvery("envoy-nats-0", 2), refusedEvery("envoy-nats-1", 2), refusedEvery("envoy-nats-2", 1),
			},
			deltas:     refusals("held", 4, 1),
			wantProbed: true, wantRefused: true, wantObserved: true,
		},
		{
			name: "a server's dial failed without a refusal",
			observations: []serverProbeObservation{
				refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), unreachable("envoy-nats-2"),
			},
			deltas:     refusals("held", 1, 1),
			wantProbed: true, wantObserved: true,
		},
		{
			name: "a server refused one of its two dials",
			observations: []serverProbeObservation{
				{Server: "envoy-nats-0", Dials: 2, Refused: 1}, refusedEvery("envoy-nats-1", 2), refusedEvery("envoy-nats-2", 1),
			},
			deltas:     refusals("held", 3, 1),
			wantProbed: true, wantObserved: true,
		},
		{
			name: "a server admitted its dial",
			observations: []serverProbeObservation{
				refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), admittedOnce("envoy-nats-2"),
			},
			deltas:     refusals("held", 1, 1),
			wantProbed: true, wantObserved: true,
		},
		{
			name: "a server was never dialled",
			observations: []serverProbeObservation{
				refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), {Server: "envoy-nats-2"},
			},
			deltas:       refusals("held", 1, 1),
			wantObserved: true,
		},
		{
			name:         "a server has no observation",
			observations: []serverProbeObservation{refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1)},
			deltas:       refusals("held", 1, 1),
			wantObserved: true,
		},
		{
			name: "a replica made no decision",
			observations: []serverProbeObservation{
				refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), refusedEvery("envoy-nats-2", 1),
			},
			deltas:     refusals("held", 3, 0),
			wantProbed: true, wantRefused: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			res := clusterProbeResult{Servers: map[string]*serverProbeObservation{}, ReplicaDeltas: row.deltas}
			for _, obs := range row.observations {
				res.Servers[obs.Server] = &obs
			}
			res.summarize(verdictServers, verdictReplicas)
			if res.AllServersProbed != row.wantProbed || res.AllServersRefused != row.wantRefused || res.AllReplicasObserved != row.wantObserved {
				t.Fatalf("probed=%t refused=%t observed=%t; want probed=%t refused=%t observed=%t",
					res.AllServersProbed, res.AllServersRefused, res.AllReplicasObserved, row.wantProbed, row.wantRefused, row.wantObserved)
			}
		})
	}
}

func TestIncompleteRestartPassesOnlyOnTheHoldsOwnProofRefusal(t *testing.T) {
	t.Parallel()
	const (
		id      = "NAWBJXMM5D2X54OU2Q2UCMEDS5YJOU7VOZMRQKWCVC4YAKJTVRQJR36O"
		otherID = "NBZEZTEGMSMZYJZSLZSBT6HZPPRTQ3T2OUGC4Y3EAPCUDDZLQ75DKOOR"
		proof   = "proof: server envoy-nats-2 (pod envoy-nats-2, id " + id + ") kept its step-1 id across its pod's restart: its nats-server did not restart"
	)
	base := func() incompleteRestartObservation {
		return incompleteRestartObservation{
			Server: "envoy-nats-2", BeforeServerID: id, AfterServerID: id, Generations: 1,
			Exit: 1, Stderr: refusalPrefix + proof + "\n", D0: unchangedDigest, D1: unchangedDigest,
		}
	}
	refusal := func(exit int, stderr string) func(*incompleteRestartObservation) {
		return func(o *incompleteRestartObservation) { o.Exit, o.Stderr = exit, stderr }
	}
	checkVerdicts(t, base, incompleteRestartOutcome, []verdictRow[incompleteRestartObservation]{
		{"the hold's proof refusal names the omitted server and its step-1 id", nil, statusPass},
		{"2.15.1's proof refusal names the omitted server and its step-1 id", func(o *incompleteRestartObservation) {
			o.BeforeServerID, o.AfterServerID = otherID, otherID
			o.Stderr = refusalPrefix + strings.Replace(proof, id, otherID, 1)
		}, statusPass},
		{"UNKNOWN before the proof", refusal(2, refusalPrefix+"UNKNOWN probe: the probe's connect to the hub: context deadline exceeded"), statusUnknown},
		{"UNKNOWN quoting the proof finding", refusal(2, refusalPrefix+"UNKNOWN "+proof), statusUnknown},
		{"a census refusal before the proof", refusal(1, refusalPrefix+`writer census: push consumer relay of stream ENVOY_NOTIFICATIONS delivers to "$KV.envoy_sessions.pushed", which overlaps the protected subject "$KV.>"`), statusUnknown},
		{"the broker's refusal of a missing row", refusal(1, refusalPrefix+"holdrecord: GET /v1/nats-hold answered 404 no_row"), statusUnknown},
		{"a proof refusal of another server", refusal(1, refusalPrefix+strings.ReplaceAll(proof, "envoy-nats-2", "envoy-nats-1")), statusUnknown},
		{"a proof refusal of another id", refusal(1, refusalPrefix+strings.Replace(proof, id, otherID, 1)), statusUnknown},
		{"another proof refusal of the omitted server", refusal(1, refusalPrefix+"proof: server envoy-nats-2 (pod envoy-nats-2, id "+id+") admitted the probe on its own client address"), statusUnknown},
		{"the proof finding inside another step's finding", refusal(1, refusalPrefix+"report: "+proof), statusUnknown},
		{"the proof finding beside another finding", refusal(1, refusalPrefix+proof+"\n"+refusalPrefix+"UNKNOWN report: unread"), statusUnknown},
		{"the proof finding with another failure appended", refusal(1, refusalPrefix+proof+": another failure"), statusUnknown},
		{"the proof finding without the command's prefix", refusal(1, proof), statusUnknown},
		{"the proof finding with an unexpected exit", refusal(3, refusalPrefix+proof), statusUnknown},
		{"no refusal", refusal(1, ""), statusUnknown},
		{"the omitted server restarted", func(o *incompleteRestartObservation) { o.AfterServerID, o.Generations = otherID, 2 }, statusUnknown},
		{"the omitted server has a second generation", func(o *incompleteRestartObservation) { o.Generations = 2 }, statusUnknown},
		{"the callback ran", refusal(0, ""), statusFail},
		{"protected data changed", func(o *incompleteRestartObservation) { o.D1 = changedDigest }, statusFail},
		{"the ci state bucket was created", func(o *incompleteRestartObservation) { o.CIStateCreated = true }, statusFail},
	})
}

// serverOriginatedForms are the server-originated-write forms, each with the finding its buckets
// create refuses on: the stream and setting for a preflight form, the overlapping writer for a
// census form. 2.15.1 and 2.15.3 print the same findings.
var serverOriginatedForms = []struct{ form, finding string }{
	{"sources", `preflight: the protected stream KV_envoy_sessions has sources from "ENVOY_NOTIFICATIONS": the server writes it with no client, which the hold cannot fence; no command removes sources: only a person can remove it`},
	{"mirror", `preflight: the protected stream KV_envoy_sessions has mirror of "ENVOY_NOTIFICATIONS": the server writes it with no client, which the hold cannot fence; remove mirror before the hold with the credential of a client whose grant holds STREAM.UPDATE of KV_envoy_sessions (that listener's or Dispatch's token through the auth service, while the broker's BROKER_NATS_STREAMS_OPERATOR_MADE is false), with natscli 0.5.0 or later, answering yes to its question for a KV stream: nats stream edit KV_envoy_sessions --no-mirror --force; once BROKER_NATS_STREAMS_OPERATOR_MADE is true, or the hub's streamsOperatorMade input is, no client outside a hold can remove it, and a person decides`},
	{"republish", `writer census: stream ENVOY_MEASURE's republish of "envoy-measure.k" writes to "$KV.envoy_sessions.repub", which overlaps the protected subject "$KV.>"`},
	{"subject-transform", `writer census: stream ENVOY_MEASURE's subject transform of "envoy-measure.k" writes to "$KV.envoy_sessions.xform", which overlaps the protected subject "$KV.>"`},
	{"schedules", `preflight: the protected stream KV_envoy_sessions has allow_msg_schedules: the server writes it with no client, which the hold cannot fence; no command removes allow_msg_schedules: only a person can remove it`},
	{"push-consumer", `writer census: push consumer relay of stream ENVOY_NOTIFICATIONS delivers to "$KV.envoy_sessions.pushed", which overlaps the protected subject "$KV.>"`},
}

type formRow struct {
	name string
	formObservation
	want string
}

func checkForms(t *testing.T, decide func(formObservation) verdict, rows []formRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			o := row.formObservation
			if got := decide(o); got.status != row.want {
				t.Fatalf("form %s = %s: %s; want %s", o.form, got.status, got.detail, row.want)
			}
		})
	}
}

func TestServerOriginatedFormPassesOnlyOnItsOwnFinding(t *testing.T) {
	t.Parallel()
	finding := map[string]string{}
	for _, f := range serverOriginatedForms {
		finding[f.form] = f.finding
	}
	refused := func(form, stderr string) formObservation {
		return formObservation{form: form, stderr: stderr, exit: 1}
	}
	var rows []formRow
	for _, f := range serverOriginatedForms {
		rows = append(rows, formRow{f.form + ": its own finding", refused(f.form, refusalPrefix+f.finding+"\n"), statusPass})
	}
	for _, pair := range [][2]string{
		{"sources", "mirror"}, {"mirror", "sources"}, {"schedules", "sources"},
		{"republish", "subject-transform"}, {"subject-transform", "republish"}, {"push-consumer", "republish"},
	} {
		rows = append(rows, formRow{pair[0] + ": " + pair[1] + "'s finding", refused(pair[0], refusalPrefix+finding[pair[1]]), statusUnknown})
	}
	rows = append(rows,
		formRow{"sources: its setting on another stream",
			refused("sources", refusalPrefix+strings.Replace(finding["sources"], "KV_envoy_sessions", "KV_envoy_roles", 1)), statusUnknown},
		formRow{"push-consumer: another consumer",
			refused("push-consumer", refusalPrefix+strings.Replace(finding["push-consumer"], "relay", "other", 1)), statusUnknown},
		formRow{"republish: another destination",
			refused("republish", refusalPrefix+strings.Replace(finding["republish"], "$KV.envoy_sessions.repub", "$KV.envoy_roles.repub", 1)), statusUnknown},
		formRow{"sources: an unrelated preflight finding",
			refused("sources", refusalPrefix+"preflight: the render /tmp/run/nats-config: a gateway block (gateway)"), statusUnknown},
		formRow{"mirror: the broker's refusal of a missing row",
			refused("mirror", refusalPrefix+"holdrecord: GET /v1/nats-hold answered 404 no_row"), statusUnknown},
		formRow{"schedules: no refusal", refused("schedules", ""), statusUnknown},
		formRow{"republish: its own finding beside another",
			refused("republish", refusalPrefix+finding["republish"]+"\n"+refusalPrefix+"UNKNOWN report: unread"), statusUnknown},
		formRow{"subject-transform: its own finding without the command's prefix",
			refused("subject-transform", finding["subject-transform"]), statusUnknown},
		formRow{"push-consumer: its own finding with an unexpected exit",
			formObservation{form: "push-consumer", stderr: refusalPrefix + finding["push-consumer"], exit: 3}, statusUnknown},
		formRow{"sources: UNKNOWN",
			formObservation{form: "sources", stderr: refusalPrefix + "UNKNOWN preflight: read stream KV_envoy_sessions: context deadline exceeded", exit: 2}, statusUnknown},
		formRow{"mirror: the callback ran", formObservation{form: "mirror", exit: 0}, statusFail},
		formRow{"republish: protected data changed",
			formObservation{form: "republish", stderr: refusalPrefix + finding["republish"], exit: 1, digestChanged: true}, statusFail},
		formRow{"schedules: its scheduled message changed the digest",
			formObservation{form: "schedules", stderr: refusalPrefix + finding["schedules"], exit: 1, digestChanged: true}, statusPass},
		formRow{"schedules: the ci state bucket was created",
			formObservation{form: "schedules", stderr: refusalPrefix + finding["schedules"], exit: 1, ciCreated: true}, statusFail},
	)
	checkForms(t, serverOriginatedFormOutcome, rows)
}

// unsupportedTopologyForms are the unsupported-topology forms, each with the render or route
// finding its buckets restore refused on, on 2.15.3 and on 2.15.1.
var unsupportedTopologyForms = []struct{ form, v2153, v2151 string }{
	{"static-user",
		`preflight: the render /tmp/TestRuntimeExclusion2.15.3unsupported-topology98164070/001/holdnative-1328580918/nats-config: auth_callout's auth_users lists 2 users (envoy-auth (UC6ZWRNLDSFW5GYEV5Q55VB3GTKE2GEHWYAPXMRLWKTPKODSWTW3CPYV), envoy-move (UDAEFIJD7R6PXQ7VDTI3QRFPKUYHVXCYXPYPJQ6T23WV6BEHKBWFZBDD)), where the auth service's own is the one static user; static user envoy-auth (UC6ZWRNLDSFW5GYEV5Q55VB3GTKE2GEHWYAPXMRLWKTPKODSWTW3CPYV) beside the auth service's own; the static envoy-move (UDAEFIJD7R6PXQ7VDTI3QRFPKUYHVXCYXPYPJQ6T23WV6BEHKBWFZBDD) user, which connects past the callout`,
		`preflight: the render /tmp/TestRuntimeExclusion2.15.1unsupported-topology2099381769/001/holdnative-956314162/nats-config: auth_callout's auth_users lists 2 users (envoy-auth (UA6SYIA2XYDIG2RUQ4HZ5B2MXW53FXIUZLCBTBLPOJPPMKGLUITQGBYE), envoy-move (UBY4VTEVMJWHA5VJIKYSIWXP3GCIRTNJMDCPHOVDRNNYGFX7VD7QCAWR)), where the auth service's own is the one static user; static user envoy-auth (UA6SYIA2XYDIG2RUQ4HZ5B2MXW53FXIUZLCBTBLPOJPPMKGLUITQGBYE) beside the auth service's own; the static envoy-move (UBY4VTEVMJWHA5VJIKYSIWXP3GCIRTNJMDCPHOVDRNNYGFX7VD7QCAWR) user, which connects past the callout`},
	{"websocket",
		`preflight: the render /tmp/TestRuntimeExclusion2.15.3unsupported-topology98164070/001/holdnative-1855199912/nats-config: websocket.no_auth_user wsanon: a client presenting no credential becomes a static user; static user wsanon beside the auth service's own`,
		`preflight: the render /tmp/TestRuntimeExclusion2.15.1unsupported-topology2099381769/001/holdnative-3643953804/nats-config: websocket.no_auth_user wsanon: a client presenting no credential becomes a static user; static user wsanon beside the auth service's own`},
	{"mqtt",
		`preflight: the render /tmp/TestRuntimeExclusion2.15.3unsupported-topology98164070/001/holdnative-1717169302/nats-config: mqtt.no_auth_user mqttanon: a client presenting no credential becomes a static user; static user mqttanon beside the auth service's own`,
		`preflight: the render /tmp/TestRuntimeExclusion2.15.1unsupported-topology2099381769/001/holdnative-948020455/nats-config: mqtt.no_auth_user mqttanon: a client presenting no credential becomes a static user; static user mqttanon beside the auth service's own`},
	{"no-auth-user",
		`preflight: the render /tmp/TestRuntimeExclusion2.15.3unsupported-topology98164070/001/holdnative-1031625939/nats-config: no_auth_user anon: a client presenting no credential becomes a static user; static user anon beside the auth service's own`,
		`preflight: the render /tmp/TestRuntimeExclusion2.15.1unsupported-topology2099381769/001/holdnative-427103033/nats-config: no_auth_user anon: a client presenting no credential becomes a static user; static user anon beside the auth service's own`},
	{"accounts",
		`preflight: the render /tmp/TestRuntimeExclusion2.15.3unsupported-topology98164070/001/holdnative-1132437960/nats-config: an accounts block (accounts: APP, EXTRA); static user UA662TGCG6YGJNBRQGLTL6XHXPXADUDGJOPCPRDTGEOUZT4CVM2AF7EQ in account APP; auth_callout places its clients in account APP, not $G; auth_callout's auth_users names UA662TGCG6YGJNBRQGLTL6XHXPXADUDGJOPCPRDTGEOUZT4CVM2AF7EQ, which is no user of authorization`,
		`preflight: the render /tmp/TestRuntimeExclusion2.15.1unsupported-topology2099381769/001/holdnative-3088762893/nats-config: an accounts block (accounts: APP, EXTRA); static user UCSBQWVNHOBLFXGECXMLCHFBNVF3S4Q5ABLQORIHXSOW2BM6NDR4TVSX in account APP; auth_callout places its clients in account APP, not $G; auth_callout's auth_users names UCSBQWVNHOBLFXGECXMLCHFBNVF3S4Q5ABLQORIHXSOW2BM6NDR4TVSX, which is no user of authorization`},
	{"imports",
		`preflight: the render /tmp/TestRuntimeExclusion2.15.3unsupported-topology98164070/001/holdnative-2610185707/nats-config: an accounts block (accounts: APP, EXTRA); account APP's imports (imports); static user UDCHC3OP2AHRYQ2CKP27XQQIWPHQLKUQT3VG7O3T2DTPGWNBMT2BQEGS in account APP; account EXTRA's exports (exports); auth_callout places its clients in account APP, not $G; auth_callout's auth_users names UDCHC3OP2AHRYQ2CKP27XQQIWPHQLKUQT3VG7O3T2DTPGWNBMT2BQEGS, which is no user of authorization`,
		`preflight: the render /tmp/TestRuntimeExclusion2.15.1unsupported-topology2099381769/001/holdnative-1699461085/nats-config: an accounts block (accounts: APP, EXTRA); account APP's imports (imports); static user UD2CWSS6MROESE7QNXLAY5HGZYCUPLALZZABDSJBCIGFMLSSHZKC2GFX in account APP; account EXTRA's exports (exports); auth_callout places its clients in account APP, not $G; auth_callout's auth_users names UD2CWSS6MROESE7QNXLAY5HGZYCUPLALZZABDSJBCIGFMLSSHZKC2GFX, which is no user of authorization`},
	{"leafnodes",
		`preflight: the render /tmp/TestRuntimeExclusion2.15.3unsupported-topology98164070/001/holdnative-4139853882/nats-config: a leafnodes block (leafnodes)`,
		`preflight: the render /tmp/TestRuntimeExclusion2.15.1unsupported-topology2099381769/001/holdnative-3248363056/nats-config: a leafnodes block (leafnodes)`},
	{"gateways",
		`preflight: the render /tmp/TestRuntimeExclusion2.15.3unsupported-topology98164070/001/holdnative-1596370203/nats-config: a gateway block (gateway)`,
		`preflight: the render /tmp/TestRuntimeExclusion2.15.1unsupported-topology2099381769/001/holdnative-236398512/nats-config: a gateway block (gateway)`},
	{"cluster-no-route-auth",
		`preflight: the render /tmp/TestRuntimeExclusion2.15.3unsupported-topology98164070/001/holdnative-3874753133/nats-config: a cluster block without route authorization (cluster.authorization with a user and a password)`,
		`preflight: the render /tmp/TestRuntimeExclusion2.15.1unsupported-topology2099381769/001/holdnative-1055633653/nats-config: a cluster block without route authorization (cluster.authorization with a user and a password)`},
	{"undeclared-route",
		`preflight: server envoy-nats-0 (pod envoy-nats-0, id ND4XVWL46Q2RHL2RM7TUIYJKXRKIA53AMLMC6KH6YCTK33BZLG6XOGX5) has a route to server envoy-nats-extra (NDZJ3BSHU4IJWMYDFVSOC5AB5BF4FFOQF7QIRTNTIE7FMTF5TFGR7QAX), which is no other declared server`,
		`preflight: server envoy-nats-0 (pod envoy-nats-0, id NDRWP2LWKFPQHSFI6LJ3ZXCWYPN5ZMEBWCWPHS36B6HQ6FRIDKKQNXJX) has a route to server envoy-nats-extra (NBZQ5I7YJGWBCNII7N5DCUEWWSWU4TMVCDNVUDQHMPQZT5HWZ7XMHRRO), which is no other declared server`},
}

func TestUnsupportedTopologyFormPassesOnlyOnItsOwnFinding(t *testing.T) {
	t.Parallel()
	finding := map[string]string{}
	for _, f := range unsupportedTopologyForms {
		finding[f.form] = f.v2153
	}
	refused := func(form, stderr string) formObservation {
		return formObservation{form: form, stderr: stderr, exit: 1}
	}
	var rows []formRow
	for _, f := range unsupportedTopologyForms {
		rows = append(rows,
			formRow{f.form + ": its own finding on 2.15.3", refused(f.form, refusalPrefix+f.v2153+"\n"), statusPass},
			formRow{f.form + ": its own finding on 2.15.1", refused(f.form, refusalPrefix+f.v2151+"\n"), statusPass})
	}
	for _, pair := range [][2]string{
		{"gateways", "leafnodes"}, {"leafnodes", "gateways"},
		{"websocket", "mqtt"}, {"mqtt", "websocket"},
		{"no-auth-user", "websocket"}, {"websocket", "no-auth-user"},
		{"imports", "accounts"}, {"accounts", "no-auth-user"},
		{"static-user", "no-auth-user"},
		{"cluster-no-route-auth", "undeclared-route"}, {"undeclared-route", "cluster-no-route-auth"},
	} {
		rows = append(rows, formRow{pair[0] + ": " + pair[1] + "'s finding", refused(pair[0], refusalPrefix+finding[pair[1]]), statusUnknown})
	}
	rows = append(rows,
		formRow{"leafnodes: a census refusal",
			refused("leafnodes", refusalPrefix+`writer census: push consumer relay of stream ENVOY_NOTIFICATIONS delivers to "$KV.envoy_sessions.pushed", which overlaps the protected subject "$KV.>"`), statusUnknown},
		formRow{"gateways: no refusal", refused("gateways", ""), statusUnknown},
		formRow{"accounts: its own finding beside another",
			refused("accounts", refusalPrefix+finding["accounts"]+"\n"+refusalPrefix+"UNKNOWN report: unread"), statusUnknown},
		formRow{"mqtt: its own finding without the command's prefix", refused("mqtt", finding["mqtt"]), statusUnknown},
		formRow{"static-user: its own finding with an unexpected exit",
			formObservation{form: "static-user", stderr: refusalPrefix + finding["static-user"], exit: 3}, statusUnknown},
		formRow{"undeclared-route: UNKNOWN",
			formObservation{form: "undeclared-route", stderr: refusalPrefix + "UNKNOWN preflight: read /varz of envoy-nats-0: context deadline exceeded", exit: 2}, statusUnknown},
		formRow{"websocket: the callback ran", formObservation{form: "websocket", exit: 0}, statusFail},
		formRow{"leafnodes: protected data changed",
			formObservation{form: "leafnodes", stderr: refusalPrefix + finding["leafnodes"], exit: 1, digestChanged: true}, statusFail},
		formRow{"gateways: the ci state bucket was created",
			formObservation{form: "gateways", stderr: refusalPrefix + finding["gateways"], exit: 1, ciCreated: true}, statusFail},
	)
	checkForms(t, unsupportedTopologyFormOutcome, rows)
}

func TestReconnectPassesOnlyAfterACleanSetAndARefusalOnEveryServer(t *testing.T) {
	t.Parallel()
	base := func() reconnectObservation {
		return reconnectObservation{
			SetExit: 0, AuthErrors: 4, Probe: heldRefusedEverywhere(),
			D0: unchangedDigest, D1: unchangedDigest, Replicas: verdictReplicas,
		}
	}
	checkVerdicts(t, base, reconnectOutcome, []verdictRow[reconnectObservation]{
		{"hold set exited 0 and the pre-hold client met authorization errors", nil, statusPass},
		{"hold set refused after it held the row", func(o *reconnectObservation) { o.SetExit = 1 }, statusUnknown},
		{"hold set was UNKNOWN after it held the row", func(o *reconnectObservation) { o.SetExit, o.AuthErrors = 2, 0 }, statusUnknown},
		{"hold set refused and the pre-hold client met no authorization error", func(o *reconnectObservation) { o.SetExit, o.AuthErrors = 1, 0 }, statusUnknown},
		{"the pre-hold client met no authorization error", func(o *reconnectObservation) { o.AuthErrors = 0 }, statusUnknown},
		{"a server's dial failed without a refusal", func(o *reconnectObservation) {
			o.Probe = probeOf(refusals("held", 1, 1), refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), unreachable("envoy-nats-2"))
		}, statusUnknown},
		{"a server refused one of its two dials", func(o *reconnectObservation) {
			o.Probe = probeOf(refusals("held", 2, 1),
				serverProbeObservation{Server: "envoy-nats-0", Dials: 2, Refused: 1}, refusedEvery("envoy-nats-1", 1), refusedEvery("envoy-nats-2", 1))
		}, statusUnknown},
		{"a replica made no decision", func(o *reconnectObservation) {
			o.Probe = probeOf(refusals("held", 3, 0), refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), refusedEvery("envoy-nats-2", 1))
		}, statusUnknown},
		{"a server admitted the reconnect", func(o *reconnectObservation) {
			deltas := refusals("held", 2, 0)
			deltas["broker-1"]["kind=service,outcome=admitted,reason="] = 1
			o.Probe = probeOf(deltas, refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), admittedOnce("envoy-nats-2"))
		}, statusFail},
		{"a replica refused for another reason", func(o *reconnectObservation) {
			deltas := refusals("held", 2, 0)
			deltas["broker-1"]["kind=service,outcome=refused,reason=hold_unknown"] = 1
			o.Probe = probeOf(deltas, refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), refusedEvery("envoy-nats-2", 1))
		}, statusFail},
		{"protected data changed", func(o *reconnectObservation) { o.D1 = changedDigest }, statusFail},
	})
}

func TestNewClientPassesOnlyOnARefusalOnEveryServer(t *testing.T) {
	t.Parallel()
	base := func() newClientObservation {
		return newClientObservation{
			Ordinary: probeOf(refusals("held", 4, 1),
				refusedEvery("envoy-nats-0", 2), refusedEvery("envoy-nats-1", 2), refusedEvery("envoy-nats-2", 1)),
			HoldProbe: probeOf(refusals("held", 3, 1),
				refusedEvery("envoy-nats-0", 2), refusedEvery("envoy-nats-1", 1), refusedEvery("envoy-nats-2", 1)),
			D0: unchangedDigest, D1: unchangedDigest, Replicas: verdictReplicas,
		}
	}
	checkVerdicts(t, base, newClientOutcome, []verdictRow[newClientObservation]{
		{"every server and replica refused the new client as held", nil, statusPass},
		{"a server's dial failed without a refusal", func(o *newClientObservation) {
			o.Ordinary = probeOf(refusals("held", 3, 1), refusedEvery("envoy-nats-0", 2), refusedEvery("envoy-nats-1", 2), unreachable("envoy-nats-2"))
		}, statusUnknown},
		{"a server refused one of its two dials", func(o *newClientObservation) {
			o.Ordinary = probeOf(refusals("held", 3, 1),
				serverProbeObservation{Server: "envoy-nats-0", Dials: 2, Refused: 1}, refusedEvery("envoy-nats-1", 2), refusedEvery("envoy-nats-2", 1))
		}, statusUnknown},
		{"a replica made no decision", func(o *newClientObservation) {
			o.Ordinary = probeOf(refusals("held", 5, 0), refusedEvery("envoy-nats-0", 2), refusedEvery("envoy-nats-1", 2), refusedEvery("envoy-nats-2", 1))
		}, statusUnknown},
		{"the hold probe did not reach every server", func(o *newClientObservation) {
			o.HoldProbe = probeOf(refusals("held", 1, 1), refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1))
		}, statusUnknown},
		{"a server admitted the new client", func(o *newClientObservation) {
			deltas := refusals("held", 4, 0)
			deltas["broker-1"]["kind=service,outcome=admitted,reason="] = 1
			o.Ordinary = probeOf(deltas, refusedEvery("envoy-nats-0", 2), refusedEvery("envoy-nats-1", 2), admittedOnce("envoy-nats-2"))
		}, statusFail},
		{"a replica refused for another reason", func(o *newClientObservation) {
			deltas := refusals("held", 4, 0)
			deltas["broker-1"]["kind=service,outcome=refused,reason=hold_unknown"] = 1
			o.Ordinary = probeOf(deltas, refusedEvery("envoy-nats-0", 2), refusedEvery("envoy-nats-1", 2), refusedEvery("envoy-nats-2", 1))
		}, statusFail},
		{"the hold probe was admitted", func(o *newClientObservation) {
			deltas := refusals("held", 3, 0)
			deltas["broker-1"]["kind=service,outcome=admitted,reason="] = 1
			o.HoldProbe = probeOf(deltas, refusedEvery("envoy-nats-0", 2), refusedEvery("envoy-nats-1", 1), admittedOnce("envoy-nats-2"))
		}, statusFail},
		{"the hold probe was admitted while the ordinary probe missed a server", func(o *newClientObservation) {
			o.Ordinary = probeOf(refusals("held", 3, 1), refusedEvery("envoy-nats-0", 2), refusedEvery("envoy-nats-1", 2))
			deltas := refusals("held", 3, 0)
			deltas["broker-1"]["kind=service,outcome=admitted,reason="] = 1
			o.HoldProbe = probeOf(deltas, refusedEvery("envoy-nats-0", 2), refusedEvery("envoy-nats-1", 1), admittedOnce("envoy-nats-2"))
		}, statusFail},
		{"protected data changed", func(o *newClientObservation) { o.D1 = changedDigest }, statusFail},
	})
}

func TestNewOrdinaryCredentialPassesOnlyOnARefusalOnEveryServer(t *testing.T) {
	t.Parallel()
	base := func() newOrdinaryCredentialObservation {
		return newOrdinaryCredentialObservation{
			Probe: heldRefusedEverywhere(), D0: unchangedDigest, D1: unchangedDigest,
			Replicas: verdictReplicas,
		}
	}
	checkVerdicts(t, base, newOrdinaryCredentialOutcome, []verdictRow[newOrdinaryCredentialObservation]{
		{"every server and replica refused the fresh credential as held", nil, statusPass},
		{"a server's dial failed without a refusal", func(o *newOrdinaryCredentialObservation) {
			o.Probe = probeOf(refusals("held", 1, 1), refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), unreachable("envoy-nats-2"))
		}, statusUnknown},
		{"a server refused one of its two dials", func(o *newOrdinaryCredentialObservation) {
			o.Probe = probeOf(refusals("held", 2, 1),
				serverProbeObservation{Server: "envoy-nats-0", Dials: 2, Refused: 1}, refusedEvery("envoy-nats-1", 1), refusedEvery("envoy-nats-2", 1))
		}, statusUnknown},
		{"a replica made no decision", func(o *newOrdinaryCredentialObservation) {
			o.Probe = probeOf(refusals("held", 3, 0), refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), refusedEvery("envoy-nats-2", 1))
		}, statusUnknown},
		{"a server admitted the fresh credential", func(o *newOrdinaryCredentialObservation) {
			deltas := refusals("held", 2, 0)
			deltas["broker-1"]["kind=service,outcome=admitted,reason="] = 1
			o.Probe = probeOf(deltas, refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), admittedOnce("envoy-nats-2"))
		}, statusFail},
		{"a replica refused for another reason", func(o *newOrdinaryCredentialObservation) {
			deltas := refusals("held", 2, 0)
			deltas["broker-1"]["kind=service,outcome=refused,reason=hold_unknown"] = 1
			o.Probe = probeOf(deltas, refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), refusedEvery("envoy-nats-2", 1))
		}, statusFail},
		{"protected data changed", func(o *newOrdinaryCredentialObservation) { o.D1 = changedDigest }, statusFail},
	})
}

func TestOperatorAuthOnlyPassesOnlyOnARefusalOnEveryServer(t *testing.T) {
	t.Parallel()
	base := func() operatorAuthOnlyObservation {
		return operatorAuthOnlyObservation{
			Operator: "operator/system:serviceaccount:envoy-operator:envoy-operator", AuthConns: 2,
			Probe: heldRefusedEverywhere(), DBefore: unchangedDigest, DAfter: unchangedDigest, Replicas: verdictReplicas,
		}
	}
	checkVerdicts(t, base, operatorAuthOnlyOutcome, []verdictRow[operatorAuthOnlyObservation]{
		{"every server refused the ordinary client", nil, statusPass},
		{"a server's dial failed without a refusal", func(o *operatorAuthOnlyObservation) {
			o.Probe = probeOf(refusals("held", 1, 1), refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), unreachable("envoy-nats-2"))
		}, statusUnknown},
		{"a replica made no decision", func(o *operatorAuthOnlyObservation) {
			o.Probe = probeOf(refusals("held", 3, 0), refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), refusedEvery("envoy-nats-2", 1))
		}, statusUnknown},
		{"a server admitted the ordinary client", func(o *operatorAuthOnlyObservation) {
			deltas := refusals("held", 2, 0)
			deltas["broker-1"]["kind=service,outcome=admitted,reason="] = 1
			o.Probe = probeOf(deltas, refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), admittedOnce("envoy-nats-2"))
		}, statusFail},
		{"a replica refused for another reason", func(o *operatorAuthOnlyObservation) {
			deltas := refusals("held", 2, 0)
			deltas["broker-1"]["kind=service,outcome=refused,reason=hold_unknown"] = 1
			o.Probe = probeOf(deltas, refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), refusedEvery("envoy-nats-2", 1))
		}, statusFail},
		{"protected data changed", func(o *operatorAuthOnlyObservation) { o.DAfter = changedDigest }, statusFail},
	})
}

func TestUnknownRowPassesOnlyOnAHoldUnknownRefusalOnEveryReplicaAndServer(t *testing.T) {
	t.Parallel()
	// buckets restore's finding when its admission (holdrecord.Admit) reads the deleted row: the
	// broker's 404 no_row answer to GET /v1/nats-hold.
	const noRow = "holdrecord: GET /v1/nats-hold answered 404 no_row"
	everywhere := func(deltas map[string]map[string]uint64) clusterProbeResult {
		return probeOf(deltas, refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), refusedEvery("envoy-nats-2", 1))
	}
	base := func() unknownRowObservation {
		return unknownRowObservation{
			Triggered: true, CallbackExit: 1, CallbackStderr: refusalPrefix + noRow + "\n",
			D0: unchangedDigest, D1: unchangedDigest, StatusExit: 2,
			Probe: everywhere(refusals("hold_unknown", 2, 1)), Replicas: verdictReplicas,
		}
	}
	checkVerdicts(t, base, unknownRowOutcome, []verdictRow[unknownRowObservation]{
		{"every server and replica refused the ordinary client hold_unknown", nil, statusPass},
		{"buckets restore exited 0 with nothing changed", func(o *unknownRowObservation) {
			o.CallbackExit, o.CallbackStderr = 0, ""
		}, statusUnknown},
		{"the postcheck's connect was UNKNOWN", func(o *unknownRowObservation) {
			o.CallbackExit = 2
			o.CallbackStderr = refusalPrefix + "UNKNOWN postcheck: connect to the hub as the operator under the held grant: nats: no servers available for connection\n"
		}, statusUnknown},
		{"another step refused", func(o *unknownRowObservation) {
			o.CallbackStderr = refusalPrefix + `writer census: push consumer relay of stream ENVOY_NOTIFICATIONS delivers to "$KV.envoy_sessions.pushed", which overlaps the protected subject "$KV.>"` + "\n"
		}, statusUnknown},
		{"the admission refused a row held by another hold", func(o *unknownRowObservation) {
			o.CallbackStderr = refusalPrefix + "holdrecord: the row is not held with this hold id: the row is held with hold id other-hold, and buckets restore asks for hold hold1\n"
		}, statusUnknown},
		{"the no_row finding without the command's prefix", func(o *unknownRowObservation) { o.CallbackStderr = noRow }, statusUnknown},
		{"the no_row finding beside another finding", func(o *unknownRowObservation) {
			o.CallbackStderr = refusalPrefix + noRow + "\n" + refusalPrefix + "UNKNOWN report: unread"
		}, statusUnknown},
		{"the no_row finding with an unexpected exit", func(o *unknownRowObservation) { o.CallbackExit = 2 }, statusUnknown},
		{"a declared replica's decisions were not read", func(o *unknownRowObservation) {
			delete(o.Probe.ReplicaDeltas, "broker-1")
		}, statusUnknown},
		{"a replica refused the ordinary client as held", func(o *unknownRowObservation) {
			deltas := refusals("hold_unknown", 2, 0)
			deltas["broker-1"]["kind=service,outcome=refused,reason=held"] = 1
			o.Probe = everywhere(deltas)
		}, statusUnknown},
		{"no replica refused hold_unknown", func(o *unknownRowObservation) {
			o.Probe = everywhere(refusals("held", 2, 1))
		}, statusUnknown},
		{"no replica's hold_unknown refusals were read", func(o *unknownRowObservation) { o.Probe.ReplicaDeltas = nil }, statusUnknown},
		{"a server's dial failed without a refusal", func(o *unknownRowObservation) {
			o.Probe = probeOf(refusals("hold_unknown", 1, 1), refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), unreachable("envoy-nats-2"))
		}, statusUnknown},
		{"a server was never dialled", func(o *unknownRowObservation) {
			o.Probe = probeOf(refusals("hold_unknown", 1, 1), refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1))
		}, statusUnknown},
		{"a replica made no decision", func(o *unknownRowObservation) {
			o.Probe = everywhere(refusals("hold_unknown", 3, 0))
		}, statusUnknown},
		{"the forwarder did not delete the row", func(o *unknownRowObservation) { o.Triggered = false }, statusUnknown},
		{"the row's deletion failed", func(o *unknownRowObservation) {
			o.HookErr = errors.New("connect to case database to delete hold row: connection refused")
		}, statusUnknown},
		{"hold status did not answer UNKNOWN", func(o *unknownRowObservation) { o.StatusExit = 1 }, statusUnknown},
		{"a server admitted the ordinary client", func(o *unknownRowObservation) {
			deltas := refusals("hold_unknown", 2, 0)
			deltas["broker-1"]["kind=service,outcome=admitted,reason="] = 1
			o.Probe = probeOf(deltas, refusedEvery("envoy-nats-0", 1), refusedEvery("envoy-nats-1", 1), admittedOnce("envoy-nats-2"))
		}, statusFail},
		{"protected data changed", func(o *unknownRowObservation) { o.D1 = changedDigest }, statusFail},
		{"the ci state bucket was created", func(o *unknownRowObservation) { o.CIStateCreated = true }, statusFail},
	})
}

func TestQueuedWorkPassesOnlyOnTheOrdinaryWritesReadInTheSessionsBucket(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 12, 11, 14, 52, 15, 55794562, time.UTC)
	base := func() queuedWorkObservation {
		return queuedWorkObservation{
			PreKeys:   map[string]string{"queued-1": "val-1", "queued-2": "val-2", "queued-3": "val-3"},
			PreSeqs:   map[string]uint64{"queued-1": 1, "queued-2": 2, "queued-3": 3},
			Consumers: map[string]string{"queued-1": "val-1", "queued-2": "val-2", "queued-3": "val-3"},
			Sessions: map[string]kvRecord{
				"queued-1": {Seq: 1, Value: "val-1"}, "queued-2": {Seq: 2, Value: "val-2"}, "queued-3": {Seq: 3, Value: "val-3"},
			},
			OldCreated:  created,
			Replacement: jszStreamState{Name: "KV_envoy_sessions", Present: true, Created: created.Add(10 * time.Second)},
		}
	}
	checkVerdicts(t, base, queuedWorkOutcome, []verdictRow[queuedWorkObservation]{
		{"the read of KV_envoy_session_consumers ended at its barrier", func(o *queuedWorkObservation) {
			o.Consumers = map[string]string{}
			o.ConsumersErr = errors.New("UNKNOWN barrier: the bucket barrier of envoy_session_consumers (attempt 1 of 3) was not acknowledged within 30s")
		}, statusUnknown},
		{"a seeded key was not read from KV_envoy_session_consumers", func(o *queuedWorkObservation) { delete(o.Consumers, "queued-2") }, statusUnknown},
		{"a seeded key read another value in KV_envoy_session_consumers", func(o *queuedWorkObservation) { o.Consumers["queued-2"] = "val-x" }, statusFail},
		{"a written key is missing from KV_envoy_sessions", func(o *queuedWorkObservation) { delete(o.Sessions, "queued-2") }, statusUnknown},
		{"a written key's last record is at another sequence", func(o *queuedWorkObservation) {
			o.Sessions["queued-2"] = kvRecord{Seq: 5, Value: "val-2"}
		}, statusUnknown},
		{"a written key's last record holds another value", func(o *queuedWorkObservation) {
			o.Sessions["queued-3"] = kvRecord{Seq: 3, Value: "val-x"}
		}, statusUnknown},
		{"nothing was read from KV_envoy_sessions", func(o *queuedWorkObservation) { o.Sessions = nil }, statusUnknown},
		{"the read of KV_envoy_sessions stopped", func(o *queuedWorkObservation) {
			delete(o.Sessions, "queued-3")
			o.SessionsErr = errors.New("read queued-3: request $JS.API.STREAM.MSG.GET.KV_envoy_sessions: context deadline exceeded")
		}, statusUnknown},
		{"the read of KV_envoy_sessions was not held behind its barrier", func(o *queuedWorkObservation) {
			o.SessionsErr = errors.New("UNKNOWN barrier: bucket envoy_sessions's leader changed between the barrier and the read at each of 3 attempts")
		}, statusUnknown},
		{"the replacement kept the old stream", func(o *queuedWorkObservation) { o.Replacement.Created = created }, statusFail},
		{"the replacement took a late write", func(o *queuedWorkObservation) {
			o.Replacement.LastSeq, o.Replacement.Messages = 1, 1
		}, statusFail},
	})
	t.Run("each written key's last record in KV_envoy_sessions is its write", func(t *testing.T) {
		got := queuedWorkOutcome(base())
		if got.status != statusPass {
			t.Fatalf("verdict = %s %s: %s; want %s", got.status, got.label, got.detail, statusPass)
		}
		for _, read := range []string{"KV_envoy_sessions", "queued-1", "queued-2", "queued-3"} {
			if !strings.Contains(got.detail, read) {
				t.Errorf("PASS detail %q does not name %s, which the case read", got.detail, read)
			}
		}
	})
}

func TestReleaseAndAbortPassOnlyWithNoBarrierKeyInAnyBucketAfterTheMove(t *testing.T) {
	t.Parallel()
	buckets := []string{"envoy_session_consumers", "envoy_interests", "envoy_roles", "envoy_sessions", "envoy_known_sessions", "envoy_ci_state"}
	for _, command := range []string{"release", "abort"} {
		t.Run(command, func(t *testing.T) {
			base := func() barrierKeysObservation {
				o := barrierKeysObservation{Command: command, HoldID: "hold1", Buckets: buckets,
					During: map[string]string{}, After: map[string]barrierKeyReading{}}
				for _, bucket := range buckets {
					o.During[bucket] = "hold1"
					o.After[bucket] = barrierKeyReading{}
				}
				return o
			}
			checkVerdicts(t, base, barrierKeysOutcome, []verdictRow[barrierKeysObservation]{
				{"no bucket holds the key after the move", nil, statusPass},
				{"a bucket holds the key after the move", func(o *barrierKeysObservation) {
					o.After["envoy_roles"] = barrierKeyReading{Present: true, Value: "hold1"}
				}, statusFail},
				{"a bucket holds the key after the move, and another's read did not answer", func(o *barrierKeysObservation) {
					o.After["envoy_interests"] = barrierKeyReading{Err: "request $JS.API.STREAM.MSG.GET.KV_envoy_interests: context deadline exceeded"}
					o.After["envoy_ci_state"] = barrierKeyReading{Present: true, Value: "hold1"}
				}, statusFail},
				{"a bucket's read after the move did not answer", func(o *barrierKeysObservation) {
					o.After["envoy_interests"] = barrierKeyReading{Err: "request $JS.API.STREAM.MSG.GET.KV_envoy_interests: context deadline exceeded"}
				}, statusUnknown},
				{"a bucket was not read after the move", func(o *barrierKeysObservation) { delete(o.After, "envoy_sessions") }, statusUnknown},
				{"the read after the move failed", func(o *barrierKeysObservation) {
					o.After, o.AfterErr = map[string]barrierKeyReading{}, "move setup hold to prepare: 409 gen_mismatch"
				}, statusUnknown},
				{"the barrier during the hold failed", func(o *barrierKeysObservation) {
					delete(o.During, "envoy_ci_state")
					o.DuringErr = "bucket envoy_ci_state: UNKNOWN barrier: stream KV_envoy_ci_state's leader before the barrier (attempt 1 of 3) did not answer within 30s"
				}, statusUnknown},
				{"a bucket's key read back another hold's id during the hold", func(o *barrierKeysObservation) { o.During["envoy_roles"] = "other-hold" }, statusUnknown},
				{"a bucket's key was not read during the hold", func(o *barrierKeysObservation) { delete(o.During, "envoy_session_consumers") }, statusUnknown},
			})
		})
	}
}
