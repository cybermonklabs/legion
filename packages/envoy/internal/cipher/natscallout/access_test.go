//go:build unix

package natscallout

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

const (
	keepsTheProject = "sha256:keeps"
	losesTheProject = "sha256:loses"
)

func applied(hash string, left time.Duration, list accesswire.List) *people.State {
	return &people.State{Hash: hash, Left: left, Usable: left > 0, Source: people.Source{Rights: rights.New(list)}}
}

func acme(state accesswire.ProjectState, named ...string) accesswire.List {
	return accesswire.List{Projects: []accesswire.Project{{Key: "ACME", State: state, Named: named}}}
}

var everyPath = map[string]sessionpath.Admission{
	"legacy":         {Path: sessionpath.Legacy},
	"native":         {Path: sessionpath.Native},
	"two-subscribes": {Path: sessionpath.Native, TwoSubscribes: true},
}

func judgedPath(admission sessionpath.Admission, state *people.State) pathsFunc {
	return func(_ context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
		if login.Judge != nil {
			if err := login.Judge(state); err != nil {
				return sessionpath.Admission{}, &sessionpath.Refused{Code: sessionpath.RefusedByAccessList, Cause: err}, nil
			}
		}
		admission.Access = state
		return admission, nil, nil
	}
}

func memberIs(member rights.Member, err error) func(context.Context, string) (rights.Member, error) {
	return func(context.Context, string) (rights.Member, error) { return member, err }
}

func TestEveryMailPathIsJudgedByTheAppliedList(t *testing.T) {
	t.Parallel()
	unanswered := errors.New("dispatch did not answer")
	person := func(t *testing.T) *session {
		s := newSession(t, "ses_a", 15*time.Minute)
		s.answer.Projects = []string{"ACME"}
		return s
	}
	job := func(t *testing.T) *session {
		return newJobSession(t, "ses_a", 15*time.Minute, ciphertoken.ProjectScopeNamed, "ACME")
	}
	platform := func(t *testing.T) *session {
		return newJobSession(t, "ses_a", 15*time.Minute, ciphertoken.ProjectScopePublic)
	}
	machine := func(scope string, projects ...string) func(*testing.T) *session {
		return func(t *testing.T) *session {
			s := newJobSession(t, "ses_a", 15*time.Minute, scope, projects...)
			s.answer.Service, s.answer.HoldPerson = "example-fleet", "Person@example.com"
			return s
		}
	}
	underTheirName, withAProject := machine(ciphertoken.ProjectScopePerson), machine(ciphertoken.ProjectScopeNamed, "ACME")
	inTime := func(list accesswire.List) *people.State { return applied(keepsTheProject, 10*time.Minute, list) }
	held := acme(accesswire.Public)
	held.OnHold = []string{"person@example.com"}
	limited := acme(accesswire.Public)
	limited.Limited = []string{"person@example.com"}
	limitedAndNamed := acme(accesswire.Public, "person@example.com")
	limitedAndNamed.Limited = limited.Limited
	for name, row := range map[string]struct {
		session func(*testing.T) *session
		member  rights.Member
		unread  error
		state   *people.State
		want    string
	}{
		"a full member with a public project":                                     {person, rights.MemberFull, nil, inTime(acme(accesswire.Public)), ""},
		"a job with a public project":                                             {job, "", unanswered, inTime(acme(accesswire.Public)), ""},
		"a full member with a project that turned away":                           {person, rights.MemberFull, nil, inTime(acme(accesswire.Private)), labelAccessLost},
		"a job with a project that turned away":                                   {job, "", unanswered, inTime(acme(accesswire.Private)), labelAccessLost},
		"a limited member with an unnamed project":                                {person, rights.MemberLimited, nil, inTime(acme(accesswire.Public)), labelAccessLost},
		"a full member whom the list limits":                                      {person, rights.MemberFull, nil, inTime(limited), labelAccessLost},
		"a full member whom the list limits and names":                            {person, rights.MemberFull, nil, inTime(limitedAndNamed), ""},
		"a person whom the list holds":                                            {person, rights.MemberFull, nil, inTime(held), labelMembershipHeld},
		"a person whose kind nobody can tell":                                     {person, rights.MemberUnknown, unanswered, inTime(acme(accesswire.Public)), labelPathTryAgain},
		"a limited member after the contact is lost":                              {person, rights.MemberLimited, nil, applied(keepsTheProject, 0, acme(accesswire.Public, "person@example.com")), labelAccessContactLost},
		"a full member after the contact is lost":                                 {person, rights.MemberFull, nil, applied(keepsTheProject, 0, acme(accesswire.Public)), ""},
		"a person before any list is applied":                                     {person, rights.MemberFull, nil, &people.State{}, labelAccessListUnread},
		"a machine under the name of a person before any list is applied":         {underTheirName, "", unanswered, &people.State{}, labelAccessListUnread},
		"a platform's service before any list is applied":                         {platform, "", unanswered, &people.State{}, ""},
		"a person while the stored list cannot be read":                           {person, rights.MemberFull, nil, &people.State{Unread: people.ErrSource}, labelAccessListUnread},
		"a full member with a project that is not there":                          {person, rights.MemberFull, nil, inTime(accesswire.List{}), labelAccessLost},
		"a machine under the name of a held person":                               {underTheirName, "", unanswered, inTime(held), labelMembershipHeld},
		"a machine under the name of a limited person":                            {withAProject, "", unanswered, inTime(limited), ""},
		"a machine under the name of a limited person, after the contact is lost": {withAProject, "", unanswered, applied(keepsTheProject, 0, limited), ""},
		"a machine under the only name in a private project":                      {withAProject, "", unanswered, inTime(acme(accesswire.Private, "person@example.com")), labelAccessLost},
		"a machine's own service in a private project that names it":              {withAProject, "", unanswered, inTime(acme(accesswire.Private, "example-fleet")), labelAccessLost},
	} {
		for path, admission := range everyPath {
			t.Run(name+"/"+path, func(t *testing.T) {
				t.Parallel()
				s := row.session(t)
				lists := listAnswer("a-list", nil, nil)
				_, err := Decide(t.Context(), Deps{Introspect: introspector(s), Paths: judgedPath(admission, row.state), EachMember: true, Member: memberIs(row.member, row.unread),
					NativeGrant: fixtureNativeGrant, Lists: lists}, nil, s.request(t, "nonce"))
				if row.want == "" {
					require.NoError(t, err)
					return
				}
				refused := requirePathRefusal(t, err, "ses_a", row.want)
				require.NotContains(t, refused.Reason, "ACME")
				if row.want == labelPathTryAgain {
					require.ErrorIs(t, refused.Cause, unanswered)
				}
			})
		}
	}
}

