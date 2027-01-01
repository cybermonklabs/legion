//go:build unix

package natscallout

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/accesscount"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionlist"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionpath"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/login/people/rights"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func (s *session) saysMember(t testing.TB, word string) *session {
	t.Helper()
	stated, err := native.DecodeTokenAnswer(s.answer.Authority)
	require.NoError(t, err)
	stated.Member = word
	s.authorize(t, stated)
	return s
}

func memberAnswer(member rights.Member, err error) sessionpath.MemberOf {
	return func(context.Context, string) (rights.Member, error) { return member, err }
}

func TestAPersonWhoBecomesLimitedIsLimitedAtTheNextSignIn(t *testing.T) {
	t.Parallel()
	older := newSession(t, "ses_a", 15*time.Minute).saysMember(t, native.TokenMemberFull)
	newer := newSession(t, "ses_a", 15*time.Minute).saysMember(t, native.TokenMemberLimited)
	newer.token = "the-next-access-token-of-ses_a"
	var limited atomic.Bool
	keys := testnats.NewCalloutKeys(t)
	hub := testnats.StartWithCallout(t, keys)
	registry := metrics.New()
	startService(t, hub, keys, Deps{Introspect: introspector(older, newer), Metrics: NewMetrics(registry),
		Member: func(context.Context, string) (rights.Member, error) {
			if limited.Load() {
				return rights.MemberLimited, nil
			}
			return rights.MemberFull, nil
		}}, Decide)

	_, err := connectSession(t, hub, older, nil)
	require.NoError(t, err, "the hub refused a full member's token")
	limited.Store(true)
	_, err = connectSession(t, hub, older, nil)
	require.ErrorIs(t, err, nats.ErrAuthorization, "the hub admitted a limited person with a token that says full")
	testwait.Eventually(t, "the refusal to be counted by its reason", func() bool { return refusedFor(t, registry, "member_limited") == 1 })

	errs := make(chan error, 4)
	nc, err := connectSession(t, hub, newer, errs)
	require.NoError(t, err, "the hub refused the next token, which says limited")
	own, _ := roleSubjects(t, newer)
	require.NoError(t, nc.Publish(own, nil))
	require.NoError(t, nc.FlushWithContext(testnats.Context(t)))
	require.NoError(t, nc.LastError(), "the session may not call with the rights that it has now")
	asFull, _ := roleSubjects(t, older)
	require.NoError(t, nc.Publish(asFull, nil))
	awaitRefusedSubject(t, errs, "Publish", asFull)
}

func TestEachWordMeetsEachKind(t *testing.T) {
	t.Parallel()
	person := func(t testing.TB) *session { return newSession(t, "ses_a", 15*time.Minute) }
	program := func(t testing.TB) *session { return newJobSession(t, "ses_a", 15*time.Minute, "named", "INFRA") }
	asked := []string{"person@example.com"}
	for _, row := range []struct {
		name  string
		by    func(testing.TB) *session
		word  string
		kind  rights.Member
		asked []string
		label string
	}{
		{"full and a full member", person, native.TokenMemberFull, rights.MemberFull, asked, ""},
		{"full and a limited member", person, native.TokenMemberFull, rights.MemberLimited, asked, labelMemberLimited},
		{"limited and a full member", person, native.TokenMemberLimited, rights.MemberFull, nil, ""},
		{"limited and a limited member", person, native.TokenMemberLimited, rights.MemberLimited, nil, ""},
		{"no word and a full member", person, "", rights.MemberFull, nil, ""},
		{"no word and a limited member", person, "", rights.MemberLimited, nil, ""},
		{"full and a program", program, native.TokenMemberFull, rights.MemberLimited, nil, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := row.by(t).saysMember(t, row.word)
			var questions []string
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(s),
				Member: func(_ context.Context, about string) (rights.Member, error) {
					questions = append(questions, about)
					return row.kind, nil
				}}, nil, s.request(t, "nonce"))
			require.Equal(t, row.asked, questions, "the questions for the kind of a person")
			if row.label != "" {
				_ = requirePathRefusal(t, err, "ses_a", row.label)
				require.Equal(t, Decision{}, decision)
				return
			}
			require.NoError(t, err)
			require.Equal(t, sessionAnswer(t, s), decision.Grant)
		})
	}
}

type limitedKeeper struct{ notHeldKeeper }

func (limitedKeeper) KeptMemberKind(context.Context, string) (store.MemberKind, bool, error) {
	return store.MemberKind{Kind: projectaccess.MemberRestricted, AsOf: time.Now()}, true, nil
}

type countsKeeper struct {
	notHeldKeeper
	reads atomic.Int64
}

func (k *countsKeeper) AccessCounts(context.Context, []accesscount.Name) (accesscount.Counts, error) {
	k.reads.Add(1)
	return accesscount.Counts{}, nil
}

