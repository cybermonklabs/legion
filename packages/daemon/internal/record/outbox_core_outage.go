package record

import (
	"fmt"
	"slices"
)

// CoreOutage is the daemon's durable carrier of one composed-core outage obligation: the workflow
// core's composed runner enqueues it inside the apply's transaction (it cannot make a blocking
// Dispatch call under the fact lock), and the outbox's executor then opens or closes the project's
// one outage issue through the dedicated Dispatch route. It retries a transient failure, waits while
// the router answers the route is not there, ends the row on Dispatch's refusal for good, and leaves
// the row unspent where the project names no default assignee. It is keyed, with every other
// write of the same obligation, by (Project, Item, Effect): the stable idempotency key
// core-outage:<project>:<item>:<effect> the route recovers a lost answer under.
//
// Action is "join" or "end". A join carries the obligation it adds and the last start error the
// item's issue records; an end carries neither (Obligation nil, LastError ""). Item is the core's
// project-scoped outage item, which gathers the obligations of one outage onto one issue, and
// Effect is the core effect id that raised this join or end, the per-write idempotency key.
type CoreOutage struct {
	Project    string         `json:"project"`
	Action     string         `json:"action"`
	Item       int64          `json:"item"`
	Effect     int64          `json:"effect"`
	Obligation *ObligationRef `json:"obligation,omitempty"`
	LastError  string         `json:"lastError,omitempty"`
}

func (CoreOutage) OutboxKind() OutboxKind { return OutboxKindCoreOutage }

// coreOutageActions is every action a core_outage row carries, which CoreOutage.validate and the
// predicate of readable rows (enumeratedFields) both read.
var coreOutageActions = []string{"join", "end"}

// validate is the row's own check, which validateOutboxPayload runs: a join names its obligation
// and no "end" does, the identity is complete and positive, and the action is one of the two.
func (o CoreOutage) validate() error {
	if o.Project == "" || o.Item <= 0 || o.Effect <= 0 {
		return fmt.Errorf("a core outage carrier requires its project and a positive item and effect")
	}
	if !slices.Contains(coreOutageActions, o.Action) {
		return fmt.Errorf("a core outage carrier's action is %q, want join or end", o.Action)
	}
	if o.Action == "join" {
		if o.Obligation == nil {
			return fmt.Errorf("a core outage join requires its obligation")
		}
		return o.Obligation.validate()
	}
	if o.Obligation != nil || o.LastError != "" {
		return fmt.Errorf("a core outage end carries no obligation and no last error")
	}
	return nil
}
