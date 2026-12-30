package sessionpath

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func TestTheRightOfATokenNamesWhomTheListKnows(t *testing.T) {
	t.Parallel()
	const account, workflow, robot = "system:serviceaccount:example-ns:example-job", "example-org/example-repo/nightly.yaml@refs/heads/main", "robot@example.iam.gserviceaccount.com"
	job := func(service string) rights.Subject {
		return rights.Subject{Service: service, Scope: rights.ScopePublic, Granted: []string{"P"}}
	}
	for name, row := range map[string]struct {
		answer oauthwire.Introspection
		want   rights.Subject
		asked  []string
	}{
		"a person": {oauthwire.Introspection{Person: "Ada@example.com", ProjectScope: "person", Projects: []string{"P", "Q"}},
			rights.Subject{Person: "Ada@example.com", Member: rights.MemberLimited, Scope: rights.ScopePerson, Granted: []string{"P", "Q"}}, []string{"Ada@example.com"}},
		"a person on a machine": {oauthwire.Introspection{Person: "ada@example.com", Machine: robot, ProjectScope: "named", Projects: []string{"P"}},
			rights.Subject{Person: "ada@example.com", Member: rights.MemberLimited, Scope: rights.ScopeNamed, Granted: []string{"P"}}, []string{"ada@example.com"}},
		"a pod's account": {oauthwire.Introspection{Service: account, ProjectScope: "public", Projects: []string{"P"}}, job(account), nil},
		"a workflow":      {oauthwire.Introspection{Service: workflow, ProjectScope: "public", Projects: []string{"P"}}, job(workflow), nil},
		"a robot":         {oauthwire.Introspection{Service: robot, ProjectScope: "public", Projects: []string{"P"}}, job(robot), nil},
		"a machine's own service": {oauthwire.Introspection{Service: "example-fleet", ProjectScope: "person"},
			rights.Subject{Service: "example-fleet", SharedMachine: true, Scope: rights.ScopePerson}, nil},
		"a machine under the session name of a person": {oauthwire.Introspection{Service: "example-fleet", ProjectScope: "person", HoldPerson: "Ada@example.com"},
			rights.Subject{Service: "example-fleet", SharedMachine: true, HoldPerson: "Ada@example.com", Scope: rights.ScopePerson}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var asked []string
			right := RightOf(t.Context(), row.answer, func(_ context.Context, person string) (rights.Member, error) {
				asked = append(asked, person)
				return rights.MemberLimited, nil
			})
			if !reflect.DeepEqual(right.Subject, row.want) || !reflect.DeepEqual(asked, row.asked) {
				t.Errorf("the right is %+v after asking about %q, want %+v and %q", right.Subject, asked, row.want, row.asked)
			}
		})
	}
}

func TestAKindThatNobodyCanTellRefusesWithItsCause(t *testing.T) {
	t.Parallel()
	unanswered := errors.New("dispatch did not answer")
	person := oauthwire.Introspection{Person: "ada@example.com", ProjectScope: "person"}
	for name, member := range map[string]MemberOf{
		"an error":      func(context.Context, string) (rights.Member, error) { return rights.MemberFull, unanswered },
		"nobody to ask": nil,
	} {
		right := RightOf(t.Context(), person, member)
		if right.Subject.Member != rights.MemberUnknown {
			t.Errorf("%s: the kind is %q, want none", name, right.Subject.Member)
		}
		err := right.Check(&people.State{Source: people.Source{Rights: rights.New(accesswire.List{})}, Usable: true})
		if !errors.Is(err, people.ErrMember) || member != nil && !errors.Is(err, unanswered) {
			t.Errorf("%s: the verdict is %v, want ErrMember and its cause", name, err)
		}
	}
}
