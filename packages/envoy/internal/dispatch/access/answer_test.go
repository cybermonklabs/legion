package access

import (
	"context"
	"errors"
	"testing"

	projectswire "github.com/sjawhar/envoy/dispatchwire/projects"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// MemberKind and the membership answer read a person as the people table holds them: a full or
// restricted member, and none for a login nobody has signed in as. The answer says whether the
// person sees the project.
func TestTheMembershipAnswerReadsTheRule(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	for _, test := range []struct {
		person string
		kind   model.MemberKind
		answer string
		sees   bool
	}{
		{bob, model.MemberRestricted, model.MemberAnswerRestricted, true},
		{alice, model.MemberFull, model.MemberAnswerFull, false},
		{"Carol@Example.com", model.MemberFull, model.MemberAnswerFull, true},
		{newbie, model.MemberNone, model.MemberAnswerNone, false},
	} {
		kind, err := MemberKind(ctx, database.Pool, test.person)
		if err != nil || kind != test.kind {
			t.Errorf("MemberKind(%s) = %q, %v, want %q", test.person, kind, err, test.kind)
		}
		person, err := PersonAnswer(ctx, database.Pool, test.person)
		if err != nil || person.MemberKind != test.answer || person.Person != model.CanonicalLogin(test.person) {
			t.Errorf("PersonAnswer(%s) = %+v, %v, want member_kind %s", test.person, person, err, test.answer)
		}
		answer, err := Answer(ctx, database.Pool, "PRIV", test.person)
		if err != nil {
			t.Fatalf("Answer(PRIV, %s): %v", test.person, err)
		}
		want := projectswire.AccessAnswer{
			Project: "PRIV", Visibility: model.ProjectPrivate, Owner: olga, Person: model.CanonicalLogin(test.person),
			MemberKind: test.answer, Visible: test.sees,
		}
		if answer.Project != want.Project || answer.Visibility != want.Visibility || answer.Owner != want.Owner || answer.Person != want.Person ||
			answer.MemberKind != want.MemberKind || answer.Visible != want.Visible {
			t.Errorf("Answer(PRIV, %s) = %+v, want %+v", test.person, answer, want)
		}
	}
	// A person with no people row reads as the broker reads them, a full member, so a public
	// project is visible to them.
	if answer, err := Answer(ctx, database.Pool, "PUB", newbie); err != nil || !answer.Visible || answer.MemberKind != model.MemberAnswerNone {
		t.Errorf("Answer(PUB, %s) = %+v, %v, want visible with member_kind none", newbie, answer, err)
	}
	if _, err := Answer(ctx, database.Pool, "NOPE", alice); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("Answer(NOPE) = %v, want ErrProjectNotFound", err)
	}
}
