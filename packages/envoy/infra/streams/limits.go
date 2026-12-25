package streams

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

// Ledger is the hold journal's record of the limits held commands set on each store
// (holdrecord.StoreLimits), as the command's own hold holds it. A command that sets limits intends
// them before its first update and records them applied once the hub has confirmed them, so a run
// cut between the two leaves the record no lower.
type Ledger interface {
	Limits(ctx context.Context) (map[string]holdrecord.StoreLimits, error)
	Intend(ctx context.Context, limits map[string]holdrecord.Limits) error
	Applied(ctx context.Context, limits map[string]holdrecord.Limits) error
}

// LimitsOf are the limits config sets.
func LimitsOf(config nats.StreamConfig) holdrecord.Limits {
	return holdrecord.Limits{
		MaxBytes:          config.MaxBytes,
		MaxMsgs:           config.MaxMsgs,
		MaxMsgsPerSubject: config.MaxMsgsPerSubject,
		MaxAge:            config.MaxAge,
		MaxMsgSize:        int64(config.MaxMsgSize),
		Replicas:          int64(config.Replicas),
	}
}

// DeclaredLimits are the limits stream's declaration sets: its configuration's, and no max_msg_size
// where the row's is owed, since update then keeps whatever the hub holds.
func DeclaredLimits(stream streamset.Stream) holdrecord.Limits {
	limits := LimitsOf(stream.Config)
	if stream.Row != nil && stream.Row.MaxMsgSizeOwed != nil {
		limits.MaxMsgSize = 0
	}
	return limits
}

func lowers(target, current int64) bool {
	return target > 0 && (current <= 0 || current > target)
}

func limitText(limit int64) string {
	if limit <= 0 {
		return fmt.Sprintf("%d (no limit)", limit)
	}
	return fmt.Sprint(limit)
}

func ageText(age int64) string {
	if age <= 0 {
		return time.Duration(age).String() + " (no limit)"
	}
	return time.Duration(age).String()
}

var limitFields = []struct {
	name string
	of   func(holdrecord.Limits) int64
	text func(int64) string
}{
	{"max_bytes", func(l holdrecord.Limits) int64 { return l.MaxBytes }, limitText},
	{"max_msgs", func(l holdrecord.Limits) int64 { return l.MaxMsgs }, limitText},
	{"max_msgs_per_subject", func(l holdrecord.Limits) int64 { return l.MaxMsgsPerSubject }, limitText},
	{"max_age", func(l holdrecord.Limits) int64 { return int64(l.MaxAge) }, ageText},
	{"max_msg_size", func(l holdrecord.Limits) int64 { return l.MaxMsgSize }, limitText},
	{"num_replicas", func(l holdrecord.Limits) int64 { return l.Replicas }, limitText},
}

// loweredDeclarations reads no configuration from the hub, since a server that has not applied the
// newest update answers an older, lower limit.
func loweredDeclarations(declared []streamset.Stream, present map[string]bool, ledger map[string]holdrecord.StoreLimits) []Finding {
	var lowered []Finding
	for _, stream := range declared {
		if stream.Transient || !present[stream.Name] {
			continue
		}
		want, record := DeclaredLimits(stream), ledger[stream.Name]
		last := record.Last()
		for _, field := range limitFields {
			target, current := field.of(want), field.of(last)
			if !lowers(target, current) {
				continue
			}
			hub, route := field.text(current), "run `envoy-infra streams lower`"
			known := "the last the hold journals record is " + hub
			if _, ok := settable[field.name]; !ok {
				route = "no held command lowers it, since a lower one deletes stored messages"
			}
			if record.Applied == nil {
				hub, known, route = "no recorded limit", "the hold journals record no applied limit of this store", "run `envoy-infra streams lower`"
			}
			what := fmt.Sprintf("%s: its declaration sets %s, and %s: streams update lowers no limit; %s", field.name, field.text(target), known, route)
			lowered = append(lowered, Finding{Stream: stream.Name, What: what, Err: &reconcile.Refusal{
				Difference: reconcile.Difference{Stream: stream.Name, Field: field.name, Declared: field.text(target), Deployed: hub}, Reason: what}})
		}
	}
	return lowered
}