func TestALoginThatDependsOnTheContactEndsWithIt(t *testing.T) {
	t.Parallel()
	private, public := acme(accesswire.Private, jobService), acme(accesswire.Public)
	for name, row := range map[string]struct {
		list accesswire.List
		left time.Duration
		want time.Duration
	}{
		"a private project at minute nine": {private, time.Minute, 58 * time.Second},
		"a private project just confirmed": {private, 10 * time.Minute, 598 * time.Second},
		"a public project at minute nine":  {public, time.Minute, 10 * time.Minute},
	} {
		for path, admission := range everyPath {
			t.Run(name+"/"+path, func(t *testing.T) {
				t.Parallel()
				now := time.Now().Truncate(time.Second)
				s := newJobSession(t, "ses_a", 15*time.Minute, ciphertoken.ProjectScopeNamed, "ACME")
				request := s.requestAt(t, "nonce", now)
				request.Received = now
				var lasts []time.Duration
				decision, err := Decide(t.Context(), Deps{Introspect: introspector(s), Now: func() time.Time { return now },
					Paths: judgedPath(admission, applied(keepsTheProject, row.left, row.list)), EachMember: true, Member: memberIs("", errors.New("a job has no person")), NativeGrant: fixtureNativeGrant,
					Lists: func(_ context.Context, _ string, _ sessionlist.List, span time.Duration) (string, []string, error) {
						lasts = append(lasts, span)
						return "a-list", nil, nil
					}}, nil, request)
				require.NoError(t, err)
				require.Equal(t, row.want, decision.Expires.Sub(now))
				if path == "native" {
					require.Equal(t, []time.Duration{row.want}, lasts, "the list is held for another span than the login")
				} else {
					require.Empty(t, lasts)
				}
			})
		}
	}
	for name, left := range map[string]time.Duration{
		"less left than the margin":              time.Second,
		"nothing left but the margin":            contactMargin,
		"less than a second left but the margin": contactMargin + time.Second - time.Millisecond,
	} {
		for path, admission := range everyPath {
			t.Run(name+"/"+path, func(t *testing.T) {
				t.Parallel()
				now := time.Now()
				s := newJobSession(t, "ses_a", 15*time.Minute, ciphertoken.ProjectScopeNamed, "ACME")
				request := s.requestAt(t, "nonce", now)
				request.Received = now
				_, err := Decide(t.Context(), Deps{Introspect: introspector(s), Now: func() time.Time { return now }, Paths: judgedPath(admission, applied(keepsTheProject, left, private)),
					EachMember: true, Member: memberIs("", errors.New("a job has no person")), NativeGrant: fixtureNativeGrant, Lists: listAnswer("a-list", nil, nil)}, nil, request)
				requirePathRefusal(t, err, "ses_a", labelAccessContactLost)
			})
		}
	}
}

