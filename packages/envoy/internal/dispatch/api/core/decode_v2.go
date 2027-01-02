package core

import (
	"errors"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (route ApiRoute) V2Bound() bool {
	return route.Version == ApiV2 && route.Decoded()
}

func (route ApiRoute) Decoded() bool {
	return route.Columns && !route.Undecoded
}

// QuerySchema is the keys of the route's query: compiled for the decoder, or named alone where Huma reads
// them, since Huma takes types that the decoder does not.
func (route ApiRoute) QuerySchema() (routing.QuerySchema, error) {
	if route.HumaReads {
		return routing.QueryKeys(reflect.TypeOf(route.Query)), nil
	}
	return CompileV2Query(route.Query)
}

func init() {
	maps.Copy(routing.ClosedSets, map[string][]string{
		"issue_status":     model.IssueStatuses,
		"ask_state":        pmdoc.AskStateChoices,
		"ask_state_or_all": slices.Concat(pmdoc.AskStateChoices, []string{asks.StateAll}),
		"all_or_ask_state": slices.Concat([]string{asks.StateAll}, pmdoc.AskStateChoices),
		"urgency":          pmdoc.AskUrgencyChoices,
		"urgency_filter":   slices.Concat(pmdoc.AskUrgencyChoices, []string{routing.QueryNone}),
		"held_reason":      model.HeldMessageReasons,
	})
}

func ReadBounded(r *http.Request, limit routing.BodyLimit) ([]byte, error) {
	data, err := io.ReadAll(http.MaxBytesReader(MaxBytesDiscarder{}, r.Body, limit.Bytes))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return nil, BodyLimitRefusal(limit)
	case err != nil:
		return nil, UnreadableBody(r, err)
	}
	return data, nil
}
