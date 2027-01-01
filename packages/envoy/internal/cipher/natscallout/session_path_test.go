//go:build unix

package natscallout

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/accesscount"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/hold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natshold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionlist"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionpath"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/login/people/rights"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

type pathsFunc = func(context.Context, sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error)

func pathAnswer(admission sessionpath.Admission, refused *sessionpath.Refused, err error) pathsFunc {
	return func(context.Context, sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
		return admission, refused, err
	}
}

func onPath(path sessionpath.Path) pathsFunc {
	return pathAnswer(sessionpath.Admission{Path: path, Link: linkOf("a-link")}, nil, nil)
}

type nativeGrantFunc = func(session, contextID string) (natsgrant.Permissions, error)

func heartbeatSubjects(t testing.TB, s *session) (heartbeat, answer string) {
	t.Helper()
	own := ".session." + s.id + "." + roleContextID(t, s)
	return "envoy.catchup.v1.heartbeat" + own, "_INBOX_envoy" + own + ".catchup.1"
}

func requirePathRefusal(t *testing.T, err error, session, label string) *Refusal {
	t.Helper()
	var refused *Refusal
	require.ErrorAs(t, err, &refused, "the session was admitted")
	require.Equal(t, label, refused.Label)
	require.Equal(t, session, refused.Session, "the refusal does not name its session for the log")
	require.NotContains(t, refused.Reason, session)
	require.NotContains(t, refused.Reason, "@", "the refusal's reason names a person")
	return refused
}

func TestASessionOffNativeHasTodaysRights(t *testing.T) {
	t.Parallel()
	today := natsgrant.Permissions{
		Publish:   []string{"_INBOX.*.ses_a.>", "agentstream.ses_a.frames", "envoy.acp.ses_a.up.*"},
		Subscribe: []string{"notifications.envoy.deliver.ses_a", "agentstream.ses_a.control", "envoy.acp.ses_a.open", "envoy.acp.ses_a.down.*"},
	}
	for name, paths := range map[string]pathsFunc{"no stored paths": nil, "stored on legacy": onPath(sessionpath.Legacy)} {
		t.Run(name, func(t *testing.T) {
			a := newSession(t, "ses_a", 15*time.Minute)
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(a), Paths: paths, NativeGrant: natsgrant.NativeSession}, nil, a.request(t, "nonce"))
			require.NoError(t, err)
			require.Equal(t, joined(today, roleSends(t, a)), decision.Grant)
		})
	}
}

func TestASessionOnNativeHasTheNativeGrantAlone(t *testing.T) {
	t.Parallel()
	contexts := map[string]string{}
	for _, word := range []string{"", native.TokenMemberLimited, native.TokenMemberFull} {
		t.Run("member-"+word, func(t *testing.T) {
			a := newSession(t, "ses_a", 15*time.Minute).saysMember(t, word)
			requireTheNativeGrantAlone(t, a)
			require.NotContains(t, contexts, roleContextID(t, a), "two words give one context, so this row shows nothing of the word")
			contexts[roleContextID(t, a)] = word
		})
	}
}

func requireTheNativeGrantAlone(t *testing.T, a *session) {
	t.Helper()
	decision, err := Decide(t.Context(), Deps{Introspect: introspector(a), Paths: onPath(sessionpath.Native), NativeGrant: natsgrant.NativeSession,
		Lists: listAnswer("a-list", nil, nil), Member: memberAnswer(rights.MemberFull, nil)}, nil, a.request(t, "nonce"))
	require.NoError(t, err)
	want, err := natsgrant.NativeSession("ses_a", roleContextID(t, a))
	require.NoError(t, err)
	require.Equal(t, want, decision.Grant)
	heartbeat, _ := heartbeatSubjects(t, a)
	require.Contains(t, decision.Grant.Publish, heartbeat)
	require.NotContains(t, decision.Grant.Subscribe, "notifications.envoy.deliver.ses_a")
	require.Equal(t, "session/ses_a", decision.Name)
}

