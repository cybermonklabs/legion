package requestkit

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func BodyNamesDeliveredParty(body []text.Located) bool {
	var parties threads.Parties
	_, unroutable := threads.ReadParties(&parties, map[string]struct{}{}, body)
	return unroutable || len(parties.Targets) > 0
}

func DelegationInputOf[T any](data []byte) (any, error) {
	var input T
	if err := json.Unmarshal(data, &input); err != nil {
		return nil, core.Errorf(apicode.InvalidJSON, "invalid JSON body")
	}
	return input, nil
}

type DelegatedDelivery struct {
	Comment string  `json:"-" dispatch:"private"`
	Target  string  `json:"-" dispatch:"private"`
	Attempt int     `json:"-" dispatch:"private"`
	Session *string `json:"-" dispatch:"private"`
	State   string  `json:"-" dispatch:"private"`
}

func DelegatedTargetOutside(ctx context.Context, q core.Queryer, lookup func(context.Context, core.Queryer, string) (string, bool, error), covers, id string) error {
	project, _, err := lookup(ctx, q, id)
	if err != nil {
		return err
	}
	if covers == "" || project == "" || project != covers {
		return core.DelegationRefusal("a referenced target does not resolve within the delegated project")
	}
	return nil
}
