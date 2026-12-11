package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/projects", Auth: authAny, Versions: onlyV2,
		Description: fmt.Sprintf("Create a project from {key, name, default_assignee?}, a bearer naming its session in "+
			"actor. Every project names a default assignee, %s. default_assignee names a person who has signed in. "+
			"If omitted, it defaults to the creating person or the person the credential acts for. "+
			"If neither exists, 400 INVALID_PROJECT names default_assignee. A login that never signed in is "+
			"400 ASSIGNEE_NOT_ALLOWED, including the owner a broker token names. "+
			"The key and name are trimmed. An invalid key, an empty name or a name without a visible character "+
			"is 400 INVALID_PROJECT. Control characters and bidi embeddings, overrides and isolates "+
			"(U+202A-U+202E and U+2066-U+2069) are also refused. Letters, numbers, punctuation and symbols count "+
			"as visible except U+115F, U+1160, U+3164, U+FFA0 and U+2800. Code points unassigned in Go's Unicode "+
			"tables count except noncharacters and reserved default-ignorable code points. Noncharacters are "+
			"U+FDD0-U+FDEF and code points ending in FFFE or FFFF. Reserved default-ignorable code points include "+
			"U+2065, U+FFF0-U+FFF8 and U+E0000-U+E0FFF. Combining marks, format characters, private-use characters "+
			"and whitespace do not count as visible. A name over %d UTF-16 code units after trimming is "+
			"400 CAP_EXCEEDED. An existing key is 409 PROJECT_EXISTS. A delivery-rank setting already stored for "+
			"a key no project holds also gives 409 PROJECT_EXISTS, leaving no project or event. "+
			"A credential scoped to one project is refused because a project belongs to the deployment. "+
			"Answers 201 as GET /api/v2/projects lists it, including the stored default_assignee. "+
			"The project.created event contains the project without default_assignee.",
			projectDefaultAssigneeText, contracts.ProjectNameMax),
		Handler:  s.createProjectV2,
		Resource: "projects", Kind: kindCollection, Key: "{key}",
		Body:  requestBody{Kind: bodyJSON, Type: createProjectInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: projectV2{}},
		Scope: scopeDeployment,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectInputRefusal, assigneeNotSignedInRefusal,
			valuePastBoundRefusal, projectKeyHeldRefusal},
	}
})
