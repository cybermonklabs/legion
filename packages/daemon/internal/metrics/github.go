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
	bucket := githubBucketLabel(a.Bucket)
	code := githubStatus(a.Status)
	r.families["legion_github_requests_total"].counter.WithLabelValues(installation, string(a.App), string(a.Caller), bucket, code).Inc()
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
	if installationLabel == "other" {
		return
	}
	bucketLabel := githubBucketLabel(bucket)
	r.families["legion_github_rate_used"].gauge.WithLabelValues(string(app), installationLabel, bucketLabel).Set(used)
	r.families["legion_github_rate_limit"].gauge.WithLabelValues(string(app), installationLabel, bucketLabel).Set(limit)
}

func githubBucketLabel(bucket GitHubBucket) string {
	switch bucket {
	case GitHubCore, GitHubGraphQL:
		return string(bucket)
	default:
		return string(GitHubOther)
	}
}
