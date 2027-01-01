package core

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const AttemptVisibility = `(select arg from attempt_visibility)`

var WithheldAttemptsSQL = `
		with attempt_visibility as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg),
		withheld as materialized (
			select m.id from messages m
			where m.id = any($1::uuid[]) and ` + access.ViewerFlag(AttemptVisibility, "private") + ` and not ` + access.AttemptClause("m", AttemptVisibility) + `
		)
	`

// AttemptsWithheld tells whether the caller gets the attempts of the message id only as they were committed
// (access.AttemptClause).
func AttemptsWithheld(ctx context.Context, q Queryer, id string) (bool, error) {
	defer AuthTimeOf(ctx).Span()()
	credential, err := CredentialArgumentIn(ctx)
	if err != nil {
		return false, err
	}
	var withheld bool
	var reader []byte
	if err := q.QueryRow(ctx, WithheldAttemptsSQL+`select exists (select 1 from withheld), `+AttemptVisibility, []string{id}, credential).Scan(&withheld, &reader); err != nil {
		return false, err
	}
	return withheld, access.KeepArgument(ctx, reader)
}

// AttemptsAsCommitted is what the writer of a message knew of its attempts when the message was stored. It tells nothing of the
// agent that it went to, not even whether there is one.
func AttemptsAsCommitted(deliveries []model.MessageDelivery) []model.MessageDelivery {
	if len(deliveries) == 0 {
		return deliveries
	}
	first := deliveries[0]
	return []model.MessageDelivery{{
		MessageID: first.MessageID, Attempt: first.Attempt, Delivery: first.Delivery, State: model.DeliveryStatePending,
		CreatedAt: first.CreatedAt, RequestedBy: first.RequestedBy,
	}}
}
