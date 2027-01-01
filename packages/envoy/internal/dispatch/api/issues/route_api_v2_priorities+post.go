package issues

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/priorities", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Description: fmt.Sprintf("Write one priority, a bearer naming its session "+
			"in actor: title is required, and a title with nothing in it or over %[1]d characters is 400 "+
			"PRIORITY_INPUT. A body that names no id takes the title written as a slug (lowercase ASCII letters and "+
			"digits, each other run of characters between them one hyphen, none at either end), and a slug over %[2]d characters is cut to its longest "+
			"start of at most %[2]d characters that ends at the end of a word, or to its first %[2]d characters when its "+
			"first word is longer, so a long title is written whole under a cut id. A title with no ASCII letter or "+
			"digit, or one the cut leaves as none or any, takes the id priority- and the first 12 lower-case hex "+
			"characters of the SHA-256 of the title's UTF-8 bytes instead. A given id that "+
			"is no slug of lowercase letters, digits and single hyphens, one over %[2]d characters, and none and any "+
			"are each 400 PRIORITY_INPUT; an id the store already holds is 409 "+
			"PRIORITY_EXISTS. The new priority takes the last place of the order. A credential scoped to one project "+
			"is refused, since a priority belongs to none. Answers 201 the priority.", contracts.IssueTitleMax, priorityIDMax),
		Handler:  (&Server{Server: s}).createPriorityV2,
		Resource: "priorities", Kind: routing.KindCollection, Key: "{id}",
		Body:        routing.RequestBody{Kind: routing.BodyJSON, Type: createPriorityInput{}},
		Going:       goingapi.Declared{People: []string{"owner"}, Row: "Add a priority", Words: map[string]string{"id": "key"}, Example: "create a priority called offline mode"},
		Shape:       core.RouteShape{Status: http.StatusCreated, Response: displaymodel.Priority{}},
		Scope:       routing.ScopeDeployment,
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, priorityInputRefusal, priorityIDHeldRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
