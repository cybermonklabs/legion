package envoybus

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// CIPurgeOperator is the connection `envoy-dispatch ci-purge` makes as the deployment's operator,
// with the operator's token and inbox prefix and never with Dispatch's own credential. Its grant
// can read the CI copy stream's messages and purge them only under a writer hold.
type CIPurgeOperator struct {
	operator *bus.CIPurgeOperator
}

// CIPurgeGap is the range of CI copies a purge removes that the CI intake may not have read.
type CIPurgeGap struct {
	First, Last uint64
	From        time.Time
}

// CIPurgePlan is what one inspection of the CI copy stream and its consumer found. Cutoff is
// exclusive, and a nil Gap means that the intake acknowledged every copy below it.
type CIPurgePlan struct {
	Epoch           int64
	Cutoff          uint64
	At              time.Time
	ConsumerCreated time.Time
	Gap             *CIPurgeGap
}

// ConnectCIPurgeOperator opens the operator's connection and answers the error of a hub that it
// cannot reach. It requires a token and an inbox prefix.
func ConnectCIPurgeOperator(urls []string, token, inboxPrefix string) (*CIPurgeOperator, error) {
	operator, err := bus.ConnectCIPurgeOperator(urls, token, inboxPrefix)
	if err != nil {
		return nil, err
	}
	return &CIPurgeOperator{operator: operator}, nil
}

// Close closes the operator's connection.
func (o *CIPurgeOperator) Close() { o.operator.Close() }

// InspectCIPurge plans a purge below cutoff, or of every copy the stream holds where cutoff is
// zero. It changes nothing.
func (o *CIPurgeOperator) InspectCIPurge(ctx context.Context, cutoff uint64) (CIPurgePlan, error) {
	found, err := o.operator.InspectCIPurge(ctx, cutoff)
	if err != nil {
		return CIPurgePlan{}, err
	}
	plan := CIPurgePlan{Epoch: found.Epoch, Cutoff: found.Cutoff, At: found.At, ConsumerCreated: found.ConsumerCreated}
	if found.Gap != nil {
		plan.Gap = new(CIPurgeGap(*found.Gap))
	}
	return plan, nil
}

// CheckCIPurgePlan refuses a plan whose stream or consumer was replaced since its inspection.
func (o *CIPurgeOperator) CheckCIPurgePlan(ctx context.Context, plan CIPurgePlan) error {
	return o.operator.CheckCIPurgePlan(ctx, bus.CIPurgePlan{Epoch: plan.Epoch, ConsumerCreated: plan.ConsumerCreated})
}

// PurgeCIThrough deletes the CI copies below cutoff.
func (o *CIPurgeOperator) PurgeCIThrough(ctx context.Context, cutoff uint64) error {
	return o.operator.PurgeCIThrough(ctx, cutoff)
}