func TestASessionOnNativeIsAnsweredNoStreamCallWhileStreamsAreOperatorMade(t *testing.T) {
	t.Parallel()
	const create = "$JS.API.STREAM.CREATE.KV_example"
	withCreate := func(session, contextID string) (natsgrant.Permissions, error) {
		grant, err := natsgrant.NativeSession(session, contextID)
		grant.Publish = append(grant.Publish, create)
		return grant, err
	}
	for _, operatorMade := range []bool{false, true} {
		t.Run(fmt.Sprint(operatorMade), func(t *testing.T) {
			t.Parallel()
			a := newSession(t, "ses_a", 15*time.Minute)
			own, err := natsgrant.NativeSession("ses_a", roleContextID(t, a))
			require.NoError(t, err)
			want := own.Publish
			if !operatorMade {
				want = append(want, create)
			}
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(a), Paths: onPath(sessionpath.Native), NativeGrant: withCreate, Lists: listAnswer("a-list", nil, nil), StreamsOperatorMade: operatorMade}, nil, a.request(t, "nonce"))
			require.NoError(t, err)
			require.Equal(t, want, decision.Grant.Publish)
		})
	}
}

func TestASessionsPathIsAskedByWhatItsTokenSays(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		edit func(answer *oauthwire.Introspection)
		want sessionpath.Login
	}{
		{"a person's token that names its path", func(answer *oauthwire.Introspection) {
			answer.Path = oauthwire.SessionPath{Path: "native", Programs: []string{"legacy", "native"}}
		}, sessionpath.Login{
			Session: "ses_A", Holder: "person:person@example.com", Told: sessionpath.Told{Path: "native"}, Programs: []sessionpath.Path{"legacy", "native"},
		}},
		{"a token that names a problem", func(answer *oauthwire.Introspection) {
			answer.Path = oauthwire.SessionPath{Path: "native", Problem: "program_too_old", Programs: []string{"legacy"}}
		}, sessionpath.Login{
			Session: "ses_A", Holder: "person:person@example.com", Told: sessionpath.Told{Path: "native", Problem: "program_too_old"}, Programs: []sessionpath.Path{"legacy"},
		}},
		{"a service's token without a path", func(answer *oauthwire.Introspection) {
			answer.Person, answer.Service = "", "example-fleet"
		}, sessionpath.Login{Session: "ses_A", Holder: "service:example-fleet"}},
		{"the token of an actor", func(answer *oauthwire.Introspection) {
			answer.ActorUID, answer.Path = "actor-uid-1", oauthwire.SessionPath{Path: "native", Problem: "not_moved"}
		}, sessionpath.Login{
			Session: "ses_A", Holder: "person:person@example.com", Told: sessionpath.Told{Path: "native", Problem: "not_moved"}, Actor: true,
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newSession(t, "ses_A", 15*time.Minute)
			row.edit(&s.answer)
			var asked []sessionpath.Login
			_, err := Decide(t.Context(), Deps{Introspect: introspector(s),
				Paths: func(_ context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					asked = append(asked, login)
					return sessionpath.Admission{Path: sessionpath.Legacy}, nil, nil
				}}, nil, s.request(t, "nonce"))
			require.NoError(t, err)
			require.Equal(t, []sessionpath.Login{row.want}, asked)
		})
	}
}

