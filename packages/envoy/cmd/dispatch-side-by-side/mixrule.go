package main

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

type exemption struct {
	Status int    `json:"status"`
	Code   string `json:"code"`
	Why    string `json:"why"`
}

var mixExempt = map[string]exemption{"GET /api/v2/issues/{key}/comments": {Status: http.StatusUnauthorized, Code: "NO_IDENTITY", Why: "planted"}}

func checkExempt(exempt map[string]exemption) error {
	for _, route := range slices.Sorted(maps.Keys(exempt)) {
		of := exempt[route]
		switch {
		case of.Status == http.StatusUnauthorized || of.Status == http.StatusForbidden:
			return fmt.Errorf("the exempt route %s names the answer %d %s: a refused credential does not show that its handler ran", route, of.Status, of.Code)
		case of.Status < http.StatusBadRequest || of.Code == "" || of.Why == "":
			return fmt.Errorf("the exempt route %s names no refusal of its handler's, with its status, its code and why the run cannot make a 2xx", route)
		}
	}
	return nil
}

type mixedRoute struct {
	Route    string         `json:"route"`
	Answered map[string]int `json:"answered"`
	Mixed    map[string]int `json:"mixed"`
	Exempt   *exemption     `json:"exempt,omitempty"`
	Shown    int            `json:"exempt_answers,omitempty"`
}

type mixReport struct {
	Mix       string             `json:"mix_sha256,omitempty"`
	Plan      string             `json:"plan_sha256,omitempty"`
	Routes    []mixedRoute       `json:"mixed_routes,omitempty"`
	Unreached []notCovered       `json:"unreached,omitempty"`
	Elsewhere []notCovered       `json:"mixed_elsewhere,omitempty"`
	Unmixed   []string           `json:"not_in_the_mix,omitempty"`
	Mixed     int                `json:"mix_routes,omitempty"`
	Planned   int                `json:"planned_routes,omitempty"`
	Dropped   sidebyside.LeftOut `json:"left_out_of_the_plan"`
}

// class is the class of the answer's status. A 101 that the client refuses opens no socket, so it is
// a class of its own.
func (got baseAnswer) class() string {
	class := fmt.Sprintf("%dxx", got.Status/100)
	if got.Refused {
		return "refused " + class
	}
	return class
}

func newMixReport(input []sidebyside.Mount, run *runLog, given *planned, exempt map[string]exemption) mixReport {
	if given == nil {
		return mixReport{}
	}
	r := mixReport{Mix: given.plan.Mix, Plan: given.sum, Mixed: given.plan.Mixed, Planned: len(given.plan.Routes), Dropped: given.plan.LeftOut}
	answered := map[string][]baseAnswer{}
	for at, request := range run.Requests {
		if request.Kind == sidebyside.KindMix && request.Setup == 0 && request.Sent() && at < len(run.Answered) {
			answered[request.Mount] = append(answered[request.Mount], run.Answered[at])
		}
	}
	served := map[string]bool{}
	for _, mount := range input {
		served[mount.Name()] = true
	}
	mixed := map[string]bool{}
	for _, route := range given.plan.Routes {
		name := route.Name()
		mixed[name] = true
		if !served[name] {
			why, known := sidebyside.MixedElsewhere[name]
			if !known {
				why = "it is none of the routes the run was given: the base mounts no such route, or --route leaves it out"
			}
			r.Elsewhere = append(r.Elsewhere, notCovered{What: name, Why: why})
			continue
		}
		of := mixedRoute{Route: name, Answered: map[string]int{}, Mixed: route.Statuses}
		for _, got := range answered[name] {
			of.Answered[got.class()]++
		}
		if exemption, exempted := exempt[name]; exempted {
			of.Exempt = &exemption
			for _, got := range answered[name] {
				if got.Status == exemption.Status && got.Code == exemption.Code {
					of.Shown++
				}
			}
			if of.Shown == 0 {
				r.Unreached = append(r.Unreached, notCovered{What: name, Why: fmt.Sprintf("it is exempt by the answer %d %s, which none of its %d planned requests got: %s",
					exemption.Status, exemption.Code, len(answered[name]), classesSaid(of.Answered))})
			}
		} else if class := missedClass(route.Statuses, of.Answered); class != "" {
			r.Unreached = append(r.Unreached, notCovered{What: name, Why: fmt.Sprintf("the mix holds %s answers of it, and the base answered none of its %d planned requests so: %s",
				class, len(answered[name]), classesSaid(of.Answered))})
		}
		r.Routes = append(r.Routes, of)
	}
	for _, mount := range input {
		if !mixed[mount.Name()] && !mount.Hook {
			r.Unmixed = append(r.Unmixed, mount.Name())
		}
	}
	return r
}

// A socket's success is 101. A route of which the mix holds both classes must be answered with both.
func missedClass(mixed, answered map[string]int) string {
	for _, class := range []string{"1xx", "2xx"} {
		if mixed[class] > 0 && answered[class] == 0 {
			return class
		}
	}
	return ""
}

func classesSaid(counts map[string]int) string {
	if len(counts) == 0 {
		return "none was sent"
	}
	var said []string
	for _, class := range slices.Sorted(maps.Keys(counts)) {
		said = append(said, fmt.Sprintf("%s %d", class, counts[class]))
	}
	return strings.Join(said, ", ")
}

func (r mixReport) sections(line func(format string, args ...any)) {
	if r.Mix == "" {
		line("")
		line("No request was built from a mix: the run was given no --plan.")
		return
	}
	line("")
	line("## Requests built from the mix")
	line("")
	line("Mix sha256 `%s`, plan sha256 `%s`. The plan holds %d of the mix's %d routes, %d of them served here.", r.Mix, r.Plan, r.Planned, r.Mixed, len(r.Routes))
	line("")
	line("It leaves out %s. They are counted and not named, since such a text can be a production value.", leftOutSaid(r.Dropped))
	if len(r.Unreached) > 0 {
		line("")
		line("**%d routes of the mix were not reached: none of their requests shows that the handler ran.**", len(r.Unreached))
		line("")
		for _, route := range r.Unreached {
			line("- %s: %s", route.What, route.Why)
		}
	}
	line("")
	line("| Route | The base's answers | Exempt by |")
	line("|---|---|---|")
	for _, route := range r.Routes {
		exempt := ""
		if route.Exempt != nil {
			exempt = fmt.Sprintf("%d %s, got by %d: %s", route.Exempt.Status, route.Exempt.Code, route.Shown, route.Exempt.Why)
		}
		line("| %s | %s | %s |", route.Route, classesSaid(route.Answered), exempt)
	}
	line("")
	line("Routes of the mix the run sends nothing (%d):", len(r.Elsewhere))
	line("")
	for _, route := range r.Elsewhere {
		line("- %s: %s", route.What, route.Why)
	}
	line("")
	line("Routes the mix does not hold, which got no request built from it (%d): %s", len(r.Unmixed), strings.Join(r.Unmixed, ", "))
}
