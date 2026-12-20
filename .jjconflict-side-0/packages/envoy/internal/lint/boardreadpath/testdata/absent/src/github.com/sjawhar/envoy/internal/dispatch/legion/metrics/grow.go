package metrics

// IssueFacts is one issue's facts.
type IssueFacts struct {
	WorkHours float64
}

// Grown no longer makes a length of time.
func (f IssueFacts) Grown() IssueFacts { return f }