func TestASessionIsRefusedUnlessItsPathIsKnown(t *testing.T) {
	t.Parallel()
	unread := errors.New("connect: connection refused")
	noRights := errors.New("no rights")
	for _, row := range []struct {
		name   string
		paths  pathsFunc
		native nativeGrantFunc
		label  string
		cause  error
	}{
		{"a token that was told another path", pathAnswer(sessionpath.Admission{}, &sessionpath.Refused{Code: "get_new_token"}, nil), natsgrant.NativeSession, labelPathGetNewToken, nil},
		{"an actor that was not moved", pathAnswer(sessionpath.Admission{}, &sessionpath.Refused{Code: "not_moved"}, nil), natsgrant.NativeSession, labelPathNotMoved, nil},
		{"a restore that is not finished", pathAnswer(sessionpath.Admission{}, &sessionpath.Refused{Code: "try_again"}, nil), natsgrant.NativeSession, labelPathTryAgain, nil},
		{"a refusal of another word", pathAnswer(sessionpath.Admission{}, &sessionpath.Refused{Code: "of-a-later-release"}, nil), natsgrant.NativeSession, labelPathTryAgain, nil},
		{"a path that cannot be read", pathAnswer(sessionpath.Admission{}, nil, unread), natsgrant.NativeSession, labelPathTryAgain, unread},
		{"an unknown stored word", onPath("of-a-later-release"), natsgrant.NativeSession, labelPathTryAgain, nil},
		{"an unknown stored word and a program that cannot run it",
			pathAnswer(sessionpath.Admission{Path: "of-a-later-release", TwoSubscribes: true}, nil, nil), natsgrant.NativeSession, labelPathTryAgain, nil},
		{"no stored word", onPath(""), natsgrant.NativeSession, labelPathTryAgain, nil},
		{"native with no rights for it", onPath(sessionpath.Native), nil, labelPathTryAgain, nil},
		{"native whose rights fail", onPath(sessionpath.Native), func(string, string) (natsgrant.Permissions, error) { return natsgrant.Permissions{}, noRights }, labelPathTryAgain, noRights},
	} {
		t.Run(row.name, func(t *testing.T) {
			a := newSession(t, "ses_a", 15*time.Minute)
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(a), Paths: row.paths, NativeGrant: row.native, Lists: listAnswer("a-list", nil, nil)}, nil, a.request(t, "nonce"))
			refused := requirePathRefusal(t, err, "ses_a", row.label)
			require.Equal(t, Decision{}, decision)
			if row.cause != nil {
				require.ErrorIs(t, refused.Cause, row.cause)
			}
		})
	}
}

func TestAnUnreadableAuthorityRefusesASessionOnNativeAlone(t *testing.T) {
	t.Parallel()
	const readable = `{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0,"on_behalf_of":"person:alex@example.com"}`
	today, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	twoSubscribes := today
	twoSubscribes.Subscribe = []string{"notifications.envoy.deliver.ses_a", "agentstream.ses_a.control"}
	twoSubscribes.PublishDeny = []string{">"}
	for _, row := range []struct{ name, authority, cause string }{
		{"absent", "", "the broker's answer names no authority of the token"},
		{"null", "null", "native: token answer: not a JSON object"},
		{"cut-short", readable[:len(readable)-1], "unexpected end of JSON input"},
		{"unknown-member", `{"later":1,` + readable[1:], "native: token answer: unknown field later"},
		{"doubled-member", `{"scope":"person",` + readable[1:], "native: token answer: field scope stands twice"},
		{"no-binding-generation", strings.Replace(readable, `"binding_generation":0,`, "", 1), "native: token answer: missing field binding_generation"},
		{"on-behalf-of-with-a-space", strings.Replace(readable, "alex@", "alex ", 1), "native: token answer: on_behalf_of is not 1 to 512 bytes of visible ASCII"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := newSession(t, "ses_a", 15*time.Minute)
			a.answer.Authority = []byte(row.authority)
			var asked []string
			decide := func(admission sessionpath.Admission) (Decision, error) {
				return Decide(t.Context(), Deps{Introspect: introspector(a), Paths: pathAnswer(admission, nil, nil),
					NativeGrant: func(session, contextID string) (natsgrant.Permissions, error) {
						asked = append(asked, contextID)
						return natsgrant.NativeSession(session, contextID)
					}}, nil, a.request(t, "nonce"))
			}

			decision, err := decide(sessionpath.Admission{Path: sessionpath.Native})
			refused := requirePathRefusal(t, err, "ses_a", labelPathTryAgain)
			require.Empty(t, asked, "rights were asked for under a context that the token does not name")
			require.Equal(t, Decision{}, decision)
			require.ErrorContains(t, refused.Cause, row.cause)
			require.NotContains(t, refused.Cause.Error(), "alex")

			decision, err = decide(sessionpath.Admission{Path: sessionpath.Native, TwoSubscribes: true})
			require.NoError(t, err, "a program too old for native")
			require.Equal(t, twoSubscribes, decision.Grant)
			require.NoError(t, decision.UnreadAuthority, "the program's rights do not come from the authority")

			decision, err = decide(sessionpath.Admission{Path: sessionpath.Legacy})
			require.NoError(t, err, "a session on legacy")
			require.Equal(t, today, decision.Grant)
			if row.authority == "" {
				require.NoError(t, decision.UnreadAuthority)
			} else {
				require.ErrorContains(t, decision.UnreadAuthority, row.cause)
			}
		})
	}
}

