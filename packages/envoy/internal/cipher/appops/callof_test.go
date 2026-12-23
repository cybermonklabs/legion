package appops

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// TestAppOperationsRefuseACallThatLosesItsRepository: an operation the table marks as naming a
// repository, whose entry answers a Call that names none, is refused ErrRepositoryUnnamed, so no
// repository scope is skipped for want of the repository; the table's own getRepositoryInstallation
// names the one it was asked for. Named revert: answer the entry's Call as it came, and the planted
// entry's empty repository goes on to the route, which then holds no account to it.
func TestAppOperationsRefuseACallThatLosesItsRepository(t *testing.T) {
	t.Parallel()
	planted := map[string]operation{
		wire.AppOperationGetRepositoryInstallation: {
			takes:           []string{"owner", "repo"},
			namesRepository: true,
			call: func(body wire.AppOperationRequest) (Call, error) {
				return Call{Request: get("/repos/"+body.Owner+"/"+body.Repo+"/installation", nil)}, nil
			},
		},
	}
	body := wire.AppOperationRequest{Operation: wire.AppOperationGetRepositoryInstallation, Owner: "acme", Repo: "widgets"}
	if call, err := callOf(planted, body); !errors.Is(err, ErrRepositoryUnnamed) {
		t.Fatalf("a planted entry that names no repository = %+v, %v; want ErrRepositoryUnnamed", call, err)
	}
	call, err := CallOf(body)
	if err != nil || call.Repository != "acme/widgets" {
		t.Fatalf("the table's getRepositoryInstallation = %+v, %v; want the call naming acme/widgets", call, err)
	}
}

// TestAppOperationsMarkEveryOperationThatNamesARepository walks the operations table, building
// each operation's call from a body holding a value for each argument it takes. An operation that
// takes an owner or a repo, or whose request path is under /repos/, names a repository: the table
// must mark it namesRepository, and its call must carry acme/widgets, so the route holds an account
// to it. Any other must be unmarked. Named revert: drop getRepositoryInstallation's mark, and it
// is reported as naming a repository the table does not mark.
// If this test fails because it is brittle, delete it.
func TestAppOperationsMarkEveryOperationThatNamesARepository(t *testing.T) {
	t.Parallel()
	for name, op := range operations {
		body := wire.AppOperationRequest{Operation: name}
		for _, argument := range op.takes {
			switch argument {
			case "page":
				body.Page = 1
			case "per_page":
				body.PerPage = 1
			case "installation_id":
				body.InstallationID = 7
			case "owner":
				body.Owner = "acme"
			case "repo":
				body.Repo = "widgets"
			case "cursor":
				body.Cursor = "v1_8"
			case "delivery_id":
				body.DeliveryID = 9
			default:
				t.Fatalf("%s takes %q, which this walk gives no value", name, argument)
			}
		}
		call, err := op.call(body)
		if err != nil {
			t.Fatalf("%s with a value for each argument it takes = %v", name, err)
		}
		names := slices.Contains(op.takes, "owner") || slices.Contains(op.takes, "repo") || strings.HasPrefix(call.Request.Path, "/repos/")
		switch {
		case names && !op.namesRepository:
			t.Errorf("%s names a repository (takes %v, sends %s), and the table does not mark it namesRepository", name, op.takes, call.Request.Path)
		case names && call.Repository != "acme/widgets":
			t.Errorf("%s names acme/widgets, and its call carries %q", name, call.Repository)
		case !names && op.namesRepository:
			t.Errorf("%s names no repository, and the table marks it namesRepository", name)
		}
	}
}
