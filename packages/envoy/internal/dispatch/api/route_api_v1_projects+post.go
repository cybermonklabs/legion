package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routePostV1Projects = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodPost,
	Pattern:    "/api/v1/projects",
	Caller:     core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:      core.SightOpenOnlyForAPI,
	OwnerRules: []store.OwnerRule{store.OwnerCreatesProject},
	Description: fmt.Sprintf("Create a project {key, name, default_assignee}: any signed-in person or agent session; a bearer names its session in actor. Every project names the person its unowned work lands on, the last step of the chain that decides who a question reaches: default_assignee is the email of a person who has signed in, and a call that names none takes the person creating the project, else the person its credential acts for. A credential that acts for nobody and names no default_assignee is 400 INVALID_PROJECT; a login nobody has signed in with, the one the call names or the one its credential acts for, is 400 ASSIGNEE_NOT_ALLOWED. A key that is not a project key, an empty name, a name holding a control character or a bidi embedding, override or isolate, or a name with no visible character (a letter, number, punctuation or symbol other than the blank fillers U+115F, U+1160, U+3164, U+FFA0 and U+2800, or a code point Go's Unicode tables leave unassigned, such as an emoji newer than them, other than a noncharacter (U+FDD0-U+FDEF and each code point ending in FFFE or FFFF) or a reserved default-ignorable (U+2065, U+FFF0-U+FFF8, U+E0000-U+E0FFF); combining marks, format characters, private-use characters and whitespace don't count) is 400 INVALID_PROJECT; a name over %d characters is 400 CAP_EXCEEDED; a key that already exists is 409 PROJECT_EXISTS, and so is a key no project held for which a delivery-rank setting is already stored, which leaves no project. The answer is the project with the default_assignee the create stored."+
		" If a request supplies no default and the credential acts for no person, 400 INVALID_PROJECT names "+
		"default_assignee. 400 ASSIGNEE_NOT_ALLOWED applies to a login that has never signed in. This "+
		"includes the owner of a broker token. The response includes default_assignee. The project.created "+
		"event contains the project without default_assignee. The server returns 400 INVALID_PROJECT for an "+
		"invalid key, an empty name, or a name without a visible character. It also rejects control "+
		"characters and bidi embeddings, overrides, and isolates (U+202A–U+202E and U+2066–U+2069). Letters, "+
		"numbers, punctuation, and symbols count as visible except U+115F, U+1160, U+3164, U+FFA0, and "+
		"U+2800. Code points unassigned in Go's Unicode tables also count, except noncharacters and reserved "+
		"default-ignorable code points. Noncharacters include U+FDD0–U+FDEF and code points ending in FFFE or "+
		"FFFF. Reserved default-ignorable code points include U+2065, U+FFF0–U+FFF8, and U+E0000–U+E0FFF. "+
		"Combining marks, format characters, private-use characters, and whitespace do not count as visible. "+
		"A name over %[1]d UTF-16 code units after trimming returns 400 CAP_EXCEEDED. A duplicate key returns "+
		"409 PROJECT_EXISTS. The default assignee becomes the project's owner, so a restricted member is 400 "+
		"ASSIGNEE_NOT_ALLOWED too, with the one message a login nobody has signed in with gets, which names nobody.",
		contracts.ProjectNameMax,
	),
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).createProject(arg0, arg1)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/projects"),
	WriteClass: core.ScopeDeploymentForAPI,
	Shape:      core.RouteShape{Status: http.StatusCreated, Response: createdProject{}, Request: createProjectInput{}},
})
