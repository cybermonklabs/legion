package metrics

import (
	"regexp"
	"slices"
	"strconv"
)

type GitHubAnswer struct {
	Installation, App, Caller, Bucket string
	Status                            int
	ContentWrite                      bool
}

var installationID = regexp.MustCompile(`^\d{1,12}$`)

func (r *Registry) GitHubAnswered(a GitHubAnswer) {
	if r == nil || r.registry == nil {
		return
	}
	if a.Installation == "" {
		a.Installation = "none"
	}
	if a.Installation != "none" && !installationID.MatchString(a.Installation) {
		r.refuseLabel("installation", a.Installation)
		return
	}
	if !slices.Contains(r.sets.Apps, a.App) {
		a.App = "other"
	}
	if !slices.Contains(r.sets.GitHubCallers, a.Caller) {
		a.Caller = "other"
	}
	if !slices.Contains([]string{"core", "graphql"}, a.Bucket) {
		a.Bucket = "other"
	}
	code := "error"
	if a.Status >= 100 && a.Status <= 599 {
		code = strconv.Itoa(a.Status)
	}
	r.families["legion_github_requests_total"].counter.WithLabelValues(a.Installation, a.App, a.Caller, a.Bucket, code).Inc()
	if a.ContentWrite {
		r.families["legion_github_content_writes_total"].counter.WithLabelValues(a.App).Inc()
	}
}

func (r *Registry) GitHubRate(app, installation, bucket string, used, limit float64) {
	if r == nil || r.registry == nil {
		return
	}
	if installation == "" {
		installation = "none"
	}
	if installation != "none" && !installationID.MatchString(installation) {
		r.refuseLabel("installation", installation)
		return
	}
	if !slices.Contains(r.sets.Apps, app) {
		app = "other"
	}
	if bucket != "core" && bucket != "graphql" {
		bucket = "other"
	}
	r.families["legion_github_rate_used"].gauge.WithLabelValues(app, installation, bucket).Set(used)
	r.families["legion_github_rate_limit"].gauge.WithLabelValues(app, installation, bucket).Set(limit)
}