func TestTheEndOfADependentLoginIsToldByTheHubsClock(t *testing.T) {
	t.Parallel()
	for _, ahead := range []time.Duration{-2 * time.Minute, 2 * time.Minute} {
		for _, row := range []struct{ took, left, want time.Duration }{
			{0, time.Minute, 58 * time.Second},
			{0, time.Minute + 999*time.Millisecond, 58 * time.Second},
			{0, time.Minute - 500*time.Millisecond, 57 * time.Second},
			{0, time.Minute - 999999*time.Nanosecond, 57 * time.Second},
			{300 * time.Millisecond, time.Minute, 58 * time.Second},
			{300 * time.Millisecond, time.Minute - 500*time.Millisecond, 57 * time.Second},
			{900 * time.Millisecond, time.Minute + 200*time.Millisecond, 59 * time.Second},
		} {
			t.Run(fmt.Sprintf("%s/%s/after %s", ahead, row.left, row.took), func(t *testing.T) {
				t.Parallel()
				received := time.Now().Truncate(time.Second)
				hub := received.Add(ahead)
				s := newJobSession(t, "ses_a", 15*time.Minute, ciphertoken.ProjectScopeNamed, "ACME")
				request := s.requestAt(t, "nonce", received)
				request.IssuedAt, request.Received = hub, received
				decision, err := Decide(t.Context(), Deps{Introspect: introspector(s), Now: func() time.Time { return received.Add(row.took) }, EachMember: true, Member: memberIs("", errors.New("a job has no person")),
					Paths: judgedPath(sessionpath.Admission{Path: sessionpath.Legacy}, applied(keepsTheProject, row.left, acme(accesswire.Private, jobService)))}, nil, request)
				require.NoError(t, err)
				ends, live := loginEnd(request.IssuedAt, received, decision)
				require.True(t, live)
				require.Equal(t, hub.Add(row.want), ends, "the login ends less than %s before the contact, or a whole second too early", contactMargin)
			})
		}
	}
}

func TestAListThatChangedIsJudgedAgainInTheSameSignIn(t *testing.T) {
	t.Parallel()
	before := applied("sha256:before", 10*time.Minute, acme(accesswire.Public))
	for name, row := range map[string]struct {
		after *people.State
		want  string
	}{
		"the right stands":  {applied(keepsTheProject, time.Minute, acme(accesswire.Private, "person@example.com")), ""},
		"the right is lost": {applied(losesTheProject, time.Minute, acme(accesswire.Private)), labelAccessLost},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := time.Now().Truncate(time.Second)
			s := newSession(t, "ses_a", 15*time.Minute)
			s.answer.Projects = []string{"ACME"}
			request := s.requestAt(t, "nonce", now)
			request.Received = now
			var held []sessionlist.List
			var lasts []time.Duration
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(s), Now: func() time.Time { return now },
				Paths: judgedPath(sessionpath.Admission{Path: sessionpath.Native}, before), EachMember: true, Member: memberIs(rights.MemberFull, nil), NativeGrant: fixtureNativeGrant,
				Lists: func(_ context.Context, _ string, list sessionlist.List, span time.Duration) (string, []string, error) {
					held, lasts = append(held, list), append(lasts, span)
					if list.Judged != row.after.Hash {
						return "", nil, &people.Changed{State: *row.after}
					}
					return "a-list", nil, nil
				}}, nil, request)
			require.Equal(t, before.Hash, held[0].Judged)
			require.Equal(t, rights.MemberFull, held[0].Member)
			if row.want != "" {
				requirePathRefusal(t, err, "ses_a", row.want)
				require.Len(t, held, 1, "a list that lost its right was offered again")
				return
			}
			require.NoError(t, err)
			require.Len(t, held, 2)
			require.Equal(t, time.Minute-contactMargin, lasts[1])
			require.Equal(t, time.Minute-contactMargin, decision.Expires.Sub(now), "the login outlives the contact of the list that judged it last")
		})
	}
}

