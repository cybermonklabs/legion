package record

import "fmt"

type CoreOutage struct {
	Project    string         `json:"project"`
	Action     string         `json:"action"`
	Item       int64          `json:"item"`
	Effect     int64          `json:"effect"`
	Obligation *ObligationRef `json:"obligation,omitempty"`
	LastError  string         `json:"lastError,omitempty"`
}

func (CoreOutage) OutboxKind() OutboxKind { return OutboxKindCoreOutage }

func (o CoreOutage) validate() error {
	if o.Project == "" || o.Item <= 0 || o.Effect <= 0 {
		return fmt.Errorf("a core outage carrier requires its project and a positive item and effect")
	}
	switch o.Action {
	case "join":
		if o.Obligation == nil {
			return fmt.Errorf("a core outage join requires its obligation")
		}
		if err := o.Obligation.validate(); err != nil {
			return err
		}
	case "end":
		if o.Obligation != nil || o.LastError != "" {
			return fmt.Errorf("a core outage end carries no obligation and no last error")
		}
	default:
		return fmt.Errorf("a core outage carrier's action is %q, want join or end", o.Action)
	}
	return nil
}