func TestTheRefusalsOfAPathDifferInWhatTheySay(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	for _, code := range []string{sessionpath.RefusedGetNewToken, sessionpath.RefusedNotMoved, sessionpath.RefusedTryAgain} {
		a := newSession(t, "ses_a", 15*time.Minute)
		_, err := Decide(t.Context(), Deps{Introspect: introspector(a), Paths: pathAnswer(sessionpath.Admission{}, &sessionpath.Refused{Code: code}, nil)}, nil, a.request(t, "nonce"))
		require.Error(t, err)
		require.NotContains(t, seen, err.Error(), "two refusals give the hub's log one reason")
		seen[err.Error()] = code
	}
}

func TestAPathIsAskedOnlyForASessionThatNothingElseRefuses(t *testing.T) {
	t.Parallel()
	signer := newHoldSigner(t)
	released := rowOf(signer.reading(t, 1, natsgrant.OperatorPhaseReleased, "h-1"))
	good := newSession(t, "ses_good", 15*time.Minute)
	dead := newSession(t, "ses_dead", 15*time.Minute)
	dead.answer.Active = false
	held := newSession(t, "ses_held", 15*time.Minute)
	held.answer.Held = true
	stale := newSession(t, "ses_stale", 15*time.Minute)
	stale.answer.ValidFor = new(int64(0))
	other := *good
	other.key = held.key
	for _, row := range []struct {
		name  string
		by    *session
		hold  holdAnswer
		asked []string
		label string
	}{
		{"an admitted session", good, released, []string{"hold", "path"}, ""},
		{"a session that the writer hold refuses", good, holdAnswer{}, []string{"hold"}, labelHoldUnknown},
		{"a token that is not live", dead, released, nil, labelTokenNotLive},
		{"a proof of another key", &other, released, nil, labelKeyMismatch},
		{"a person whom Dispatch holds", held, released, nil, labelMembershipHeld},
		{"an answer that holds no time", stale, released, nil, labelTokenNotLive},
	} {
		t.Run(row.name, func(t *testing.T) {
			var asked []string
			view := NewHoldView(func(context.Context) (natshold.Reading, bool, error) {
				asked = append(asked, "hold")
				return row.hold.reading, row.hold.found, row.hold.err
			}, signer.HoldKeys, nil, nil)
			_, err := Decide(t.Context(), Deps{Introspect: introspector(good, dead, held, stale), Hold: view,
				Paths: func(context.Context, sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					asked = append(asked, "path")
					return sessionpath.Admission{Path: sessionpath.Legacy}, nil, nil
				}}, nil, row.by.request(t, "nonce"))
			require.Equal(t, row.asked, asked)
			if row.label == "" {
				require.NoError(t, err)
				return
			}
			var refused *Refusal
			require.ErrorAs(t, err, &refused)
			require.Equal(t, row.label, refused.Label)
		})
	}
}

func TestASessionsAnswerIsHeldToItsDeadlineAfterItsPathAndList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		path, list       time.Duration
		stored, admitted bool
	}{
		{"both read a nanosecond before the deadline", time.Millisecond, 999*time.Millisecond - time.Nanosecond, true, true},
		{"a path read at the deadline", time.Second, 0, false, false},
		{"a list stored at the deadline", time.Millisecond, 999 * time.Millisecond, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newSession(t, "ses_read", 15*time.Minute)
			s.answer.ValidFor = new(int64(1))
			clk := clocktest.New(time.Now())
			stored := false
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(s), Clock: clk, NativeGrant: natsgrant.NativeSession,
				Paths: func(context.Context, sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					clk.Advance(row.path)
					return sessionpath.Admission{Path: sessionpath.Native}, nil, nil
				},
				Lists: func(context.Context, string, sessionlist.List, time.Duration) (string, []string, error) {
					stored = true
					clk.Advance(row.list)
					return "a-list", nil, nil
				}}, nil, s.request(t, "nonce"))
			require.Equal(t, row.stored, stored, "a list was stored")
			if row.admitted {
				require.NoError(t, err)
				require.Equal(t, "session/ses_read", decision.Name)
				return
			}
			var refused *Refusal
			require.ErrorAs(t, err, &refused)
			require.Equal(t, labelBrokerUnreachable, refused.Label)
		})
	}
}