func TestALoginIsRecordedWithTheKindByWhichItWasLetIn(t *testing.T) {
	t.Parallel()
	const before, after = "sha256:before", "sha256:after"
	open := acme(accesswire.Private, "person@example.com")
	limits := acme(accesswire.Private, "person@example.com")
	limits.Limited = []string{"person@example.com"}
	for name, row := range map[string]struct {
		kept        rights.Member
		read, holds accesswire.List
		changes     bool
		want        rights.Member
	}{
		"the list limits a full member":                    {rights.MemberFull, limits, limits, false, rights.MemberLimited},
		"the list says nothing of a full member":           {rights.MemberFull, open, open, false, rights.MemberFull},
		"the list says nothing of a limited member":        {rights.MemberLimited, open, open, false, rights.MemberLimited},
		"a list that limits a full member comes meanwhile": {rights.MemberFull, open, limits, true, rights.MemberLimited},
		"a list that limits them no more comes meanwhile":  {rights.MemberFull, limits, open, true, rights.MemberFull},
	} {
		for path, admission := range everyPath {
			if row.changes && path != "native" {
				continue
			}
			t.Run(name+"/"+path, func(t *testing.T) {
				t.Parallel()
				s := newSession(t, "ses_a", 15*time.Minute)
				s.answer.Projects = []string{"ACME"}
				label := newLabel(t, labelKey(0))
				last := applied(before, 10*time.Minute, row.holds)
				if row.changes {
					last.Hash = after
				}
				var held []rights.Member
				decision, err := Decide(t.Context(), Deps{Introspect: introspector(s), Paths: judgedPath(admission, applied(before, 10*time.Minute, row.read)),
					EachMember: true, Member: memberIs(row.kept, nil), NativeGrant: fixtureNativeGrant, Label: readLabel(label),
					Lists: func(_ context.Context, _ string, list sessionlist.List, _ time.Duration) (string, []string, error) {
						if list.Judged != last.Hash {
							return "", nil, &people.Changed{State: *last}
						}
						held = append(held, list.Member)
						return "a-list", nil, nil
					}}, nil, s.request(t, "nonce"))
				require.NoError(t, err)
				for _, member := range []rights.Member{rights.MemberFull, rights.MemberLimited} {
					require.Equal(t, member == row.want, slices.Contains(decision.Labels, label("member", string(member))), "the connection's label of the kind %s", member)
				}
				if path == "native" {
					require.Equal(t, []rights.Member{row.want}, held, "the kind in the held list")
					require.Contains(t, decision.Labels, label("list", "a-list"))
				}
			})
		}
	}
}

func TestAListThatKeepsChangingEndsWithTheTimeOfOneStore(t *testing.T) {
	t.Parallel()
	s := newJobSession(t, "ses_a", 15*time.Minute, ciphertoken.ProjectScopeNamed, "ACME")
	state := applied(keepsTheProject, 10*time.Minute, acme(accesswire.Public))
	_, err := Decide(t.Context(), Deps{Introspect: introspector(s), Paths: judgedPath(sessionpath.Admission{Path: sessionpath.Native}, state),
		EachMember: true, Member: memberIs("", errors.New("a job has no person")), NativeGrant: fixtureNativeGrant,
		Lists: func(ctx context.Context, _ string, _ sessionlist.List, _ time.Duration) (string, []string, error) {
			if err := ctx.Err(); err != nil {
				return "", nil, err
			}
			return "", nil, &people.Changed{State: *state}
		}}, nil, s.request(t, "nonce"))
	refused := requirePathRefusal(t, err, "ses_a", labelPathTryAgain)
	require.ErrorIs(t, refused.Cause, context.DeadlineExceeded)
}
