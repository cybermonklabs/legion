// Package loginwire is what the broker asks the program that answers the NATS hub in its place about the mail paths
// and the lists of projects of sessions, and what it is answered. A list that is missing and an empty one are two
// things here, null and [], and so are a place that is missing and the place 0.
package loginwire

import (
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

// The routes, each for a POST with a question in JSON.
const (
	// TellPath takes a TokenRequest and answers a Told.
	TellPath = "/v1/nats/login/path/tell"
	// StoredPath takes a Login and answers a Standing.
	StoredPath = "/v1/nats/login/path/stored"
	// DiffersPath takes a List and answers the Parts in which it differs.
	DiffersPath = "/v1/nats/login/list/differs"
)

// MaxBytes is the most that a question or an answer has.
const MaxBytes = 64 << 10

// Answered is the body of each answer with the status 200. One without an Answer comes from another server.
type Answered[A any] struct {
	Answer *A `json:"answer"`
}

// Refusal is the body of each other answer.
type Refusal struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// TokenRequest is a sessionpath.TokenRequest.
type TokenRequest struct {
	Session     string             `json:"session"`
	Holder      string             `json:"holder"`
	Programs    []sessionpath.Path `json:"programs"`
	Replaces    []string           `json:"replaces"`
	Actor       bool               `json:"actor"`
	AwayFromHub bool               `json:"away_from_hub"`
}

// Told is a sessionpath.Told.
type Told struct {
	Path    sessionpath.Path    `json:"path"`
	Place   *int64              `json:"place"`
	Problem sessionpath.Problem `json:"problem"`
}

// Login is a sessionpath.Login. Serves asks for sessionpath.Store.Serves in place of Stored.
type Login struct {
	Session  string             `json:"session"`
	Holder   string             `json:"holder"`
	Told     Told               `json:"told"`
	Programs []sessionpath.Path `json:"programs"`
	Actor    bool               `json:"actor"`
	Refused  bool               `json:"refused"`
	Serves   bool               `json:"serves"`
}

// LoginOf is the question for l.
func LoginOf(l sessionpath.Login, serves bool) Login {
	return Login{
		Session: l.Session, Holder: l.Holder, Told: Told(l.Told), Programs: l.Programs, Actor: l.Actor, Refused: l.Refused, Serves: serves,
	}
}

// Login is the login that l asks for.
func (l Login) Login() sessionpath.Login {
	return sessionpath.Login{
		Session: l.Session, Holder: l.Holder, Told: sessionpath.Told(l.Told), Programs: l.Programs, Actor: l.Actor, Refused: l.Refused,
	}
}

// Standing is a sessionpath.Standing.
type Standing struct {
	Path    string              `json:"path"`
	Place   *int64              `json:"place"`
	Problem sessionpath.Problem `json:"problem"`
	Refused bool                `json:"refused"`
}

// List is a sessionlist.List and the session that it is for.
type List struct {
	Session  string   `json:"session"`
	Access   string   `json:"access"`
	Projects []string `json:"projects"`
	Identity string   `json:"identity"`
}

// ListOf is the question for the list of session.
func ListOf(session string, l sessionlist.List) List {
	return List{Session: session, Access: l.Access, Projects: l.Projects, Identity: l.Identity}
}

// List is the list that l asks about.
func (l List) List() sessionlist.List {
	return sessionlist.List{Access: l.Access, Projects: l.Projects, Identity: l.Identity}
}

// Parts are the parts in which a list differs from the one that is held, as sessionlist.Store.Differs names them.
type Parts struct {
	Differs []string `json:"differs"`
}
