package core_test

import (
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

// clientsGrant is a grant the render or natsgrant builds for an identity that sits in CLIENTS: its
// name, the identities of the family table it runs as (none for one that writes no family), its
// publish allow and deny, and the connection the test makes under it.
type clientsGrant struct {
	name        string
	identities  []string
	allow, deny []string
	connect     func(t *testing.T) *rigClient
}

// admits reports whether g publishes subject, by the server's subject matcher.
func (g clientsGrant) admits(subject string) bool {
	matches := func(pattern string) bool { return natsserver.SubjectMatchesFilter(subject, pattern) }
	return slices.ContainsFunc(g.allow, matches) && !slices.ContainsFunc(g.deny, matches)
}

// rigStaticIdentities are the family table's identities each static user of the rig runs as: the
// listener under its own user, its host user and a host's user, which the host's sessions share,
// so that grant is the listener's; the webhook listener under its host user; Dispatch's listener
// and outbox under Dispatch's user; and the daemon. The session user runs none.
var rigStaticIdentities = map[string][]string{
	rigListener:     {reviewed.IdentityListener},
	rigListenerHost: {reviewed.IdentityListener},
	rigHost:         {reviewed.IdentityListener},
	rigWebhook:      {reviewed.IdentityWebhookListener},
	rigDispatch:     {reviewed.IdentityDispatchListener, reviewed.IdentityDispatchOutbox},
	rigDaemon:       {reviewed.IdentityDaemon},
	rigSessions:     nil,
}

// calloutIdentities are the family table's identities each kind the callout admits runs as; every
// other kind runs none.
var calloutIdentities = map[string][]string{
	natsgrant.KindListener:        {reviewed.IdentityListener},
	natsgrant.KindWebhookListener: {reviewed.IdentityWebhookListener},
	natsgrant.KindDispatch:        {reviewed.IdentityDispatchListener, reviewed.IdentityDispatchOutbox},
	natsgrant.KindEdgeListener:    {reviewed.IdentityEdgeListener},
	natsgrant.KindDaemon:          {reviewed.IdentityDaemon},
}

// listenerExposedFamilies are the families that cross from CLIENTS for their writers and that the
// listener family's grants reach through notifications.> with no deny of their own. A grant that
// reaches one is held to the listener family and to admitting the subject, so a deny of it, or
// another grant reaching it, fails the test.
var listenerExposedFamilies = []string{"notifications.envoy.github_rate.>"}

// listenerFamily reports whether identity is the listener's or the webhook listener's.
func listenerFamily(identity string) bool {
	return identity == reviewed.IdentityListener || identity == reviewed.IdentityWebhookListener
}

// requireListenerExposure holds g's reach of subject, an instance of family, a family of
// listenerExposedFamilies: g is the listener family's, and its grant admits subject.
func requireListenerExposure(t *testing.T, family string, g clientsGrant, subject string) {
	t.Helper()
	require.True(t, slices.ContainsFunc(g.identities, listenerFamily), "%s reaches %s, which only the listener family's grants reach with no deny", g.name, family)
	require.True(t, g.admits(subject), "%s's grant refuses %s: drive the family as every other", g.name, subject)
}

// calloutGrant is the grant natsgrant builds for kind's rig entry (rigServices), the released
// operator's for the operator's service user, which the callout answers with no hold row.
func calloutGrant(t *testing.T, kind string) natsgrant.Permissions {
	t.Helper()
	var grant natsgrant.Permissions
	var err error
	switch kind {
	case natsgrant.KindDispatch:
		grant = natsgrant.Dispatch(rigDispatch)
	case natsgrant.KindListener:
		grant = natsgrant.Listener(rigListener)
	case natsgrant.KindWebhookListener:
		grant = natsgrant.WebhookListener(rigWebhook)
	case natsgrant.KindDaemon:
		grant = natsgrant.Daemon()
	case natsgrant.KindMeasure:
		grant = natsgrant.Measure()
	case natsgrant.KindJSRead:
		grant = natsgrant.JSRead()
	case natsgrant.KindProofFrontier:
		grant, err = natsgrant.ProofFrontier([]string{"PROJ"})
	case natsgrant.KindStepDown:
		grant = natsgrant.StepDown()
	case natsgrant.KindOSSVFind:
		grant = natsgrant.OSSVFind()
	case natsgrant.KindOSSVFindConsumers:
		grant = natsgrant.OSSVFindConsumers()
	case natsgrant.KindTopology:
		grant = natsgrant.Topology()
	case natsgrant.KindEdgeListener:
		grant, err = natsgrant.Edge(rigEdge, []string{"P1"})
	case natsgrant.KindOperator:
		grant = natsgrant.Operator(natsgrant.OperatorPhaseReleased)
	case natsgrant.KindProbe:
		grant = natsgrant.HoldProbe()
	case natsgrant.KindConsumerAge:
		grant = natsgrant.ConsumerAge()
	case natsgrant.KindConsumerDrill:
		grant = natsgrant.ConsumerDrill()
	case natsgrant.KindCaptureRead:
		grant = natsgrant.CaptureRead()
	default:
		t.Fatalf("the test builds no grant of the kind %s", kind)
	}
	require.NoError(t, err, kind)
	return grant
}

// clientsGrants are the grants of r's identities in CLIENTS at step: each static user the rig's hub
// renders, under its rendered rules, then each kind the reviewed placements put in CLIENTS, under
// natsgrant's grant of it, a session under its own.
func clientsGrants(t *testing.T, r *stepRig, step natslayout.Step) []clientsGrant {
	t.Helper()
	var grants []clientsGrant
	for _, u := range r.hub.auth.Users {
		identities, ok := rigStaticIdentities[u.Name]
		if !ok {
			continue
		}
		name, seed := u.Name, r.hub.seeds[u.Name]
		grants = append(grants, clientsGrant{name: name, identities: identities, allow: u.Publish.Allow, deny: u.Publish.Deny, connect: func(t *testing.T) *rigClient {
			if name == rigSessions {
				return mustConnect(t, r.s.url, name)
			}
			return static(t, r.s.url, name, seed)
		}})
	}
	for _, p := range reviewed.Placements(string(step)) {
		if p.Account != natslayout.ClientsAccount || p.Kind == natslayout.KindStatic {
			continue
		}
		kind := p.Kind
		if kind == natslayout.KindSession {
			grant, err := natsgrant.Session("non-writer")
			require.NoError(t, err)
			grants = append(grants, clientsGrant{name: "callout-session", allow: grant.Publish, deny: grant.PublishDeny, connect: func(t *testing.T) *rigClient {
				c, err := r.callout.sessionClient(t, r.s.url, "non-writer")
				require.NoError(t, err, "the session was refused")
				return c
			}})
			continue
		}
		grant := calloutGrant(t, kind)
		grants = append(grants, clientsGrant{name: "callout-" + kind, identities: calloutIdentities[kind], allow: grant.Publish, deny: grant.PublishDeny, connect: func(t *testing.T) *rigClient {
			c, err := service(t, r.s.url, kind, "", "")
			require.NoError(t, err, "the callout refused %s", kind)
			return c
		}})
	}
	return grants
}

// reachedSubjects are an instance of where each pattern of allow meets f's pattern, each lying
// under f: the subjects of f that a grant with that allow reaches.
func reachedSubjects(f reviewed.Family, allow []string) []string {
	var subjects []string
	for _, pattern := range allow {
		meet, ok := natsgrant.SubjectsMeet(pattern, f.Pattern)
		if !ok {
			continue
		}
		if subject := instance(meet); underFamily(f, subject) && !slices.Contains(subjects, subject) {
			subjects = append(subjects, subject)
		}
	}
	return subjects
}

// familyName is a family's pattern as a subtest's name: its tokens but the wildcards, after
// notifications.envoy., joined by "-".
func familyName(pattern string) string {
	var tokens []string
	for _, token := range strings.Split(strings.TrimPrefix(pattern, "notifications.envoy."), ".") {
		if token != "*" && token != ">" {
			tokens = append(tokens, token)
		}
	}
	return strings.Join(tokens, "-")
}

// A non-writer in CLIENTS is refused a family that a CLIENTS writer publishes by its own grant, at
// each step: the family crosses from CLIENTS and an import belongs to the whole account, so the
// layout cannot refuse it there. With the notification stream in its holder, for each family that
// crosses from CLIENTS by the reviewed rows (writerSubjects), each grant the render or natsgrant builds
// for an identity that sits in CLIENTS and writes no part of the family (clientsGrants: the rig's
// static users, Dispatch's, the daemon's and the session user's among them, and each kind the
// reviewed placements put in CLIENTS, a session among them, under natsgrant's grant of it), whose
// publish allow meets the family, publishes an instance of where they meet: the server sends its
// permissions violation and the stream's message count stays. The twin: a writer of the family in
// CLIENTS publishes the same subject and the stream stores it. Dispatch's grant, its static user's
// and the callout's, reaches such a family, notifications.envoy.resume.>, through its
// notifications.> allow, and its deny refuses it. The listener family's grants reach one such
// family with no deny of it, the github_rate lane (listenerExposedFamilies), as they reach it with
// no layout; the test holds that exposure to them rather than drives it. The other families that
// cross from CLIENTS - the kept lane's expiry, role, for and cursor families, the takeover lane,
// both exception families and a project's wake lane - need no row: Dispatch, the listener and the
// webhook listener write each of them, the host's and the listener host's users are the
// listener's, and no other grant in CLIENTS reaches them, since the session pattern's and a
// session's publish only reply inboxes and agent stream frames, the daemon's only its JetStream
// calls and the github_rate lane it writes, the edge listener's only the lanes it writes, and
// every other kind's only JetStream calls and its own inbox. A family a CLIENTS writer
// publishes that no crossing carries from CLIENTS (notifications.envoy.deliver.>,
// notifications.envoy.relayreply.>, notifications.envoy.refused_message_end.> and the private wake
// lane) needs none either: the layout refuses every CLIENTS publish of it, as
// TestEachFamilysNamedWriterPublishesAndOthersAreRefused shows. A project's agent input
// (notifications.legion.*.input.v1.>), which no crossing carries from CLIENTS either, has no row,
// since no grant of the tree denies it: Dispatch's and the listener's notifications.> allow reach
// it, and only the layout refuses its CLIENTS publish.
func TestANonWriterInCLIENTSIsRefusedByItsOwnGrant(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			sides, added := storeSides(t, natsLayout(t, step), bus.Stream)
			r := startStepRig(t, step, nil, "", added...)
			side := static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
			notifications := createIn(t, side.Conn, bus.Stream, bus.StreamCarriedSubjects()...)
			grants := clientsGrants(t, r, step)
			conns := map[string]*rigClient{}
			for _, g := range grants {
				conns[g.name] = g.connect(t)
				require.Equal(t, natslayout.ClientsAccount, r.s.account(t, conns[g.name].Conn), g.name)
			}
			rows, exposed := 0, 0
			for _, f := range reviewed.Families() {
				if len(writerSubjects(t, string(step), f, natslayout.ClientsAccount)) == 0 {
					continue
				}
				exposure := slices.Contains(listenerExposedFamilies, f.Pattern)
				writes := func(g clientsGrant) bool {
					return slices.ContainsFunc(g.identities, func(identity string) bool { return slices.Contains(f.Writers, identity) })
				}
				for _, g := range grants {
					if writes(g) {
						continue
					}
					for _, subject := range reachedSubjects(f, g.allow) {
						if exposure {
							exposed++
							t.Run(familyName(f.Pattern)+"/"+g.name+"/exposed", func(t *testing.T) { requireListenerExposure(t, f.Pattern, g, subject) })
							continue
						}
						rows++
						writer := slices.IndexFunc(grants, func(w clientsGrant) bool { return writes(w) && w.admits(subject) })
						t.Run(familyName(f.Pattern)+"/"+g.name, func(t *testing.T) {
							require.True(t, bus.StreamCaptures(subject), "the notification stream does not capture %s", subject)
							before := streamMsgs(t, notifications)
							requireRefusedBeside(t, conns[g.name].Conn, subject, []byte("non-writer"), natsgo.ErrPermissionViolation, func(t *testing.T) {
								require.Equal(t, before, streamMsgs(t, notifications), "%s's publish of %s was stored", g.name, subject)
							})
							t.Run("twin", func(t *testing.T) {
								require.GreaterOrEqual(t, writer, 0, "no writer of %s in CLIENTS publishes %s", f.Pattern, subject)
								requireStored(t, conns[grants[writer].name].Conn, notifications, subject)
							})
						})
					}
				}
			}
			// A grant table that reached nothing would leave the drive with no row to fail.
			require.NotZero(t, rows, "no grant of a non-writer in CLIENTS reaches a family a CLIENTS writer publishes")
			require.NotZero(t, exposed, "no listener grant reaches a family of listenerExposedFamilies: drop it from the list")
		})
	}
}