func hangingDispatch(t *testing.T, asked chan<- struct{}) string {
	t.Helper()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	return server.URL
}

type notHeldKeeper struct {
	projectaccess.Keeper
	asOf time.Time
}

func (notHeldKeeper) AccessCounts(context.Context, []accesscount.Name) (accesscount.Counts, error) {
	return accesscount.Counts{}, nil
}

func (k notHeldKeeper) PersonStanding(context.Context, string) (store.Standing, bool, error) {
	return store.Standing{AsOf: k.asOf}, true, nil
}

func TestTheQuestionToDispatchLeavesTimeForTheHoldRowThePathAndTheList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, slow string }{
		{"a path and a list that are read at the end of their limits", ""},
		{"a path that is not read within its limit", "path"},
		{"a list that is not stored within its limit", "list"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			fake := clocktest.New(start)
			dispatchAsked := make(chan struct{}, 1)
			access := projectaccess.New(hangingDispatch(t, dispatchAsked), projectaccesstest.StaticAccount("token"), nil)
			access.Keep(notHeldKeeper{asOf: start.Add(-time.Minute)}, nil, nil)
			gate := hold.New(hold.Config{Access: access, Clock: fake})
			s := newSession(t, "ses_a", 15*time.Minute)
			base := introspector(s)
			signer := newHoldSigner(t)
			released := signer.reading(t, 1, natsgrant.OperatorPhaseReleased, "h-1")
			rowAsked, pathAsked, answerPath := make(chan struct{}), make(chan struct{}), make(chan struct{})
			listAsked, answerList := make(chan struct{}), make(chan struct{})
			deps := Deps{
				Clock: fake, NativeGrant: natsgrant.NativeSession,
				Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
					answer, err := base(ctx, token)
					if err != nil {
						return answer, err
					}
					return oauth.HoldAnswer(answer, gate.Decide(ctx, answer.Person))
				},
				Hold: NewHoldView(func(ctx context.Context) (natshold.Reading, bool, error) {
					ctx, cancel := fake.WithTimeout(ctx, natshold.ReadDeadline-time.Nanosecond)
					defer cancel()
					close(rowAsked)
					<-ctx.Done()
					return released, true, nil
				}, signer.HoldKeys, nil, nil),
				Paths: func(ctx context.Context, _ sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					close(pathAsked)
					select {
					case <-ctx.Done():
						return sessionpath.Admission{}, nil, ctx.Err()
					case <-answerPath:
						return sessionpath.Admission{Path: sessionpath.Native}, nil, nil
					}
				},
				Lists: func(ctx context.Context, _ string, _ sessionlist.List, _ time.Duration) (string, []string, error) {
					close(listAsked)
					select {
					case <-ctx.Done():
						return "", nil, ctx.Err()
					case <-answerList:
						return "a-list", nil, nil
					}
				},
			}
			ctx, cancel := holdDecisionClock{fake}.WithDeadline(t.Context(), start.Add(1500*time.Millisecond))
			t.Cleanup(cancel)
			req := s.request(t, "nonce")
			result := make(chan error, 1)
			go func() {
				_, err := Decide(ctx, deps, nil, req)
				result <- err
			}()

			testwait.Receive(t, "Dispatch to be asked whether it holds the person", dispatchAsked)
			fake.AwaitArmedAt(t, "the end of the question to Dispatch", start.Add(600*time.Millisecond))
			fake.Advance(600 * time.Millisecond)
			testwait.Receive(t, "the hold's row to be read", rowAsked)
			fake.Advance(500*time.Millisecond - time.Nanosecond)
			testwait.Receive(t, "the session's path to be asked", pathAsked)
			for _, read := range []struct {
				name   string
				answer chan struct{}
			}{{"path", answerPath}, {"list", answerList}} {
				if read.name == "list" {
					testwait.Receive(t, "the session's list to be stored", listAsked)
				}
				if row.slow == read.name {
					fake.Advance(200 * time.Millisecond)
					refused := requirePathRefusal(t, testwait.Receive(t, "the decision", result), "ses_a", labelPathTryAgain)
					require.ErrorIs(t, refused.Cause, context.DeadlineExceeded)
					require.NoError(t, ctx.Err(), "the question about the %s ended with the decision's budget and not at its own limit", read.name)
					return
				}
				fake.Advance(200*time.Millisecond - time.Nanosecond)
				close(read.answer)
			}
			require.NoError(t, testwait.Receive(t, "the decision", result))
		})
	}
}

