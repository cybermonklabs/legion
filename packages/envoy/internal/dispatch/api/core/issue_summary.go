package core

type IssueSummary struct {
	Key       string                 `json:"key"`
	Project   string                 `json:"project"`
	Title     string                 `json:"title"`
	Status    string                 `json:"status"`
	Documents []IssueSummaryDocument `json:"documents"`
}

type IssueSummaryDocument struct {
	ID            string `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	LatestVersion *int   `json:"latest_version"`
	Primary       bool   `json:"primary"`
}

type DocumentSummary struct {
	ID            string `json:"id"`
	Project       string `json:"project"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	LatestVersion *int   `json:"latest_version"`
}

const SummaryLatestVersion = `(select max(v.number) from artifact_versions v where v.artifact_id = a.id)`
