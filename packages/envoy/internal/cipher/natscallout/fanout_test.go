//go:build unix

package natscallout

import (
	"encoding/base64"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const fanoutAccount = "system:serviceaccount:example-ns:example-fanout"

func fanoutLogins(t testing.TB) []config.NATSService {
	t.Helper()
	logins, err := config.ParseNATSServices("fanout/-/*="+fanoutAccount+" fanout-answer/-/*="+fanoutAccount, boot.Settings{})
	require.NoError(t, err)
	return logins
}

func TestOneTokenOfFanoutGetsEachOfItsTwoLogins(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	deps := Deps{Now: func() time.Time { return now }, ServiceToken: serviceTokens(map[string]platformToken{
		"hour":   {account: fanoutAccount, issued: now, expiry: now.Add(time.Hour)},
		"short":  {account: fanoutAccount, issued: now, expiry: now.Add(3 * time.Minute)},
		"others": {account: "system:serviceaccount:other-ns:example-fanout", issued: now, expiry: now.Add(time.Hour)},
	})}
	for _, row := range []struct {
		user, placed string
		grant        natsgrant.Permissions
		owner        natsgrant.ConsumerOwner
	}{
		{"fanout", natslayout.FanoutAccount, natsgrant.Fanout(), natsgrant.FanoutOwner()},
		{"fanout-answer", natslayout.ClientsAccount, natsgrant.FanoutAnswer(), natsgrant.ConsumerOwner{}},
	} {
		for step, account := range map[natslayout.Step]string{natslayout.StepNone: "", natslayout.StepFirstHold: row.placed, natslayout.StepContainment: row.placed} {
			for token, life := range map[string]time.Duration{"hour": 10 * time.Minute, "short": 3 * time.Minute} {
				t.Run(row.user+"/"+string(step)+"/"+token, func(t *testing.T) {
					req := requestAs(row.user, token)
					req.Received = now
					if step != natslayout.StepNone {
						req.ServerTags = []string{natslayout.StepTag(step)}
					}
					decision, err := Decide(t.Context(), deps, fanoutLogins(t), req)
					require.NoError(t, err)
					require.Equal(t, Decision{Name: row.user + "/" + fanoutAccount, Grant: row.grant, Expires: now.Add(life),
						Owner: row.owner, Drawn: true, Account: account}, decision)
					require.Equal(t, row.grant, issued(fixtureInventory(t), decision), "the grant as issued")
				})
			}
		}
	}
	for name, req := range map[string]Request{
		"another account storing":   requestAs("fanout", "others"),
		"another account answering": requestAs("fanout-answer", "others"),
		"the user of most services": requestAs(natscred.ServiceUser, "hour"),
		"a user of no kind":         requestAs("fanout-other", "hour"),
	} {
		_, err := Decide(t.Context(), deps, fanoutLogins(t), req)
		var refusal *Refusal
		require.ErrorAs(t, err, &refusal, name)
	}
}

func TestFanoutAsksItsLoginAndAnswersDispatchOnARealHub(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	dispatchSeed, dispatchKey := testnats.User(t)
	dispatch := natsgrant.Dispatch("example-dispatch", natslayout.StoreAccountWords())
	adminSeed, adminKey := testnats.User(t)
	url := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: dispatchKey, Publish: dispatch.Publish, Subscribe: dispatch.Subscribe},
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	settings := serviceSettings(t, url, keys)
	settings.Services = fanoutLogins(t)
	now := time.Now()
	startServiceWith(t, settings, Deps{ServiceToken: serviceTokens(map[string]platformToken{
		"token":  {account: fanoutAccount, issued: now, expiry: now.Add(time.Hour)},
		"others": {account: "system:serviceaccount:other-ns:example-fanout", issued: now, expiry: now.Add(time.Hour)},
	})}, Decide)
	connect := func(user, token string, options ...nats.Option) (*nats.Conn, error) {
		conn, err := nats.Connect(url, append(options, nats.UserInfo(user, token), nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect())...)
		if err == nil {
			t.Cleanup(conn.Close)
		}
		return conn, err
	}
	for _, user := range []string{"fanout", "fanout-answer"} {
		_, err := connect(user, "others")
		require.ErrorIs(t, err, nats.ErrAuthorization, user)
	}

	store, err := connect("fanout", "token", nats.CustomInboxPrefix(natsgrant.FanoutInbox))
	require.NoError(t, err)
	login, err := store.Request(natsgrant.LoginSubject, nil, testwait.UntilGiveUp(t))
	require.NoError(t, err)
	require.Contains(t, string(login.Data), "fanout")

	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(nats.MaxWait(testwait.UntilGiveUp(t)))
	require.NoError(t, err)
	agents, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.LegionAgentBucket, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	_, err = agents.Put("session.ses_a", []byte("its entry"))
	require.NoError(t, err)
	const entry = "$KV." + bus.LegionAgentBucket + ".session.ses_a"
	read, err := store.Request("$JS.API.STREAM.MSG.GET.KV_"+bus.LegionAgentBucket, []byte(`{"last_by_subj":"`+entry+`"}`), testwait.UntilGiveUp(t))
	require.NoError(t, err)
	require.Contains(t, string(read.Data), base64.StdEncoding.EncodeToString([]byte("its entry")))
	require.NoError(t, store.Publish(entry, []byte("another entry")))
	require.NoError(t, store.FlushTimeout(testwait.UntilGiveUp(t)))
	require.ErrorIs(t, store.LastError(), nats.ErrPermissionViolation)
	stands, err := agents.Get("session.ses_a")
	require.NoError(t, err)
	require.Equal(t, "its entry", string(stands.Value()))

	answering, err := connect("fanout-answer", "token")
	require.NoError(t, err)
	_, err = answering.Subscribe(natsgrant.FanoutAsk, func(question *nats.Msg) { _ = question.Respond([]byte("ses_a")) })
	require.NoError(t, err)
	require.NoError(t, answering.FlushTimeout(testwait.UntilGiveUp(t)))
	asking, err := testnats.ConnectSeed(t, url, dispatchSeed, nats.CustomInboxPrefix(natsgrant.FanoutDispatchAnswers))
	require.NoError(t, err)
	t.Cleanup(asking.Close)
	answer, err := asking.Request(natsgrant.FanoutAsk, []byte("followers"), testwait.UntilGiveUp(t))
	require.NoError(t, err)
	require.Equal(t, "ses_a", string(answer.Data))
}