func awaitRefusedSubject(t *testing.T, errs <-chan error, operation, subject string) {
	t.Helper()
	want := `Permissions Violation for ` + operation + ` to "` + subject + `"`
	for {
		if err := testwait.Receive(t, "the hub's "+want, errs); strings.Contains(err.Error(), want) {
			return
		}
	}
}

func TestAProgramTooOldForItsSessionsPathGetsTwoSubscribesAlone(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	watcherSeed, watcherKey := testnats.User(t)
	wire := newAuthWire(t, keys)
	url := testnats.StartWithCallout(t, keys, wire.static, testnats.StaticUser{
		NKey: watcherKey, Publish: []string{"notifications.>", "agentstream.>"}, Subscribe: []string{"_INBOX.>", "notifications.>", "agentstream.>"},
	})
	wire.listen(t, url)
	old := newSession(t, "ses_old", 15*time.Minute)
	startService(t, url, keys, Deps{Introspect: introspector(old), NativeGrant: natsgrant.NativeSession,
		Paths: pathAnswer(sessionpath.Admission{Path: sessionpath.Native, Link: linkOf("ses_old"), TwoSubscribes: true}, nil, nil)}, Decide)

	errs := make(chan error, 16)
	nc, err := connectSession(t, url, old, errs)
	require.NoError(t, err, "the hub refused the program")
	subscribes := []string{"notifications.envoy.deliver.ses_old", "agentstream.ses_old.control"}
	user := wire.admitted(t, nc)
	require.ElementsMatch(t, subscribes, []string(user.Sub.Allow))
	watcher, err := testnats.ConnectSeed(t, url, watcherSeed)
	require.NoError(t, err)
	defer watcher.Close()

	for _, subject := range subscribes {
		own, err := nc.SubscribeSync(subject)
		require.NoError(t, err)
		require.NoError(t, nc.FlushWithContext(testnats.Context(t)))
		require.NoError(t, watcher.Publish(subject, []byte("for "+subject)))
		require.NoError(t, watcher.FlushWithContext(testnats.Context(t)))
		msg, err := own.NextMsgWithContext(testwait.Context(t))
		require.NoError(t, err, "the program heard nothing on %s", subject)
		require.Equal(t, "for "+subject, string(msg.Data))
	}
	heard, err := watcher.SubscribeSync("_INBOX.>")
	require.NoError(t, err)
	frames, err := watcher.SubscribeSync("agentstream.ses_old.frames")
	require.NoError(t, err)
	require.NoError(t, watcher.FlushWithContext(testnats.Context(t)))
	heartbeat, heartbeatAnswer := heartbeatSubjects(t, old)
	for _, subject := range []string{"notifications.envoy.deliver.ses_other", "agentstream.ses_old.frames", heartbeatAnswer, "_INBOX.x.ses_old.1", "notifications.>"} {
		_, err := nc.SubscribeSync(subject)
		require.NoError(t, err)
		awaitRefusedSubject(t, errs, "Subscription", subject)
	}
	for _, subject := range []string{"_INBOX.x.ses_old.1", "agentstream.ses_old.frames", "agentstream.ses_old.control", "notifications.envoy.deliver.ses_old", heartbeat} {
		require.NoError(t, nc.Publish(subject, []byte("from the program")))
		awaitRefusedSubject(t, errs, "Publish", subject)
	}
	require.NoError(t, watcher.FlushWithContext(testnats.Context(t)))
	for _, subscription := range []*nats.Subscription{heard, frames} {
		pending, _, err := subscription.Pending()
		require.NoError(t, err)
		require.Zero(t, pending, "a publish of the program reached %s", subscription.Subject)
	}
}

