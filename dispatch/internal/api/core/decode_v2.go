package core

import (
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/dispatch/internal/asks"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
)

func (route ApiRoute) V2Bound() bool {
	return route.Version == ApiV2 && route.Decoded()
}

func (route ApiRoute) Decoded() bool {
	return route.Columns && !route.Undecoded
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
