package access

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Person is a person who has signed in. Name is nil until a sign-in gives one.
type Person struct {
	Email      string
	Name       *string
	MemberKind model.MemberKind
}

// ListPeople answers the people of page, with one more where a next page follows, and how many people there are. One
// statement reads both.
func ListPeople(ctx context.Context, q store.Queryer, page resource.PlacePage) ([]Person, int, error) {
	behind, place := page.Behind(2)
	order := page.Order.Terms()
	found, err := q.Query(ctx, `
		select page.email, page.name, page.member_kind, tally.total
		from (select count(*) as total from people) tally
		left join (
			select email, name, member_kind from people where `+behind+` order by `+order+` limit $1
		) page on true
		order by `+order, append([]any{page.Fetch()}, place...)...)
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