func TestAProgramTooOldForItsSessionsPathGetsNothingOfWiderRights(t *testing.T) {
	t.Parallel()
	wider, err := natsgrant.Session("ses_old")
	require.NoError(t, err)
	wider.Subscribe = append(wider.Subscribe, "notifications.role.example.>")
	grant, err := pathGrant(Deps{NativeGrant: natsgrant.NativeSession}, answerDeadline{answer: oauthwire.Introspection{Session: "ses_old"}},
		sessionpath.Admission{Path: sessionpath.Native, TwoSubscribes: true}, "", wider)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"notifications.envoy.deliver.ses_old", "agentstream.ses_old.control"}, grant.Subscribe)
	require.Equal(t, []string{">"}, grant.PublishDeny)
}

func TestAnActorIsRefusedUntilItIsMovedAndThenAdmittedWithTheSameToken(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	require.True(t, err == nil, "the test database's URL does not parse")
	paths := sessionpath.Store{Pool: openPool(t, dsn), Schema: parsed.Query().Get("search_path")}
	offered := sessionpath.Rules{Offer: sessionpath.Offered}

	actor := newSession(t, "ses_actor", 15*time.Minute)
	actor.answer.ActorUID = "actor-uid-1"
	holder := sessionpath.HolderOf(actor.answer.Person, actor.answer.Service)
	_, refused, err := paths.Admit(t.Context(), sessionpath.Rules{}, sessionpath.Login{Session: "ses_actor", Holder: holder, Actor: true})
	require.NoError(t, err)
	require.Nil(t, refused, "the actor's connection before the stack offers native")
	told, err := paths.Tell(t.Context(), offered, sessionpath.TokenRequest{Session: "ses_actor", Holder: holder, Actor: true})
	require.NoError(t, err)
	actor.answer.Path = oauthwire.SessionPath{Path: string(told.Path), Problem: string(told.Problem)}

	keys := testnats.NewCalloutKeys(t)
	hub := testnats.StartWithCallout(t, keys)
	registry := metrics.New()
	startService(t, hub, keys, Deps{Introspect: introspector(actor), NativeGrant: natsgrant.NativeSession, Metrics: NewMetrics(registry), Lists: listAnswer("a-list", nil, nil),
		Paths: func(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
			return paths.Admit(ctx, offered, login)
		}}, Decide)

	_, err = connectSession(t, hub, actor, nil)
	require.ErrorIs(t, err, nats.ErrAuthorization, "the hub admitted an actor that was not moved")
	testwait.Eventually(t, "the refusal to be counted by its reason", func() bool { return refusedFor(t, registry, "path_not_moved") == 1 })
	state, err := paths.Read(t.Context(), "ses_actor")
	require.NoError(t, err)
	_, change, err := paths.Change(t.Context(), offered, sessionpath.ChangeRequest{Session: "ses_actor", Transfer: strings.Repeat("a", 32),
		From: string(sessionpath.Legacy), To: string(sessionpath.Native), After: state.Link, By: "example-operator", Operator: true})
	require.NoError(t, err)
	require.Nil(t, change, "the operator's move")
	errs := make(chan error, 4)
	nc, err := connectSession(t, hub, actor, errs)
	require.NoError(t, err, "the hub refused the moved actor's token")
	heartbeat, heartbeatAnswer := heartbeatSubjects(t, actor)
	_, err = nc.SubscribeSync(heartbeatAnswer)
	require.NoError(t, err)
	require.NoError(t, nc.Publish(heartbeat, nil))
	_, err = nc.SubscribeSync("notifications.envoy.deliver.ses_actor")
	require.NoError(t, err)
	require.ErrorContains(t, testwait.Receive(t, "the hub's first refusal of the moved actor", errs),
		`Permissions Violation for Subscription to "notifications.envoy.deliver.ses_actor"`)
}
