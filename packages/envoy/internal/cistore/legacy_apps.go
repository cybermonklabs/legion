package cistore

import (
	"cmp"
	"slices"
	"strconv"
)

func appIDNumber(app string) uint64 {
	id, _ := strconv.ParseUint(app, 10, 64)
	return id
}

// AppRun keeps the existing per-App wire shape for other Dispatch and listener replicas.
type AppRun struct {
	CheckRunID   checkRunID `json:"check_run_id"`
	Status       string     `json:"status"`
	Conclusion   string     `json:"conclusion"`
	ObservedAt   string     `json:"observed_at"`
	Verification bool       `json:"verification,omitempty"`
}

func (c Check) appRun() AppRun {
	return AppRun{CheckRunID: c.CheckRunID, Status: c.Status, Conclusion: c.Conclusion, ObservedAt: c.ObservedAt, Verification: c.own() == markVerification}
}

func (s *State) verificationDecisions(name string) map[string]AppRun {
	decisions := map[string]AppRun{}
	for app, run := range s.ChecksByApp[name] {
		if run.Verification && run.Status == "completed" {
			decisions[app] = AppRun{CheckRunID: run.CheckRunID, Conclusion: run.Conclusion}
		}
	}
	return decisions
}

func appRunTakes(next, current AppRun) bool {
	if next.CheckRunID != current.CheckRunID {
		return next.CheckRunID > current.CheckRunID
	}
	return next != current && observationMayReplace(next.ObservedAt, current.ObservedAt, next.Status, current.Status)
}

func (s *State) keepLegacyApp(name, app string, run AppRun) bool {
	own := s.Checks[name]
	if app == "" || app == own.AppID || run.CheckRunID == own.CheckRunID || !appRunTakes(run, s.ChecksByApp[name][app]) {
		return false
	}
	if s.ChecksByApp == nil {
		s.ChecksByApp = make(map[string]map[string]AppRun)
	}
	if s.ChecksByApp[name] == nil {
		s.ChecksByApp[name] = make(map[string]AppRun)
	}
	s.ChecksByApp[name][app] = run
	return true
}

func (s *State) reconcileLegacyApps(name string, before Check) bool {
	own := s.Checks[name]
	runs := s.ChecksByApp[name]
	changed := false
	for app, run := range runs {
		if app == own.AppID || run.CheckRunID == own.CheckRunID {
			delete(runs, app)
			changed = true
		}
	}
	changed = s.keepLegacyApp(name, before.AppID, before.appRun()) || changed
	for _, run := range s.Runs[name] {
		changed = s.keepLegacyApp(name, run.AppID, run.appRun()) || changed
	}
	if len(s.ChecksByApp[name]) == 0 {
		delete(s.ChecksByApp, name)
	}
	return changed
}

func (s State) summaryAppRuns(primary []CheckRunRef) []CheckRunRef {
	if len(s.ChecksByApp) == 0 {
		return nil
	}
	out := slices.Clone(primary)
	for name, apps := range s.ChecksByApp {
		for app, run := range apps {
			id, err := strconv.ParseUint(app, 10, 64)
			if err == nil && id > 0 && run.CheckRunID > 0 {
				out = append(out, CheckRunRef{Name: name, ID: uint64(run.CheckRunID), Conclusion: run.Conclusion, Status: openStatus(run.Status), AppID: id})
			}
		}
	}
	if len(out) == len(primary) {
		return nil
	}
	slices.SortFunc(out, func(a, b CheckRunRef) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.AppID, b.AppID)) })
	return out
}
