package issues

import (
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

// PlanFacts is what the plans and the runs of one issue say of its work, as a row of
// GET /api/v2/issues?include=plan_facts holds it: every plan selection its runs recorded (Plans,
// newest first: the selections of its newest run's plan, then those of each older run's, each
// version as it was written, [] for none), the rating of each of its retros in the order they
// ran, the earliest start and the latest end of its runs (each null where no run holds one), its
// count of runs (Attempts: its step records and its task attempts, an attempt that both hold
// counted once), its count of those runs of kind step that failed (Failures: a step record whose
// result is failed, or a task attempt whose report Dispatch decided as fail), the experiment a
// draw put it in and the variant it drew there, as the step records of its newest run name them
// (each null where they name none), and its count of fixes, the runs that name a fix_check.
// SetModelSteps counts its step records that name an agent against their set model.
type PlanFacts struct {
	Plans         []report.PlanRecord `json:"plans"`
	Ratings       []PlanRating        `json:"ratings"`
	StartedAt     *time.Time          `json:"started_at"`
	EndedAt       *time.Time          `json:"ended_at"`
	Attempts      int                 `json:"attempts"`
	Failures      int                 `json:"failures"`
	Experiment    *string             `json:"experiment"`
	Variant       *string             `json:"variant"`
	SetModelSteps SetModelSteps       `json:"set_model_steps"`
	Fixes         int                 `json:"fixes"`
}

// PlanRating is the rating of one retro of an issue: the rating, 1 to 5, the agent that did the
// retro gave the plan, its reason, the retro's step record and the moment it ended, null where its
// end never reached Dispatch.
type PlanRating struct {
	Rating  int        `json:"rating"`
	Reason  string     `json:"reason"`
	StepID  string     `json:"step_id"`
	EndedAt *time.Time `json:"ended_at"`
}

// SetModelSteps counts the step records of one issue that name an agent, each record in one count.
// On counts a record that names its set model, knows its answers and names no other model, []
// included. Off counts a record that names its set model, knows its answers and names another
// model. Unknown counts every other record.
type SetModelSteps struct {
	On      int `json:"on"`
	Off     int `json:"off"`
	Unknown int `json:"unknown"`
}