type hubLogin struct {
	kind, name string
	phase      natsgrant.OperatorPhase
	rig        *placementRig
	// notAtAStep says that the auth service refuses the login where a layout step places it.
	notAtAStep bool
}

func hubLogins(t *testing.T) []hubLogin {
	t.Helper()
	var logins []hubLogin
	add := func(kind, name string, phase natsgrant.OperatorPhase, change func(r *placementRig)) {
		r := newPlacementRig(t, config.NATSServiceKinds()...)
		r.setPhase(t, phase)
		change(r)
		logins = append(logins, hubLogin{kind: kind, name: name, phase: phase, rig: r})
	}
	for _, phase := range operatorPhases {
		add("", "while the hold is "+string(phase), phase, func(*placementRig) {})
	}
	itsProjects := func(r *placementRig) {
		services, err := config.ParseNATSServices("daemon/-/-="+placementAccountOf(config.NATSDaemon), boot.Settings{})
		require.NoError(t, err)
		r.services = services
		r.deps.DaemonProjects = func(string, string) ([]string, bool) { return []string{"ACME"}, true }
	}
	add(natsgrant.KindDaemon, "held to its projects", natsgrant.OperatorPhaseReleased, itsProjects)
	for name, admission := range map[string]sessionpath.Admission{
		"on the path legacy":              {Path: sessionpath.Legacy},
		"on the path native":              {Path: sessionpath.Native},
		"that cannot run its path native": {Path: sessionpath.Native, TwoSubscribes: true},
	} {
		admission.Link = linkOf("a-link")
		add(natslayout.KindSession, name, natsgrant.OperatorPhaseReleased, func(r *placementRig) {
			r.deps.Paths, r.deps.Lists = pathAnswer(admission, nil, nil), listAnswer("a-list", nil, nil)
			r.deps.NativeGrant = natsgrant.NativeSession
		})
		logins[len(logins)-1].notAtAStep = admission.Path == sessionpath.Native && !admission.TwoSubscribes
	}
	return logins
}

func keptFanoutCalls(t *testing.T, layout natslayout.Layout, occupant natslayout.Occupant, phase natsgrant.OperatorPhase) []natsgrant.FanoutCall {
	t.Helper()
	var grant natsgrant.Permissions
	var onReaders []string
	switch occupant.Kind {
	case natsgrant.KindFanout:
		grant, onReaders = natsgrant.Fanout(), []string{"RESET.", "MSG.NEXT."}
	case natsgrant.KindTopology:
		grant, onReaders = natsgrant.Topology(), []string{"CREATE."}
	case natsgrant.KindOperator:
		switch account, store := layout.Account(layout.Place(occupant)); {
		case occupant.User == natscred.HoldCensusUser:
			return nil
		case layout.Step == natslayout.StepNone:
			grant = noTagOperatorGrant(t, phase)
		case store && natslayout.IsOperatorUser(occupant.User):
			grant = storeOperatorGrant(layout, account)
		case phase == natsgrant.OperatorPhaseHeld:
			grant = natsgrant.HeldClientsOperator()
		default:
			grant = natsgrant.Operator(phase)
		}
	default:
		return nil
	}
	return slices.DeleteFunc(natsgrant.FanoutCallsOf(grant), func(call natsgrant.FanoutCall) bool {
		_, _, reader := strings.Cut(call.On, ".")
		return reader && !slices.ContainsFunc(onReaders, func(verb string) bool { return strings.HasPrefix(call.Form, "$JS.API.CONSUMER."+verb) })
	})
}

