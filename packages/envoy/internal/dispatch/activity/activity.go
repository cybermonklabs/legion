// Package activity holds what the readers of GET /api/v2/activity share: the request they read,
// the half-open window, the exact issue keys of a project that the viewer may read, the claim that
// stands beside a figure whose source is behind or says nothing, the answer's page of rows, and the
// client of the store's public session views.
//
// The route reads project, from, to and by, with limit and offset, and hands a reader the checked
// Request, the viewer's Scope and a Recheck of it. A reader selects nothing the Scope does not name,
// calls Recheck before each further read of the store and before it answers, and answers
// ErrOutOfReach when the viewer lost the project, which the route turns into 404 PROJECT_NOT_FOUND
// with no result. A figure that is not known is null beside an Unknown that says why, never 0.
package activity

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// By is the grouping of GET /api/v2/activity that the query key by names.
type By string

const (
	// ByExperiment groups by experiment label: a row for each experiment of the project.
	ByExperiment By = "experiment"
	// ByIssue groups by issue: a row for each issue of the scope.
	ByIssue By = "issue"
)

const (
	// StateOpen is the value of state that selects every open issue of the scope, each in the
	// first group it fits, with the issues that changed to done in the window.
	StateOpen = "open"
	// ViewTimeline is the value of view that answers the Timeline's rows.
	ViewTimeline = "timeline"
	// ViewHours is the value of view that answers the chart's agents at once in each hour.
	ViewHours = "hours"
)

// Request is the checked query of GET /api/v2/activity. Project, Window and By are always set.
// With ByIssue, Root names the issue whose tree is the scope, or is empty for every issue of the
// project, and State or View selects the reader: State StateOpen, or View ViewTimeline or
// ViewHours, never both. With ByExperiment, Labels names at most two experiment labels, Include
// the parts of each row that cost more to read, and ChangeAt, with one label, the middle of the
// window that a before and after comparison cuts at. Limit and Offset page the rows.
type Request struct {
	Project  string
	Window   Window
	By       By
	Root     string
	State    string
	View     string
	Labels   []string
	Include  []string
	ChangeAt *time.Time
	Limit    int
	Offset   int
}

// Key names the reader of a Request: its grouping and its selector.
type Key struct {
	By    By
	State string
	View  string
}

// KeyOf is the Key of a Request.
func KeyOf(request Request) Key {
	return Key{By: request.By, State: request.State, View: request.View}
}

// Querier reads Dispatch's PostgreSQL: a pool, a connection or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Read is what the route hands an IssueReader. Scope is the viewer's scope at the start of the
// request, and Recheck reads it again with the viewer's current access. DB reads Dispatch's
// PostgreSQL. Store is nil when the deployment sets no telemetry reader, and then every figure that
// only the store gives is null beside an Unknown with ReasonNotConfigured. Content is nil unless
// the deployment is granted the store's content views, and then a figure that needs message or
// argument text is null beside an Unknown with ReasonNotGranted. Origins are the server's web
// origins, which a reader that draws Dispatch's own text passes to mentions. Now is the clock of
// the request, the one cut every figure of the answer is read through.
type Read struct {
	Request Request
	Scope   Scope
	Recheck func(context.Context) (Scope, error)
	DB      Querier
	Store   Store
	Content ContentStore
	Origins text.Origins
	Now     time.Time
}

// IssueReader answers GET /api/v2/activity with by=issue for one Key. It answers the rows of the
// requested page, Total over every row of the scope, and ErrOutOfReach when the viewer lost the
// project during the read.
type IssueReader func(ctx context.Context, read Read) (Page[IssueRow], error)

// ReaderTable is the table a server holds: the reader of each Key it serves. A request whose Key
// the table does not hold is answered 404 with nothing read, because the reader the request names
// is not in this server.
type ReaderTable map[Key]IssueReader

// WithExperiment registers the reader of by=experiment when the deployment's setting turns it on
// and a reader is given, and leaves the table as it is otherwise. The experiment reads wait on
// the store's access proof, so a server with the setting off holds no such reader and reads
// nothing for by=experiment.
func (t ReaderTable) WithExperiment(on bool, reader IssueReader) ReaderTable {
	if !on || reader == nil {
		return t
	}
	t[Key{By: ByExperiment}] = reader
	return t
}
