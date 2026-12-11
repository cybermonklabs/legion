package metrics

import (
	"regexp"
	"slices"
)

type GitHubAnswer struct {
	Installation Installation
	App          GitHubApp
	Caller       GitHubCaller
	Bucket       GitHubBucket
	Status       int
	ContentWrite bool
}

var installationID = regexp.MustCompile(`^\d{1,12}$`)

// installationLabel reserves four exact installation IDs and two fallback
// values. The mapping is shared by request counts and rate gauges.
func (r *Registry) installationLabel(value Installation) string {
	if value == "" || value == "none" {
		return "none"
	}
	if value == "other" {
		return "other"
	}
	if !installationID.MatchString(string(value)) {
		r.refuseLabel("installation", string(value))
		return "other"
	}
	r.installationMu.Lock()
	defer r.installationMu.Unlock()
	if _, ok := r.installations[value]; ok {
		return string(value)
	}
	if len(r.installations) >= r.installationLimit {
		return "other"
	}
	if r.installations == nil {
		r.installations = make(map[Installation]struct{}, r.installationLimit)
	}
	r.installations[value] = struct{}{}
	return string(value)
}

func (r *Registry) GitHubAnswered(a GitHubAnswer) {
	if r == nil || r.registry == nil {
		return
	}
	installation := r.installationLabel(a.Installation)
	if !slices.Contains(r.sets.Apps, string(a.App)) {
		a.App = "other"
	}
	if !slices.Contains(r.sets.GitHubCallers, string(a.Caller)) {
		a.Caller = "other"
	}
	if !slices.Contains([]GitHubBucket{"core", "graphql"}, a.Bucket) {
		a.Bucket = "other"
	}
	code := githubStatus(a.Status)
	r.families["legion_github_requests_total"].counter.WithLabelValues(installation, string(a.App), string(a.Caller), string(a.Bucket), code).Inc()
	if a.ContentWrite {
		r.families["legion_github_content_writes_total"].counter.WithLabelValues(string(a.App)).Inc()
	}
}

func (r *Registry) GitHubRate(app GitHubApp, installation Installation, bucket GitHubBucket, used, limit float64) {
	if r == nil || r.registry == nil {
		return
	}
	installationLabel := r.installationLabel(installation)
	if !slices.Contains(r.sets.Apps, string(app)) {
		app = "other"
	}
	if bucket != "core" && bucket != "graphql" {
		bucket = "other"
	}
	if installationLabel == "other" {
		return
	}
	r.families["legion_github_rate_used"].gauge.WithLabelValues(string(app), installationLabel, string(bucket)).Set(used)
	r.families["legion_github_rate_limit"].gauge.WithLabelValues(string(app), installationLabel, string(bucket)).Set(limit)
}
