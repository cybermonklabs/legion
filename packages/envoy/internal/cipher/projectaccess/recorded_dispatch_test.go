package projectaccess_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread/dispatchreadtest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
)

func TestTheProjectReadsOfTheBrokerAnswerAsTheOldRoutesDid(t *testing.T) {
	t.Parallel()
	access := projectaccess.New(dispatchreadtest.Recorded(t, "dispatch-answers.json"), projectaccesstest.StaticAccount("fixture-access-token"), nil)
	const public, private, owner = "BRK", "PRIV", "alice"
	requireAnswer := func(project, person, kind string, visible bool) {
		t.Helper()
		want := projectaccess.Answer{Project: project, Visibility: projectaccess.VisibilityPublic, Owner: owner, Person: person,
			MemberKind: kind, Visible: visible, SlackChannels: []string{}, SlackChannelsPresent: true}
		if project == private {
			want.Visibility = projectaccess.VisibilityPrivate
		}
		got, err := access.Access(t.Context(), project, person)
		got.AskedAt = time.Time{}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s of %q = %+v, %v; want %+v", project, person, got, err, want)
		}
	}
	requireAnswer(private, "", projectaccess.MemberNone, false)
	for _, tc := range []struct {
		person, kind            string
		seesPublic, seesPrivate bool
	}{
		{owner, projectaccess.MemberFull, true, true},
		{"another-member@example.com", projectaccess.MemberFull, true, false},
		{"restricted-reader@example.com", projectaccess.MemberRestricted, false, false},
		{"nobody-here@example.com", projectaccess.MemberNone, true, false},
	} {
		if kind, err := access.MemberKind(t.Context(), tc.person); err != nil || kind != tc.kind {
			t.Errorf("the kind of %s = %q, %v; want %q", tc.person, kind, err, tc.kind)
		}
		if answer, err := access.Person(t.Context(), tc.person); !errors.Is(err, projectaccess.ErrNoHeldField) ||
			!errors.Is(err, projectaccess.ErrNoMemberKindTime) || answer != (projectaccess.PersonAnswer{}) {
			t.Errorf("the hold of %s from the legacy reply = %+v, %v; want no answer, ErrNoHeldField and ErrNoMemberKindTime", tc.person, answer, err)
		}
		requireAnswer(public, tc.person, tc.kind, tc.seesPublic)
		requireAnswer(private, tc.person, tc.kind, tc.seesPrivate)
	}
	if _, err := access.Access(t.Context(), "NOSUCH", owner); !errors.Is(err, projectaccess.ErrProjectNotFound) {
		t.Errorf("a project Dispatch does not hold = %v; want ErrProjectNotFound", err)
	}
}
