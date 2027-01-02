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
	rigHost:         nil,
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
	natsgrant.KindOperator:         {reviewed.IdentityOperator},
}

func calloutGrant(t *testing.T, kind string) natsgrant.Permissions {
	t.Helper()
	var grant natsgrant.Permissions
	var err error
	switch kind {
	case natsgrant.KindDispatch:
		grant = natsgrant.FamilyDeny(natsgrant.Dispatch(rigDispatch, natslayout.StoreAccountWords()), natsgrant.FamilyGrantDispatch)
		grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsWrite()...)
	case natsgrant.KindDispatchListener:
		grant = natsgrant.FamilyDeny(natsgrant.DispatchListener(rigDispatch, natslayout.StoreAccountWords()), natsgrant.FamilyGrantDispatchListener)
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
	case natsgrant.KindLinuxFlush:
		grant = natsgrant.LinuxFlush()
	case natsgrant.KindLinuxFlushConsumers:
		grant = natsgrant.LinuxFlushConsumers()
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
	case natsgrant.KindWakeAdvisories:
		grant, err = natsgrant.WakeAdvisories(natslayout.AccountWord(natslayout.JetStreamAccount), rigWakeReaders)
	case natsgrant.KindCaptureRead:
		grant = natsgrant.CaptureRead()
	case natsgrant.KindSessionWatch:
		grant = natsgrant.SessionWatch()
	case natsgrant.KindRoleService:
		grant = natsgrant.RoleService()
	case natsgrant.KindFanoutAnswer:
		grant = natsgrant.FanoutAnswer()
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

func TestANonWriterInCLIENTSIsRefusedByItsOwnGrant(t *testing.T) {
	t.Parallel()
	for _, step := range layoutSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			sides, added := storeSides(t, natsLayout(t, step), bus.Stream, "KV_"+bus.PrivateProjectsBucket)
			r := startStepRig(t, step, nil, "", added...)
			side := static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed)
			captures := bus.StreamCapturableSubjects()
			notifications := createIn(t, side.Conn, bus.Stream, captures...)
			keySide := static(t, r.s.url, sides["KV_"+bus.PrivateProjectsBucket].name, sides["KV_"+bus.PrivateProjectsBucket].seed)
			privateProjects := createIn(t, keySide.Conn, "KV_"+bus.PrivateProjectsBucket, "$KV."+bus.PrivateProjectsBucket+".>")
			grants := clientsGrants(t, r, step)
			conns := map[string]*rigClient{}
			for _, g := range grants {
				conns[g.name] = g.connect(t)
				require.Equal(t, natslayout.ClientsAccount, r.s.account(t, conns[g.name].Conn), g.name)
			}
			rows := 0
			for _, f := range reviewed.Families() {
				if len(writerSubjects(t, string(step), f, natslayout.ClientsAccount)) == 0 {
					continue
				}
				writes := func(g clientsGrant) bool {
					return slices.ContainsFunc(g.identities, func(identity string) bool { return slices.Contains(f.Writers, identity) })
				}
				for _, g := range grants {
					if writes(g) {
						continue
					}
					for _, subject := range reachedSubjects(f, g.allow) {
						rows++
						writer := slices.IndexFunc(grants, func(w clientsGrant) bool { return writes(w) && w.admits(subject) })
						t.Run(familyName(f.Pattern)+"/"+g.name, func(t *testing.T) {
							stream := notifications
							if strings.HasPrefix(subject, "$KV.") {
								require.True(t, natsserver.SubjectMatchesFilter(subject, "$KV."+bus.PrivateProjectsBucket+".>"), "no fixture captures %s", subject)
								stream = privateProjects
							} else {
								require.True(t, slices.ContainsFunc(captures, func(pattern string) bool { return natsserver.SubjectMatchesFilter(subject, pattern) }), "the notification stream does not capture %s", subject)
							}
							before := streamMsgs(t, stream)
							requireRefusedBeside(t, conns[g.name].Conn, subject, []byte("non-writer"), natsgo.ErrPermissionViolation, func(t *testing.T) {
								require.Equal(t, before, streamMsgs(t, stream), "%s's publish of %s was stored", g.name, subject)
							})
							t.Run("twin", func(t *testing.T) {
								require.GreaterOrEqual(t, writer, 0, "no writer of %s in CLIENTS publishes %s", f.Pattern, subject)
								requireStored(t, conns[grants[writer].name].Conn, stream, subject)
							})
						})
					}
				}
			}
			require.NotZero(t, rows, "no grant of a non-writer in CLIENTS reaches a family a CLIENTS writer publishes")
		})
	}
}
