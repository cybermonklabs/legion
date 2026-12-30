//go:build unix

package natscallout

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/login/people"
)

type listsFunc = func(context.Context, string, sessionlist.List, time.Duration) (string, []string, error)

func listAnswer(id string, differs []string, err error) listsFunc {
	return func(context.Context, string, sessionlist.List, time.Duration) (string, []string, error) {
		return id, differs, err
	}
}

func TestALoginOnNativeHoldsWhatItsTokenSeesUntilItsEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		by          *session
		want        sessionlist.List
		life, lasts time.Duration
	}{
		{"a person's token", newSession(t, "ses_a", 12*time.Minute),
			sessionlist.List{Access: "person", Identity: "person:person@example.com"}, 12 * time.Minute, 10 * time.Minute},
		{"a service's token for two projects that ends first", newJobSession(t, "ses_a", 3*time.Minute, ciphertoken.ProjectScopePublic, "ACME", "ZETA"),
			sessionlist.List{Access: "public", Projects: []string{"ACME", "ZETA"}, Identity: "service:" + jobService}, 3 * time.Minute, 3 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			now := time.Now().Add(5 * time.Minute).Truncate(time.Second)
			request := row.by.requestAt(t, "nonce", now)
			request.Received = now
			row.by.answer.ExpiresAt = now.Add(row.life).Unix()
			label := newLabel(t, labelKey(0))
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(row.by), Now: func() time.Time { return now },
				Paths: onPath(sessionpath.Native), NativeGrant: fixtureNativeGrant, Label: readLabel(label),
				Lists: func(_ context.Context, session string, list sessionlist.List, lasts time.Duration) (string, []string, error) {
					require.Equal(t, "ses_a", session)
					require.Equal(t, row.want, list)
					require.Equal(t, row.lasts, lasts)
					return "The-Stored-Id", nil, nil
				}}, nil, request)
			require.NoError(t, err)
			require.Contains(t, decision.Labels, label("list", "The-Stored-Id"))
		})
	}
}

func TestALoginThatIsRefusedForItsLabelsStoresNoList(t *testing.T) {
	t.Parallel()
	s := newSession(t, "ses_a", 15*time.Minute)
	_, err := Decide(t.Context(), Deps{Introspect: introspector(s), Paths: onPath(sessionpath.Native), NativeGrant: fixtureNativeGrant,
		Label: func() (func(kind, id string) string, ReadResult) { return nil, NoAnswer },
		Lists: func(context.Context, string, sessionlist.List, time.Duration) (string, []string, error) {
			t.Error("a login that nobody gets held a list")
			return "The-Stored-Id", nil, nil
		}}, nil, s.request(t, "nonce"))
	var refused *Refusal
	require.ErrorAs(t, err, &refused)
	require.Equal(t, labelLoginDatabase, refused.Label)
}

func TestAnotherListIsRefusedByTheWordsOfItsParts(t *testing.T) {
	t.Parallel()
	s := newJobSession(t, "ses_a", 15*time.Minute, ciphertoken.ProjectScopeNamed, "ACME")
	for _, differs := range [][]string{{"projects"}, {"projects", "access", "identity"}} {
		decision, err := Decide(t.Context(), Deps{Introspect: introspector(s), Paths: onPath(sessionpath.Native), NativeGrant: fixtureNativeGrant,
			Lists: listAnswer("", differs, nil)}, nil, s.request(t, "nonce"))
		refused := requirePathRefusal(t, err, "ses_a", labelPathAnotherList)
		_, parts, _ := strings.Cut(refused.Reason, "differs in: ")
		require.Equal(t, differs, strings.Split(parts, ", "), "the parts that the reason %q names", refused.Reason)
		require.NotContains(t, refused.Reason, "ACME")
		require.Equal(t, Decision{}, decision)
	}
}

func TestAListThatIsNotStoredRefusesTheLogin(t *testing.T) {
	t.Parallel()
	unwritten := errors.New("connect: connection refused")
	for name, row := range map[string]struct {
		lists listsFunc
		cause error
		want  string
	}{
		"a write that fails":                    {listAnswer("", nil, unwritten), unwritten, labelPathTryAgain},
		"no store":                              {nil, nil, labelPathTryAgain},
		"a stored source that cannot be opened": {listAnswer("", nil, fmt.Errorf("%w: example", people.ErrSource)), people.ErrSource, labelAccessListUnread},
		"a stored source whose row is gone":     {listAnswer("", nil, people.ErrNoState), people.ErrNoState, labelAccessListUnread},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSession(t, "ses_a", 15*time.Minute)
			_, err := Decide(t.Context(), Deps{Introspect: introspector(s), Paths: onPath(sessionpath.Native), NativeGrant: fixtureNativeGrant, Lists: row.lists},
				nil, s.request(t, "nonce"))
			refused := requirePathRefusal(t, err, "ses_a", row.want)
			if row.cause != nil {
				require.ErrorIs(t, refused.Cause, row.cause)
			}
		})
	}
}

func TestOnlyALoginWithTheRightsOfNativeHasAList(t *testing.T) {
	t.Parallel()
	label := newLabel(t, labelKey(0))
	for name, row := range map[string]struct {
		admission sessionpath.Admission
		want      []string
	}{
		"a session on legacy": {sessionpath.Admission{Path: sessionpath.Legacy, Link: linkOf("ses_a")}, nil},
		"a program that is too old for native": {sessionpath.Admission{Path: sessionpath.Native, Link: linkOf("ses_a"), TwoSubscribes: true},
			[]string{label("list", people.NoList)}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSession(t, "ses_a", 15*time.Minute)
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(s), Paths: pathAnswer(row.admission, nil, nil), NativeGrant: fixtureNativeGrant,
				Label: readLabel(label),
				Lists: func(context.Context, string, sessionlist.List, time.Duration) (string, []string, error) {
					t.Error("the login asked for a list")
					return "", []string{"projects"}, nil
				}}, nil, s.request(t, "nonce"))
			require.NoError(t, err)
			var lists []string
			for _, carried := range decision.Labels {
				if strings.HasPrefix(carried, "envoy-list:") {
					lists = append(lists, carried)
				}
			}
			require.Equal(t, row.want, lists, "the labels that say which list the connection holds")
			require.Contains(t, decision.Labels, label("path", linkOf("ses_a")))
		})
	}
}
