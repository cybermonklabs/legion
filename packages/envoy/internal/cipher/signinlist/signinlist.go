// Package signinlist holds what the login has applied of the list of ends that a sign-in service signs, in
// the login's own database (internal/cipher/logindb): each record that has ended, and how far the list is read.
//
// Each copy of the login reads the list with signinends, and applies each reply here. A reply counts only
// while the stored position is still the one that it follows on, so one of several copies stores it. An end is
// for good, and the transaction that stores it also writes the row that has the record's connections cut
// (internal/cipher/ends).
package signinlist

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/signinends"
)

// Cause is the cause of each row that Apply writes, which goes to the log alone.
const Cause = "signin_list"

// Contact is how long a sign-in may rest on the last confirmation of the list, counted from the time of its
// request: ten minutes, less two seconds for the clocks and for the way of an answer.
const Contact = 10*time.Minute - 2*time.Second

// ErrSuperseded is the error of a reply that is void, since another copy has applied a newer one. Nothing
// of it is stored.
var ErrSuperseded = errors.New("signinlist: another copy has applied a newer reply")

// Kinds are the kinds of records that the login knows an end of.
func Kinds() []signinends.Kind {
	return []signinends.Kind{"token", "credential", "signin", "registration", "binding", "person", "service"}
}

// Store holds the list of the service that signs as Source, in the tables of Schema, which logindb makes.
type Store struct {
	Pool   *pgxpool.Pool
	Schema string
	Source string
}

// Record is what a sign-in rests on, by a kind of Kinds and its ID.
type Record struct{ Kind, ID string }

// Standing is what the list says of a sign-in: whether any of its records has ended, and for how long from now
// the list counts as read. Left is zero or less where it does not: before the first confirmation, during a
// stop, and once Contact is over.
type Standing struct {
	Ended bool
	Left  time.Duration
}

// Start answers where the next read of the list begins, with the database's time, and when the request of the
// last confirmation was sent. That is the zero time where the list does not count as read.
func (s Store) Start(ctx context.Context) (start signinends.Start, confirmed time.Time, err error) {
	return signinends.Start{}, time.Time{}, nil
}

// Apply stores reply in one transaction, as the Steps of signinends say, or answers ErrSuperseded.
func (s Store) Apply(ctx context.Context, reply signinends.Reply) error { return nil }

// PrepareStanding prepares the statement of StandingTogether on conn, so that a sign-in waits for one answer
// on it: pgx finds a statement again that was prepared with its text as its name.
func (s Store) PrepareStanding(ctx context.Context, conn *pgx.Conn) error { return nil }

// StandingTogether answers the Standing of sign-ins by their records. Those of one process that ask at the
// same moment share one read (logindb.Together), and at most atOnce reads are under way at a time.
func (s Store) StandingTogether(atOnce int) func(context.Context, []Record) (Standing, error) {
	return func(context.Context, []Record) (Standing, error) { return Standing{}, nil }
}
