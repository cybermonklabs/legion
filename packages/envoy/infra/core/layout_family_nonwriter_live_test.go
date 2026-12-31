package core_test

import (
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

type clientsGrant struct {
	name        string
	identities  []string
	allow, deny []string
	connect     func(t *testing.T) *rigClient
}

func (g clientsGrant) admits(subject string) bool {
	matches := func(pattern string) bool { return natsserver.SubjectMatchesFilter(subject, pattern) }
	return slices.ContainsFunc(g.allow, matches) && !slices.ContainsFunc(g.deny, matches)
}

var rigStaticIdentities = map[string][]string{
	rigListener:     {reviewed.IdentityListener},
	rigListenerHost: {reviewed.IdentityListener},
	rigHost:         {reviewed.IdentityListener},
	rigWebhook:      {reviewed.IdentityWebhookListener},
	rigDispatch:     {reviewed.IdentityDispatchListener, reviewed.IdentityDispatchOutbox},
	rigDaemon:       {reviewed.IdentityDaemon},
	rigSessions:     nil,
}

var calloutIdentities = map[string][]string{
	natsgrant.KindListener:         {reviewed.IdentityListener},
	natsgrant.KindWebhookListener:  {reviewed.IdentityWebhookListener},
	natsgrant.KindDispatch:         {reviewed.IdentityDispatchListener, reviewed.IdentityDispatchOutbox},
	natsgrant.KindDispatchListener: {reviewed.IdentityDispatchListener},
	natsgrant.KindEdgeListener:     {reviewed.IdentityEdgeListener},
	natsgrant.KindDaemon:           {reviewed.IdentityDaemon},
}

var hostRefusedFamilies = []string{native.NoticePrefix + ">", contracts.LegionWakeSubject("*")}

var listenerExposedFamilies = []string{"notifications.envoy.github_rate.>", bus.UnseenSessionSubject}

func listenerFamily(identity string) bool {
	return identity == reviewed.IdentityListener || identity == reviewed.IdentityWebhookListener || identity == reviewed.IdentityDispatchListener
}

func requireListenerExposure(t *testing.T, family string, g clientsGrant, subject string) {
	t.Helper()
	require.True(t, slices.ContainsFunc(g.identities, listenerFamily), "%s reaches %s, which only the listener family's grants reach with no deny", g.name, family)
	require.True(t, g.admits(subject), "%s's grant refuses %s: drive the family as every other", g.name, subject)
}

func calloutGrant(t *testing.T, kind string) natsgrant.Permissions {
	t.Helper()
	var grant natsgrant.Permissions
	var err error
	switch kind {
	case natsgrant.KindDispatch:
		grant = natsgrant.FamilyDeny(natsgrant.Dispatch(rigDispatch, natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener)
	case natsgrant.KindDispatchListener:
		grant = natsgrant.FamilyDeny(natsgrant.DispatchListener(rigDispatch, natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener)
	case natsgrant.KindListener:
		grant = natsgrant.FamilyDeny(natsgrant.Listener(rigListener, natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener)
	case natsgrant.KindWebhookListener:
		grant = natsgrant.FamilyDeny(natsgrant.WebhookListener(rigWebhook, natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener)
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
	case natsgrant.KindAuditRead:
		grant = natsgrant.AuditRead()
	case natsgrant.KindAuditDrill:
		grant = natsgrant.AuditDrill()
	case natsgrant.KindAuditDrillControl:
		grant = natsgrant.AuditDrillControl()
	case natsgrant.KindProbe:
		grant = natsgrant.HoldProbe()
	case natsgrant.KindConsumerAge:
		grant = natsgrant.ConsumerAge()
	case natsgrant.KindConsumerDrill:
		grant = natsgrant.ConsumerDrill()
	case natsgrant.KindCaptureRead:
		grant = natsgrant.CaptureRead()
	case natsgrant.KindSessionWatch:
		grant = natsgrant.SessionWatch()
	case natsgrant.KindRoleService:
		grant = natsgrant.RoleService()
	default:
		t.Fatalf("the test builds no grant of the kind %s", kind)
	}
	require.NoError(t, err, kind)
	return grant
}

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
// notifications.> allow, and its deny refuses it. The listener family's grants reach two such
// families with no deny of them, the github_rate lane and the subject of a message to a session
// that its writer may not see (listenerExposedFamilies), as they reach them with no layout; the
// test holds that exposure to them rather than drives it. The user a host's sessions share reaches
// the notice lane and a project's wake lane through its allow, and its deny refuses it both
// (hostRefusedFamilies). No other grant has a row for these two, nor for the other families that
// cross from CLIENTS - the kept lane's expiry, role, for and cursor families, the takeover lane and
// both exception families: Dispatch, the listener and the webhook listener write each of them, the
// listener host's user is the listener's, as the host's is for the others, and no other grant in
// CLIENTS reaches them, since the session pattern's and a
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
			captures := bus.StreamCapturableSubjects()
			notifications := createIn(t, side.Conn, bus.Stream, captures...)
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
					if g.name == rigHost && slices.Contains(hostRefusedFamilies, f.Pattern) {
						return false
					}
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
							require.True(t, slices.ContainsFunc(captures, func(pattern string) bool { return natsserver.SubjectMatchesFilter(subject, pattern) }), "the notification stream does not capture %s", subject)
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
			require.NotZero(t, rows, "no grant of a non-writer in CLIENTS reaches a family a CLIENTS writer publishes")
			require.NotZero(t, exposed, "no listener grant reaches a family of listenerExposedFamilies: drop it from the list")
		})
	}
}
