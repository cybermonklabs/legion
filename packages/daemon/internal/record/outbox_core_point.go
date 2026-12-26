package record

import "fmt"

type CorePoint struct {
	Core       string        `json:"core"`
	Project    string        `json:"project"`
	ID         int64         `json:"id"`
	Due        int64         `json:"due"`
	Obligation ObligationRef `json:"obligation"`
	Point      string        `json:"point"`
}

func (CorePoint) OutboxKind() OutboxKind { return OutboxKindCorePoint }

func (p CorePoint) validate() error {
	if p.Core == "" || p.Project == "" || p.ID <= 0 || p.Due < 0 {
		return fmt.Errorf("a core point requires its core, its project, a positive id and a due time at or after 0")
	}
	if err := p.Obligation.validate(); err != nil {
		return err
	}
	switch p.Point {
	case "work", "alert", "outage":
	default:
		return fmt.Errorf("a core point's point is %q, want work, alert or outage", p.Point)
	}
	return nil
}
