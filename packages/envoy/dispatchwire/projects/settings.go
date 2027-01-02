package projects

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
)

// SettingLegionDaemon is a project's Legion daemon as GET /api/v2/projects/{key}/legion/daemon
// answers it, null when the project names none: the project, the daemon's state URL, the actor that
// first named it and when it was last written. Dispatch always sends created_by and updated_at; a
// reader that encodes the daemon again leaves out the ones it did not read.
type SettingLegionDaemon struct {
	Project   string       `json:"project"`
	StateURL  string       `json:"state_url"`
	CreatedBy issues.Actor `json:"created_by,omitzero"`
	UpdatedAt time.Time    `json:"updated_at,omitzero"`
}

// SettingLegionDaemonPut is the body of PUT /api/v2/projects/{key}/legion/daemon: the writer and
// the daemon's state URL.
type SettingLegionDaemonPut struct {
	Actor    *issues.Actor `json:"actor"`
	StateURL string        `json:"state_url"`
}

// SettingSpecSource is one of a project's spec sources as GET /api/v1/projects/{key}/spec-sources
// answers them: a repository, owner/name, whose approved spec the project holds, the branch it is
// read from, and who added it and when. Dispatch always sends created_by, created_at and
// updated_at; a reader that encodes the source again leaves out the ones it did not read.
type SettingSpecSource struct {
	Project   string       `json:"project"`
	Repo      string       `json:"repo"`
	Branch    string       `json:"branch"`
	Enabled   bool         `json:"enabled"`
	CreatedBy issues.Actor `json:"created_by,omitzero"`
	CreatedAt time.Time    `json:"created_at,omitzero"`
	UpdatedAt time.Time    `json:"updated_at,omitzero"`
}

// SettingSource is the part of a project's architecture source or spec source that tells it from
// the others: its repository, owner/name.
type SettingSource struct {
	Repo string `json:"repo"`
}

// SettingSourcePut is the body of PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}
// and of PUT /api/v2/projects/{key}/spec-sources/{owner}/{repo}: the writer and the branch the
// source is read from.
type SettingSourcePut struct {
	Actor  *issues.Actor `json:"actor"`
	Branch string        `json:"branch"`
}

// SettingNewIssue is what the dashboard's search bar files a person's unmatched words as, as GET
// /api/v2/settings/new-issue answers it: the label and the session.
type SettingNewIssue struct {
	Label   string `json:"label"`
	Session string `json:"session"`
}

// SettingNewIssuePut is the body of PUT /api/v2/settings/new-issue: the writer, the label and the
// session.
type SettingNewIssuePut struct {
	Actor   *issues.Actor `json:"actor"`
	Label   string        `json:"label"`
	Session string        `json:"session"`
}

// SettingDelete is the body of a removal of a setting that names its writer: DELETE
// /api/v2/projects/{key}/legion/daemon, DELETE
// /api/v2/projects/{key}/architecture-sources/{owner}/{repo} and DELETE /api/v2/settings/new-issue.
type SettingDelete struct {
	Actor *issues.Actor `json:"actor"`
}

// SettingSessionQuery names the acting session of a removal that takes no body, as DELETE
// /api/v2/projects/{key}/spec-sources/{owner}/{repo} does.
type SettingSessionQuery struct {
	Session string `query:"session"`
}

// Values encodes the session.
func (q SettingSessionQuery) Values() url.Values {
	return url.Values{"session": {q.Session}}
}

// SettingProject is the part of a project of GET /api/v2/projects that the settings read: its key,
// the design-gate steps its Legion deployment gates, its default repository (absent for none),
// whether proven sessions are on, and its default assignee, which the list adds only for
// include=default_assignee.
type SettingProject struct {
	Key               string   `json:"key"`
	GatedSteps        []string `json:"gated_steps"`
	DefaultRepository *string  `json:"default_repository,omitempty"`
	ProvenSessions    bool     `json:"proven_sessions"`
	DefaultAssignee   *string  `json:"default_assignee,omitempty"`
}

// SettingProjectsQuery names one page of GET /api/v2/projects and the members it adds to each
// project: include=default_assignee adds default_assignee.
type SettingProjectsQuery struct {
	dispatchwire.PageQuery
	Include []string `query:"include,comma"`
}

// Values encodes the page and the members to include.
func (q SettingProjectsQuery) Values() url.Values {
	values := settingPageValues(q.PageQuery)
	if len(q.Include) > 0 {
		values.Set("include", strings.Join(q.Include, ","))
	}
	return values
}

// SettingArchitectureSourcesQuery names one page of a project's architecture sources, GET
// /api/v2/projects/{key}/architecture-sources.
type SettingArchitectureSourcesQuery struct {
	dispatchwire.PageQuery
}

// Values encodes the page.
func (q SettingArchitectureSourcesQuery) Values() url.Values {
	return settingPageValues(q.PageQuery)
}

func settingPageValues(page dispatchwire.PageQuery) url.Values {
	return url.Values{"limit": {strconv.Itoa(page.Limit)}, "offset": {strconv.Itoa(page.Offset)}}
}
