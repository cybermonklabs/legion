package activityexperiment

import "time"

const (
	fewHeldOut   = "The held-out fit needs at least three held-out experiments with 20 or more judged pairs each."
	lowDetection = "The held-out calibration detected fewer than half of the doubled values."
	falseAlarms  = "A held-out experiment exceeded the 5% false-alarm limit."
)

type calibrationKey struct {
	measure string
	form    string
	hours   int
}

var calibration = map[calibrationKey]string{
	{"merged_pulls_per_agent_hour", "before_after", 4}:    fewHeldOut,
	{"merged_pulls_per_agent_hour", "before_after", 8}:    fewHeldOut,
	{"merged_pulls_per_agent_hour", "before_after", 12}:   fewHeldOut,
	{"merged_pulls_per_agent_hour", "before_after", 16}:   fewHeldOut,
	{"merged_pulls_per_agent_hour", "before_after", 20}:   fewHeldOut,
	{"merged_pulls_per_agent_hour", "before_after", 24}:   fewHeldOut,
	{"merged_pulls_per_agent_hour", "two_selections", 4}:  falseAlarms,
	{"merged_pulls_per_agent_hour", "two_selections", 8}:  lowDetection,
	{"merged_pulls_per_agent_hour", "two_selections", 12}: lowDetection,
	{"merged_pulls_per_agent_hour", "two_selections", 16}: lowDetection,
	{"merged_pulls_per_agent_hour", "two_selections", 20}: fewHeldOut,
	{"merged_pulls_per_agent_hour", "two_selections", 24}: fewHeldOut,
	{"part_share:waiting", "before_after", 4}:             fewHeldOut,
	{"part_share:waiting", "before_after", 8}:             fewHeldOut,
	{"part_share:waiting", "before_after", 12}:            fewHeldOut,
	{"part_share:waiting", "before_after", 16}:            fewHeldOut,
	{"part_share:waiting", "before_after", 20}:            fewHeldOut,
	{"part_share:waiting", "two_selections", 4}:           lowDetection,
	{"part_share:waiting", "two_selections", 8}:           fewHeldOut,
	{"part_share:waiting", "two_selections", 12}:          fewHeldOut,
	{"part_share:waiting", "two_selections", 16}:          fewHeldOut,
	{"part_share:waiting", "two_selections", 20}:          fewHeldOut,
	{"part_share:work", "before_after", 4}:                fewHeldOut,
	{"part_share:work", "before_after", 8}:                fewHeldOut,
	{"part_share:work", "before_after", 12}:               fewHeldOut,
	{"part_share:work", "before_after", 16}:               fewHeldOut,
	{"part_share:work", "before_after", 20}:               fewHeldOut,
	{"part_share:work", "two_selections", 4}:              lowDetection,
	{"part_share:work", "two_selections", 8}:              fewHeldOut,
	{"part_share:work", "two_selections", 12}:             fewHeldOut,
	{"part_share:work", "two_selections", 16}:             fewHeldOut,
	{"part_share:work", "two_selections", 20}:             fewHeldOut,
	{"role_share:implementer", "before_after", 4}:         fewHeldOut,
	{"role_share:implementer", "before_after", 8}:         fewHeldOut,
	{"role_share:implementer", "before_after", 12}:        fewHeldOut,
	{"role_share:implementer", "before_after", 16}:        fewHeldOut,
	{"role_share:implementer", "before_after", 20}:        fewHeldOut,
	{"role_share:implementer", "two_selections", 4}:       lowDetection,
	{"role_share:implementer", "two_selections", 8}:       fewHeldOut,
	{"role_share:implementer", "two_selections", 12}:      fewHeldOut,
	{"role_share:implementer", "two_selections", 16}:      fewHeldOut,
	{"role_share:implementer", "two_selections", 20}:      fewHeldOut,
	{"tool_share:tool:eval", "before_after", 4}:           fewHeldOut,
	{"tool_share:tool:eval", "before_after", 8}:           fewHeldOut,
	{"tool_share:tool:eval", "before_after", 12}:          fewHeldOut,
	{"tool_share:tool:eval", "before_after", 16}:          fewHeldOut,
	{"tool_share:tool:eval", "before_after", 20}:          fewHeldOut,
	{"tool_share:tool:eval", "two_selections", 4}:         lowDetection,
	{"tool_share:tool:eval", "two_selections", 8}:         fewHeldOut,
	{"tool_share:tool:eval", "two_selections", 12}:        fewHeldOut,
	{"tool_share:tool:eval", "two_selections", 16}:        fewHeldOut,
	{"tool_share:tool:eval", "two_selections", 20}:        fewHeldOut,
}

func calibrationReason(measure, form string, length time.Duration) string {
	if length%time.Hour != 0 {
		return noRecord
	}
	if reason, ok := calibration[calibrationKey{measure, form, int(length / time.Hour)}]; ok {
		return reason
	}
	return noRecord
}
