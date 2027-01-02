//go:build testhooks

package routedrives

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(ReadRowDrives, "ReadRowDrives", map[string]apitest.RowDrive{
	"GET /api/v2/projects/{key}/controller": {
		Target:    "/api/v2/projects/$project/controller",
		Statement: apitest.ProjectControllerReadStatement,
	},
	"GET /api/v2/projects": {Target: "/api/v2/projects?include=default_assignee", Statement: apitest.StatementOf(`\bfrom\s+projects\b`)},
	"GET /api/v1/access/person": {
		Target:     "/api/v1/access/person?person=$person",
		FromMemory: "it refuses 403 ACCESS_ACCOUNT_REQUIRED every caller but an access account, as each of the drive's is, before it reads anything",
		Status:     http.StatusForbidden,
	},
	"GET /api/v1/projects/{key}/membership": {
		Target:     "/api/v1/projects/$project/membership?person=$person",
		FromMemory: "it refuses 403 ACCESS_ACCOUNT_REQUIRED every caller but an access account, as each of the drive's is, before it reads anything",
		Status:     http.StatusForbidden,
	},
	"GET /api/v2/projects/{key}/access": {
		Target:    "/api/v2/projects/$project/access",
		Statement: apitest.StatementOf(`\bfrom\s+project_access\s+listed\b`),
	},
	"GET /api/v2/projects/{key}/privacy-state": {
		Target:     "/api/v2/projects/$project/privacy-state",
		FromMemory: "the drive's caller is not a listed privacy store, so it cannot read the privacy preparation",
		Status:     http.StatusForbidden,
	},
	"GET /api/v2/members": {
		Target:     "/api/v2/members",
		FromMemory: "it refuses 403 ADMIN_REQUIRED a person DISPATCH_ADMINS does not name, as the drive names none, before it reads anything",
		Status:     http.StatusForbidden,
	},
	"GET /api/v2/access/person": {
		Target:     "/api/v2/access/person?person=$person",
		FromMemory: "it refuses 403 ACCESS_ACCOUNT_REQUIRED every caller but an access account, as each of the drive's is, before it reads anything",
		Status:     http.StatusForbidden,
	},
	"GET /api/v2/projects/{key}/membership": {
		Target:     "/api/v2/projects/$project/membership?person=$person",
		FromMemory: "it refuses 403 ACCESS_ACCOUNT_REQUIRED every caller but an access account, as each of the drive's is, before it reads anything",
		Status:     http.StatusForbidden,
	},
	"GET /api/v2/access/projects/{key}/repositories": {
		Target:     "/api/v2/access/projects/$project/repositories",
		FromMemory: "it refuses 403 PROJECT_REPOSITORY_READER_REQUIRED a credential that acts for a person, as each of the drive's does, before it reads anything",
		Status:     http.StatusForbidden,
	},
	"GET /api/v2/projects/{key}/exclusion-roster": {
		Target:     "/api/v2/projects/$project/exclusion-roster",
		FromMemory: "the drive's credential acts for a person, not for the configured read-only service, so the route refuses 403 without reading",
		Status:     http.StatusForbidden,
	},
	"GET /api/internal/projects/{key}/privacy": {
		Target:     "/api/internal/projects/$project/privacy",
		FromMemory: "the drive's caller is not a listed privacy store, so it cannot read the privacy preparation",
		Status:     http.StatusForbidden,
	},
	"GET /api/internal/access/person": {
		Target:     "/api/internal/access/person?person=$person",
		FromMemory: "it refuses 403 ACCESS_ACCOUNT_REQUIRED every caller but an access account, as each of the drive's is, before it reads anything",
		Status:     http.StatusForbidden,
	},
	"GET /api/internal/projects/{key}/membership": {
		Target:     "/api/internal/projects/$project/membership?person=$person",
		FromMemory: "it refuses 403 ACCESS_ACCOUNT_REQUIRED every caller but an access account, as each of the drive's is, before it reads anything",
		Status:     http.StatusForbidden,
	},
	"GET /api/internal/projects/{key}/repositories": {
		Target:     "/api/internal/projects/$project/repositories",
		FromMemory: "it refuses 403 PROJECT_REPOSITORY_READER_REQUIRED a credential that acts for a person, as each of the drive's does, before it reads anything",
		Status:     http.StatusForbidden,
	},
	"GET /api/internal/projects/{key}/exclusion-roster": {
		Target:     "/api/internal/projects/$project/exclusion-roster",
		FromMemory: "the drive's credential acts for a person, not for the configured read-only service, so the route refuses 403 without reading",
		Status:     http.StatusForbidden,
	},
})