func (k *countsKeeper) KeepPersonAnswer(context.Context, string, string, *bool, time.Time, *time.Time, int64) error {
	return nil
}

func TestASignInWhosePersonsKindIsInMemoryReadsNoCount(t *testing.T) {
	t.Parallel()
	const person = "person@example.com"
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{person: projectaccess.MemberFull})
	keeper, client := &countsKeeper{}, projectaccess.New(dispatch.URL, dispatch.Account, nil)
	client.Keep(keeper, nil, nil)
	member := projectaccess.Members(client, nil)
	s := newSession(t, "ses_a", 15*time.Minute).saysMember(t, native.TokenMemberFull)
	for _, want := range []int64{1, 1} {
		_, err := Decide(t.Context(), Deps{Introspect: introspector(s), Member: member}, nil, s.request(t, "nonce"))
		require.NoError(t, err)
		require.Equal(t, want, keeper.reads.Load(), "the reads of the counts, which only the question to Dispatch needs")
	}
}

func TestAnUnreadKindIsTriedAgain(t *testing.T) {
	t.Parallel()
	unanswered := errors.New("Dispatch did not answer")
	away := httptest.NewServer(http.NotFoundHandler())
	away.Close()
	for _, row := range []struct {
		name   string
		member sessionpath.MemberOf
		cause  error
	}{
		{"no answer", memberAnswer(rights.MemberUnknown, unanswered), unanswered},
		{"an error beside a kind", memberAnswer(rights.MemberFull, unanswered), unanswered},
		{"a kind that this release does not know", func(_ context.Context, person string) (rights.Member, error) {
			return projectaccess.ClassifyMember("of-a-later-release", person, nil)
		}, projectaccess.ErrUnknownMemberKind},
		{"no kind and no error", memberAnswer(rights.MemberUnknown, nil), nil},
		{"a person last limited while Dispatch does not answer", projectaccess.Members(keptBy(limitedKeeper{}, away.URL), nil), projectaccess.ErrKeptLimited},
		{"nobody to ask", nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newSession(t, "ses_a", 15*time.Minute).saysMember(t, native.TokenMemberFull)
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(s), Member: row.member, NativeGrant: natsgrant.NativeSession,
				Paths: func(context.Context, sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					t.Error("the sign-in asked for its path, which stores one")
					return sessionpath.Admission{Path: sessionpath.Native}, nil, nil
				},
				Lists: func(context.Context, string, sessionlist.List, time.Duration) (string, []string, error) {
					t.Error("the sign-in stored its list of projects")
					return "a-list", nil, nil
				}}, nil, s.request(t, "nonce"))
			refused := requirePathRefusal(t, err, "ses_a", labelPathTryAgain)
			require.Equal(t, Decision{}, decision)
			if row.cause != nil {
				require.ErrorIs(t, refused.Cause, row.cause)
			}
		})
	}
}

func TestASignInWithoutDispatchGoesByTheAddress(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		domains []string
		label   string
	}{
		{"the domain of the person", []string{"example.com"}, ""},
		{"another domain", []string{"example.net"}, labelMemberLimited},
		{"no domain", nil, labelPathTryAgain},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newSession(t, "ses_a", 15*time.Minute).saysMember(t, native.TokenMemberFull)
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(s), Member: projectaccess.Members(nil, row.domains)}, nil, s.request(t, "nonce"))
			if row.label != "" {
				_ = requirePathRefusal(t, err, "ses_a", row.label)
				require.Equal(t, Decision{}, decision)
				return
			}
			require.NoError(t, err)
			require.Equal(t, sessionAnswer(t, s), decision.Grant)
		})
	}
}

func TestASessionsAnswerIsHeldToItsDeadlineAfterItsKind(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		took     time.Duration
		admitted bool
	}{
		{"a kind told a nanosecond before the deadline", time.Second - time.Nanosecond, true},
		{"a kind told at the deadline", time.Second, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newSession(t, "ses_a", 15*time.Minute).saysMember(t, native.TokenMemberFull)
			s.answer.ValidFor = new(int64(1))
			clk := clocktest.New(time.Now())
			asked := false
			_, err := Decide(t.Context(), Deps{Introspect: introspector(s), Clock: clk,
				Member: func(context.Context, string) (rights.Member, error) {
					clk.Advance(row.took)
					return rights.MemberFull, nil
				},
				Paths: func(context.Context, sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					asked = true
					return sessionpath.Admission{Path: sessionpath.Legacy}, nil, nil
				}}, nil, s.request(t, "nonce"))
			require.Equal(t, row.admitted, asked, "the session's path was asked, which stores one")
			if row.admitted {
				require.NoError(t, err)
				return
			}
			var refused *Refusal
			require.ErrorAs(t, err, &refused)
			require.Equal(t, labelBrokerUnreachable, refused.Label)
		})
	}
}
