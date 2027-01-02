package access

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Person is a person who has signed in. Name is nil until a sign-in gives one.
type Person struct {
	Email      string
	Name       *string
	MemberKind model.MemberKind
}

// PeopleOrder is the order of the people. An email never changes, so it is fixed.
var PeopleOrder = keyset.Order{Name: "email", Fixed: true, Columns: []keyset.Column{{SQL: "email", Type: keyset.Text}}}

// Place is where the person stands in PeopleOrder.
func (p Person) Place() keyset.Place { return keyset.Place{keyset.TextValue(p.Email)} }

// ListPeople answers the first rows people behind the condition behind, whose parameters start at $2, in PeopleOrder, and how
// many people there are. One statement reads both.
func ListPeople(ctx context.Context, q store.Queryer, rows int, behind string, place []any) ([]Person, int, error) {
	found, err := q.Query(ctx, `
		select page.email, page.name, page.member_kind, tally.total
		from (select count(*) as total from people) tally
		left join (
			select email, name, member_kind from people where `+behind+` order by `+PeopleOrder.Terms()+` limit $1
		) page on true
		order by `+PeopleOrder.Terms(), append([]any{rows}, place...)...)
	if err != nil {
		return nil, 0, fmt.Errorf("list the people: %w", err)
	}
	var (
		people            []Person
		total             int
		email, name, kind *string
	)
	_, err = pgx.ForEachRow(found, []any{&email, &name, &kind, &total}, func() error {
		if email != nil {
			people = append(people, Person{Email: *email, Name: name, MemberKind: model.MemberKind(*kind)})
		}
		return nil
	})
	if err != nil {
		return nil, 0, fmt.Errorf("list the people: %w", err)
	}
	return people, total, nil
}
