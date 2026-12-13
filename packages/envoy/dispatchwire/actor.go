package dispatchwire

import "slices"

// ActorRecord identifies the user or agent session that caused a change. Service is
// the verified Kubernetes subject of the projected service-account token a
// session authenticated with ("system:serviceaccount:<namespace>:<name>"), set
// by the server from the token and never from a request body. Project is the
// one project key a broker-issued access token names, set by the server from
// that token and never from a request body. It is nil for every other
// credential and for a token whose scope names no single project. A token that
// names a project writes every project's objects that a credential naming none
// may write, a private project it does not name excepted. A target that
// resolves to no project or to nothing is refused it (api/project_scope.go).
type ActorRecord struct {
	Kind    string       `json:"kind"`
	ID      string       `json:"id"`
	Origin  *ActorOrigin `json:"origin,omitempty"`
	Owner   *string      `json:"owner,omitempty"`
	Service *string      `json:"service,omitempty"`
	Project *string      `json:"project,omitempty"`
	// Act names the agent that made this act for the person, and is set only where a
	// credential acted as its person (actingPerson). A browser's act carries none, and so
	// does an agent's own write on a route that always took tokens, which is recorded as the
	// session it always was.
	Act *ActorAct `json:"act,omitempty"`
	// Proven says a credential itself proved Kind and ID: a browser's cookie its person, a
	// broker-issued token its session, and actingPerson's person. It is set by the server and
	// never read from a request body. An actor whose ID the body named - under the shared agent
	// token, a personal token or a service-account token, none of which proves a session -
	// carries none, and neither does any row recorded before the mark existed, so a reader that
	// counts only proven writers counts no claimed one. A row Dispatch derives from an earlier
	// write carries that write's actor, and so its mark, whatever credential the request that
	// derives it presented: an approval a new version carries (docs.writeCarriedReview) and the
	// answer it gives the open approval request name the person whose review it carries, proven
	// when that review's credential proved them, even when the request that wrote the version
	// proved nobody. The author rule reads it (graphstore's provedAuthor and AuthorIsSQL): a
	// session that names no person is its own author only where its actor is Proven.
	Proven bool `json:"proven,omitempty"`
}

type ActorOrigin struct {
	Host         string `json:"host,omitempty"`
	Machine      string `json:"machine,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	Tmux         string `json:"tmux,omitempty"`
	Pane         string `json:"pane,omitempty"`
	SessionTitle string `json:"session_title,omitempty"`
}

// ActorAct names the agent that acted when a credential acted for its person, so a write records
// which credential made it and not only whom it was made for: Session is the session a
// broker-issued token proved, TokenID and TokenName the personal token presented, and Scopes the
// scopes that credential holds (api's actScopes: a Legion daemon's legion-status scope is
// never recorded). A browser's cookie is the person themselves acting, so it names
// no agent and carries none of this.
//
// Scopes is a snapshot of the credential as it stood at the act, and is never read back from the
// token: a person who narrows a token afterwards narrows what it may do next, and must not
// retroactively un-approve what it approved while it held approve (docs.carryVerdict reads these
// scopes to decide whether an answer can carry an approval).
//
// SessionProven says the credential itself proved Session - a broker-issued token's own session -
// rather than the request naming it (a personal token's `?session=` or body actor). Absent means
// Dispatch did not see the credential prove it, which is also every act recorded before the mark.
type ActorAct struct {
	Session       string   `json:"session,omitempty"`
	SessionProven bool     `json:"session_proven,omitempty"`
	TokenID       string   `json:"token_id,omitempty"`
	TokenName     string   `json:"token_name,omitempty"`
	Scopes        []string `json:"scopes,omitempty"`
}

// A nil act is the person themselves acting, who holds every scope, so it holds
// each one: a reader asking "was this act allowed to approve" must read a browser's answer as
// allowed.
func (a *ActorAct) Holds(scope string) bool {
	return a == nil || slices.Contains(a.Scopes, scope)
}
