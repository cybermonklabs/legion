// Package people declares the operations on the people who have signed in to a Dispatch. They belong to no project.
package people

import (
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	_ "github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("people", routing.Policy{Resource: "people", Versions: routing.OnlyV2})

// Pages finds the pages of the list. An email never changes, so its order is fixed.
var Pages = resource.PagedBy(keyset.Order{Name: "email", Fixed: true, Columns: []keyset.Column{{SQL: "email", Type: keyset.Text}}})

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/people",
		Description: fmt.Sprintf("Everyone who has signed in, in the order of their lowercase emails: whom an issue can be assigned to, and "+
			"the directory of people. An administrator (DISPATCH_ADMINS) who is signed in at their browser also reads each person's "+
			"member_kind, and left_out names it for every other caller. A limited member reads no list (403 RESTRICTED_MEMBER). A stored name "+
			"keeps at most %d Unicode code points after control characters and invisible format characters other than the zero-width joiner "+
			"and non-joiner are removed, and a later sign-in without a name keeps it. A person's place never changes, so the pages hold each "+
			"one who stays exactly once.", model.MaxPersonNameRunes),
	},
	Policy: routing.Policy{
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightOpenOnly,
		Kind:     routing.KindCollection,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		List:     resource.Bounds,
		Orders:   Pages.Orders(),
		Refusals: Pages.Refusals(),
	},
})

type ListInput struct {
	routing.Chain
	resource.TokenPage
}

type ListAnswer struct{ Body People }

type People struct {
	dispatchwire.List[Person]
	LeftOut []string `json:"left_out" nullable:"false" enum:"member_kind" doc:"What the caller may not see, which no person of the page holds."`
}

type Person struct {
	Email      string           `json:"email"`
	Name       *string          `json:"name" doc:"null until a sign-in gives a name."`
	MemberKind model.MemberKind `json:"member_kind,omitempty" enum:"full,restricted" doc:"full sees every public project and each private one whose list names them. restricted sees only the projects whose lists name them."`
}

// Place is where the person stands in the order of the list.
func (p Person) Place() keyset.Place { return keyset.Place{keyset.TextValue(p.Email)} }
