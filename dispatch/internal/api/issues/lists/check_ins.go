package lists

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	apiissues "github.com/cybermonklabs/legion/dispatch/internal/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func checkInFilterRefusal(filters IssueFiltersV2) error {
	switch {
	case filters.CheckIn == nil:
		return nil
	case !native.ValidNativeSessionID(*filters.CheckIn):
		return core.Errorf(apicode.InvalidInput, "check_in %q is no session id that Envoy routes: 1 to %d bytes of letters, digits, -, /, _ and =",
			*filters.CheckIn, native.NativeSessionIDMaxBytes)
	case filters.ChangedAfter != nil:
		return core.Errorf(apicode.InvalidQuery, "check_in takes no changed_after: when an issue's check-in goes to another session, "+
			"the issue leaves the filter and such a list never says so, and a reminder moves next_due_at without an event of the issue; "+
			"read the list with check_in alone")
	}
	return nil
}

func (s *Server) fillIssueListCheckIns(ctx context.Context, q core.Queryer, items []issueListItemV2) error {
	keys := make([]string, len(items))
	for index := range items {
		keys[index] = items[index].Key
	}
	views, err := apiissues.Of(s.Server).IssueCheckIns(ctx, q, keys)
	if err != nil {
		return err
	}
	for index := range items {
		if items[index].CheckIn, err = apiissues.CheckInMember(views, items[index].Key); err != nil {
			return err
		}
	}
	return nil
}
