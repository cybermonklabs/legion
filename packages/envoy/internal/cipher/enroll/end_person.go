package enroll

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// PersonEnded is what one EndPerson ended.
type PersonEnded struct {
	// SignIns is how many of the person's sign-ins on a machine it ended, each with the launcher
	// credential it held and every session that credential enrolled.
	SignIns int
	// Credentials is how many other live launcher credentials whose operator is the person it
	// ended: machine logins, a person's pod login and Dispatch sign-ins, each with every
	// enrollment it made.
	Credentials int
	// Enrollments is how many live or dormant enrollments whose operator is the person it ended
	// beside those: such as a pod's whose login no longer names the person.
	Enrollments int
}

// EndPerson ends everything person holds at the broker once the broker no longer entitles them
// (entitlement.Config.OnEnded), each part by the revoke that already ends it, writing actor and
// reason on every row it writes. First every live sign-in of person on a machine (endSignIn: the
// row, the access tokens its trades minted, and the launcher credential it holds with every session
// that credential enrolled); then every live launcher credential whose operator is person, expired
// or not (endLiveCredential: a machine login, a person's pod login or a Dispatch sign-in, its OAuth
// tokens, and every enrollment it made, live or dormant); then every live or dormant enrollment
// whose operator is person that is left (endEnrollment). Every enrollment ends terminally
// (endTerminal): its grants are revoked and its pending requests cancelled, with no carry.
//
// It is one transaction that first takes the person's lock (store.LockPerson), the lock a sign-in
// trade and a machine login's approval take before they write a credential: one that holds it
// commits before EndPerson reads, so what it wrote is ended here too. Sign-ins go first, since
// ending a sign-in's credential alone would leave the sign-in to mint it again at the box's next
// trade. A second call ends nothing, and so does a call for a person who holds nothing; neither is
// an error. A failure ends nothing. person is read as record.CanonicalLogin spells it.
func (s *Service) EndPerson(ctx context.Context, person, actor, reason string) (PersonEnded, error) {
	person = record.CanonicalLogin(person)
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return PersonEnded{}, err
	}
	defer tx.Rollback(ctx)
	if err := store.LockPerson(ctx, tx, person); err != nil {
		return PersonEnded{}, err
	}
	var ended PersonEnded
	signIns, err := idsIn(ctx, tx, `select id::text from person_signins where person = $1 and revoked_at is null order by id`, person)
	if err != nil {
		return PersonEnded{}, err
	}
	for _, id := range signIns {
		done, _, err := endSignIn(ctx, tx, id, person, actor, reason)
		if err != nil {
			return PersonEnded{}, err
		}
		if done {
			ended.SignIns++
		}
	}
	credentials, err := idsIn(ctx, tx, `select id::text from launcher_credentials where operator = $1 and revoked_at is null order by id`, person)
	if err != nil {
		return PersonEnded{}, err
	}
	for _, id := range credentials {
		done, err := endLiveCredential(ctx, tx, id, actor, reason)
		if err != nil {
			return PersonEnded{}, err
		}
		if done {
			ended.Credentials++
		}
	}
	enrollments, err := idsIn(ctx, tx, `select id::text from enrollments
		where operator = $1 and (revoked_at is null or dormant_since is not null) order by id for update`, person)
	if err != nil {
		return PersonEnded{}, err
	}
	for _, id := range enrollments {
		if _, err := endEnrollment(ctx, tx, id, actor, "enrollment.revoked", reason, endTerminal); err != nil {
			return PersonEnded{}, err
		}
		ended.Enrollments++
	}
	return ended, tx.Commit(ctx)
}

// PeopleHolding answers, sorted and once each, every person who holds something at the broker
// that EndPerson would end: a live sign-in, a live launcher credential that names them as its
// operator, or a live or dormant enrollment that does. The entitlement view's first good read
// ends what each one it does not entitle holds (entitlement.Config.Holders).
func (s *Service) PeopleHolding(ctx context.Context) ([]string, error) {
	rows, err := s.Store.Pool.Query(ctx, `select person from person_signins where revoked_at is null
		union select operator from launcher_credentials where operator is not null and revoked_at is null
		union select operator from enrollments where operator is not null and (revoked_at is null or dormant_since is not null)
		order by 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// idsIn answers the ids query reads for person, in tx.
func idsIn(ctx context.Context, tx pgx.Tx, query, person string) ([]string, error) {
	rows, err := tx.Query(ctx, query, person)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
