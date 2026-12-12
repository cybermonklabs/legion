package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// projectUpdated keeps the project row flat for existing event readers. Changed names the row's
// JSON fields that this write moved; it is event metadata, not part of project HTTP responses.
type projectUpdated struct {
	model.Project
	Changed []string `json:"changed"`
}