func TestNoLoginReachesFanoutButItsOwners(t *testing.T) {
	t.Parallel()
	logins := hubLogins(t)
	steps := maps.Clone(stepTags)
	steps[string(natslayout.StepNone)] = ""
	for step, tag := range steps {
		t.Run("step "+step, func(t *testing.T) {
			t.Parallel()
			layout := declaredLayout(t, natslayout.Step(step))
			var tags []string
			occupants := []natslayout.Occupant{sessionOccupant}
			if tag != "" {
				tags, occupants = []string{tag}, nil
			}
			for _, placement := range layout.Placements {
				occupants = append(occupants, placement.Occupant)
			}
			placed := len(occupants)
			kinds := config.NATSServiceKinds()
			for _, kind := range kinds {
				for _, user := range (config.NATSService{Kind: kind}).Users() {
					if occupant := (natslayout.Occupant{Kind: string(kind), User: user}); !slices.Contains(occupants[:placed], occupant) {
						occupants = append(occupants, occupant)
					}
				}
			}
			judged := 0
			for i, occupant := range occupants {
				if occupant.Kind == natslayout.KindStatic || (occupant.Kind == natsgrant.KindCatchupCensus && !slices.Contains(kinds, config.NATSServiceKind(occupant.Kind))) {
					continue
				}
				before := judged
				for _, login := range logins {
					if login.kind != "" && login.kind != occupant.Kind {
						continue
					}
					reqs := []Request{login.rig.request(t, occupant, tags)}
					if occupant == clickHouseOccupant {
						reqs = append(reqs, login.rig.clickHouseToken(tags...))
					}
					for _, req := range reqs {
						_, user, refused := login.rig.answered(t, req)
						if refused != nil {
							byStep := login.notAtAStep && tag != "" && refused.Label == labelPathTryAgain
							bucketsUnreleased := refused.Label == labelBucketsUnreleased && occupant.Kind == natsgrant.KindBuckets && login.phase != natsgrant.OperatorPhaseReleased
							if i < placed && !byStep && refused.Label != labelOperatorNotHeld && refused.Label != labelConnectionCutHeld && !bucketsUnreleased {
								t.Errorf("the test cannot get the rights of the login %s/%s, %s: %s", occupant.Kind, occupant.User, login.name, refused.Reason)
							}
							continue
						}
						judged++
						got := natsgrant.FanoutCallsOf(natsgrant.Permissions{Publish: user.Pub.Allow, PublishDeny: user.Pub.Deny})
						kept := keptFanoutCalls(t, layout, occupant, login.phase)
						more := slices.DeleteFunc(slices.Clone(got), func(call natsgrant.FanoutCall) bool { return slices.Contains(kept, call) })
						if len(more) > 0 {
							t.Errorf("the login %s/%s, %s, reaches what fan-out keeps by %d calls, the first %s", occupant.Kind, occupant.User, login.name, len(more), more[0].Subject)
						}
						if len(got)-len(more) != len(kept) {
							t.Errorf("the login %s/%s, %s, has %d of the %d calls that it keeps", occupant.Kind, occupant.User, login.name, len(got)-len(more), len(kept))
						}
					}
				}
				if i < placed && judged == before {
					t.Errorf("the test judges no login of %s/%s", occupant.Kind, occupant.User)
				}
			}
			require.NotZero(t, judged, "the test judges no login")
			t.Logf("%s: %d logins of %d placements and %d other users of a kind", step, judged, placed, len(occupants)-placed)
		})
	}
}

func TestFanoutSigninAnswerSize(t *testing.T) {
	t.Parallel()
	edge := newSizeRig(t, noHub, testnats.NewCalloutKeys(t), config.NATSServiceKind(largestSubject.kind))
	longest := edge.longestAccepted(t)
	for projects := 1; projects <= longest; projects++ {
		t.Logf("%d projects of %d bytes and %d machine ids: the longest answer is %d bytes", projects, len(longestProjectKeys(1)[0]), listedMachines, edge.sent(t, edge.listing(t, projects), largestSubject))
	}
	fanout := newSizeRig(t, noHub, testnats.NewCalloutKeys(t), config.NATSFanout, config.NATSFanoutAnswer)
	settings := fanout.listing(t, longest)
	for _, step := range []natslayout.Step{natslayout.StepNone, natslayout.StepFirstHold, natslayout.StepContainment} {
		for _, kind := range []config.NATSServiceKind{config.NATSFanout, config.NATSFanoutAnswer} {
			bytes := fanout.sent(t, settings, answerSubject{kind: string(kind), step: step})
			t.Logf("%s at step %q, %d projects: %d bytes", kind, step, longest, bytes)
			require.LessOrEqual(t, bytes, answerLimit)
		}
	}
}
