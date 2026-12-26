package fanoutcmd

import (
	"errors"
	"fmt"
	"net/http"
)

type refusal string

const (
	malformedTarget refusal = "malformed_target"
	noCredential    refusal = "no_credential"
)

type checkReadReport struct {
	Mode   string          `json:"mode"`
	Target string          `json:"target"`
	OK     bool            `json:"ok"`
	Error  refusal         `json:"error,omitempty"`
	Steps  []checkReadStep `json:"steps"`
}

type checkReadStep struct {
	Name       string `json:"name"`
	OK         bool   `json:"ok"`
	HTTPStatus int    `json:"http_status,omitempty"`
	Error      string `json:"error,omitempty"`
	Skipped    bool   `json:"skipped,omitempty"`
}

type clusterOutcome interface{ clusterOutcome() }

type stepOutcome interface{ stepOutcome() }

type labelOutcome interface{ labelOutcome() }

type clusterAnswered struct {
	status       int
	endpoint, ca bool
}

type answered struct {
	status         int
	probeForbidden bool
}

type noAnswer struct{ err string }

type skipped struct{}

type checked struct{ ok bool }

func (clusterAnswered) clusterOutcome() {}
func (noAnswer) clusterOutcome()        {}
func (answered) stepOutcome()           {}
func (noAnswer) stepOutcome()           {}
func (skipped) stepOutcome()            {}
func (checked) labelOutcome()           {}
func (skipped) labelOutcome()           {}

func clusterPasses(o clusterOutcome) bool {
	a, ok := o.(clusterAnswered)
	return ok && a.status == http.StatusOK && a.endpoint && a.ca
}

func deploymentPasses(o stepOutcome) bool {
	a, ok := o.(answered)
	return ok && a.status == http.StatusOK
}

func refusalPasses(o stepOutcome) bool {
	a, ok := o.(answered)
	return ok && a.status == http.StatusForbidden && a.probeForbidden
}

func checkReadRefused(target string, reason refusal) checkReadReport {
	return checkReadReport{Mode: "check-read", Target: target, Error: reason, Steps: []checkReadStep{}}
}

func checkReadDone(target string, cluster clusterOutcome, deployment stepOutcome, label labelOutcome, refused stepOutcome) (checkReadReport, error) {
	clusterStep, err := clusterStepOf(cluster)
	if err != nil {
		return checkReadReport{}, err
	}
	deploymentStep, err := requestStep("get_deployment", deployment, clusterStep.OK, deploymentPasses)
	if err != nil {
		return checkReadReport{}, err
	}
	labelStep, err := labelStepOf(label, deploymentStep.OK)
	if err != nil {
		return checkReadReport{}, err
	}
	refusedStep, err := requestStep("other_refused", refused, clusterStep.OK, refusalPasses)
	if err != nil {
		return checkReadReport{}, err
	}
	steps := []checkReadStep{clusterStep, deploymentStep, labelStep, refusedStep}
	ok := true
	for _, step := range steps {
		ok = ok && step.OK
	}
	return checkReadReport{Mode: "check-read", Target: target, OK: ok, Steps: steps}, nil
}

func clusterStepOf(outcome clusterOutcome) (checkReadStep, error) {
	step := checkReadStep{Name: "get_cluster"}
	switch o := outcome.(type) {
	case clusterAnswered:
		if !isHTTPStatus(o.status) {
			return step, fmt.Errorf("get_cluster's answer has no HTTP status: %d", o.status)
		}
		step.OK, step.HTTPStatus = clusterPasses(o), o.status
	case noAnswer:
		if o.err == "" {
			return step, errors.New("get_cluster got no answer and has no error text")
		}
		step.Error = o.err
	default:
		return step, errors.New("get_cluster has no outcome")
	}
	return step, nil
}

func requestStep(name string, outcome stepOutcome, prerequisite bool, passes func(stepOutcome) bool) (checkReadStep, error) {
	step := checkReadStep{Name: name}
	if outcome == nil {
		return step, fmt.Errorf("%s has no outcome", name)
	}
	_, isSkipped := outcome.(skipped)
	if err := ranByItsPrerequisite(name, !isSkipped, prerequisite); err != nil {
		return step, err
	}
	switch o := outcome.(type) {
	case skipped:
		step.Skipped = true
	case answered:
		if !isHTTPStatus(o.status) {
			return step, fmt.Errorf("%s's answer has no HTTP status: %d", name, o.status)
		}
		if o.probeForbidden && o.status != http.StatusForbidden {
			return step, fmt.Errorf("%s's answer has a Forbidden body on status %d", name, o.status)
		}
		step.OK, step.HTTPStatus = passes(o), o.status
	case noAnswer:
		if o.err == "" {
			return step, fmt.Errorf("%s got no answer and has no error text", name)
		}
		step.Error = o.err
	}
	return step, nil
}

func labelStepOf(outcome labelOutcome, prerequisite bool) (checkReadStep, error) {
	step := checkReadStep{Name: "label"}
	switch o := outcome.(type) {
	case skipped:
		step.Skipped = true
	case checked:
		step.OK = o.ok
	default:
		return step, errors.New("label has no outcome")
	}
	return step, ranByItsPrerequisite(step.Name, !step.Skipped, prerequisite)
}

func ranByItsPrerequisite(name string, ran, prerequisite bool) error {
	switch {
	case ran && !prerequisite:
		return fmt.Errorf("%s ran after its prerequisite failed", name)
	case !ran && prerequisite:
		return fmt.Errorf("%s is skipped after its prerequisite passed", name)
	}
	return nil
}

func isHTTPStatus(status int) bool {
	return status >= 100 && status <= 599
}

func (r checkReadReport) exitCode() int {
	switch {
	case r.Error != "":
		return 2
	case r.OK:
		return 0
	}
	return 1
}
