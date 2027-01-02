package oauthwire

import (
	"errors"
	"time"
)

const (
	// FormLeft is the whole milliseconds that the login of the hub has left for its whole decision, from 1 to
	// those of MaxLoginLeft.
	FormLeft     = "left_ms"
	MaxLoginLeft = 30 * time.Second
)

// ErrHoldUncheckable is in each error that says that nobody could tell whether a token's person is held.
var ErrHoldUncheckable = errors.New("oauthwire: whether the token's person is held cannot be read")

// LoginIntrospection is what the login of the hub is answered about a token, and no other caller.
type LoginIntrospection struct {
	Introspection
	// Login is what every other answer leaves out.
	Login LoginFacts `json:"login"`
}

// LoginFacts is what Introspection keeps out of every other answer. Another sign-in service can answer the
// login too, so once a member is released, neither its name nor its meaning changes.
//
// An answer without `login` is an error. In `login` an answer may leave out database, hold_person, each id in
// records that it has no record for, and path. The connection then has no label for that id, and the session
// counts as one that was told no path.
type LoginFacts struct {
	// Path is what the token names of its session's mail path.
	Path SessionPath `json:"path"`
	// Records are the ids of the records whose end ends the token's right.
	Records TokenRecords `json:"records"`
	// HoldPerson is the person whose hold was asked about, absent where nobody stands behind the token.
	HoldPerson string `json:"hold_person,omitempty"`
	// Database is the id of the login's database that this broker uses. It is absent while the broker has not
	// read it, and always from a service that does not use that database.
	Database string `json:"database,omitempty"`
}

// ForLogin is the login's answer for answer, from a broker whose login's database has the id database, "" while
// that is not read.
func ForLogin(answer Introspection, database string) LoginIntrospection {
	answer.Records.Registration = ""
	return LoginIntrospection{Introspection: answer, Login: LoginFacts{
		Path: answer.Path, Records: answer.Records, HoldPerson: answer.HoldPerson, Database: database,
	}}
}

// Answer is the introspection as the broker's own process reads it, with the fields that no other answer has.
func (l LoginIntrospection) Answer() Introspection {
	answer := l.Introspection
	answer.Path, answer.Records, answer.HoldPerson = l.Login.Path, l.Login.Records, l.Login.HoldPerson
	return answer
}
