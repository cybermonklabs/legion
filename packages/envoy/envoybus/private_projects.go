package envoybus

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/privacyentry"
	"github.com/sjawhar/envoy/natscred"
)

var ErrRefused error = bus.ErrPublishDenied

func BucketMissing(err error) bool { return bus.BucketMissing(err) }

type PrivateProjects struct {
	writer *bus.PrivateProjects
}

// ProjectPrivacy is the database's newest switch and its project's Slack channels.
// Deferred puts an entry off to a later pass: another transaction owns its project's lock, or
// another process has changed its switch since the database was read.
type ProjectPrivacy struct {
	Explained     bool
	Newest        int64
	NewestState   string
	NewestAt      time.Time
	SlackChannels []string
	Deferred      bool
}

// UnexplainedProject names an entry whose project or historical switch needs repair.
type UnexplainedProject struct {
	Project  string
	Revision int64
	State    string
}

// MissingProject names a newest switch whose missing entry needs a new preparation.
type MissingProject struct {
	Project  string
	Revision int64
	State    string
}

// PrivateProjectEntry is the switch and channels held in a private-project entry.
type PrivateProjectEntry struct {
	Revision      int64
	State         string
	SlackChannels []string
}

// StoredPrivateProject is an entry read from the store or acknowledged by it.
type StoredPrivateProject struct {
	Revision uint64
	Entry    PrivateProjectEntry
}

// PreparePrivacy appends needed preparations before any entry is written. A project whose lock is
// held, or whose switch has changed since the database was read, answers with Deferred set.
// An error leaves out each project whose preparation failed and keeps the others' answers.
type PreparePrivacy = func(context.Context, []MissingProject) (map[string]ProjectPrivacy, error)

// PrivateProjectsSync reports the comparison and the exact entries and store it observed.
// StoreID is empty while the list lacks its completion marker, since a listener then reads no list.
// Again asks the caller to continue unfinished work without its normal interval.
// MissingRows holds the newest switch's revision of each project whose entry the list lacks. It is nil where
// none is missing. Where an unread key ended the comparison, it names them only after an earlier Sync has compared.
type PrivateProjectsSync struct {
	Compared     bool
	Put, Deleted []string
	Unexplained  []UnexplainedProject
	Entries      map[string]StoredPrivateProject
	StoreID      string
	Again        bool
	MissingRows  map[string]int64
}

// ConnectPrivateProjects connects in the background. It still tries each server once before it
// returns, and a server that does not answer holds it for the connect timeout. An option of
// bus.StartTries changes that.
func ConnectPrivateProjects(name string, urls []string, environment func(string) (string, bool), credential natscred.Credential, options ...bus.ConnectOption) (*PrivateProjects, error) {
	option, err := bus.WithProcessCredential(credential)
	if err != nil {
		return nil, err
	}
	options = append(options, connectOptions(name, environment)...)
	writer, err := bus.ConnectPrivateProjects(urls, append(options, option)...)
	if err != nil {
		return nil, err
	}
	return &PrivateProjects{writer: writer}, nil
}

func (p *PrivateProjects) Connected() bool { return p.writer.Connected() }

func (p *PrivateProjects) Close() { p.writer.Close() }

// AwaitConnected waits until the connection is up, and answers false where ctx ended first.
func (p *PrivateProjects) AwaitConnected(ctx context.Context) bool {
	return p.writer.AwaitConnected(ctx)
}

// Sync compares entries before reading the database and prepares lost switches before writes.
// All writes share two seconds; the caller repairs unexplained projects after them.
func (p *PrivateProjects) Sync(ctx context.Context, read func(context.Context, map[string]int64) (map[string]ProjectPrivacy, error), prepare ...PreparePrivacy) (PrivateProjectsSync, error) {
	convert := func(projects map[string]ProjectPrivacy) map[string]bus.ProjectPrivacy {
		says := make(map[string]bus.ProjectPrivacy, len(projects))
		for project, privacy := range projects {
			says[project] = bus.ProjectPrivacy(privacy)
		}
		return says
	}
	var prepareRows bus.PreparePrivacy
	if len(prepare) != 0 && prepare[0] != nil {
		prepareRows = func(ctx context.Context, missing []bus.MissingProject) (map[string]bus.ProjectPrivacy, error) {
			projects := make([]MissingProject, len(missing))
			for i, project := range missing {
				projects[i] = MissingProject(project)
			}
			prepared, err := prepare[0](ctx, projects)
			return convert(prepared), err
		}
	}
	synced, err := p.writer.Sync(ctx, func(ctx context.Context, named map[string]int64) (map[string]bus.ProjectPrivacy, error) {
		projects, err := read(ctx, named)
		return convert(projects), err
	}, prepareRows)
	result := PrivateProjectsSync{
		Compared: synced.Compared, Put: synced.Put, Deleted: synced.Deleted,
		StoreID: synced.StoreID, Again: synced.Again, MissingRows: synced.MissingRows,
	}
	if synced.Entries != nil {
		result.Entries = make(map[string]StoredPrivateProject, len(synced.Entries))
		for key, entry := range synced.Entries {
			result.Entries[key] = StoredPrivateProject{Revision: entry.Revision, Entry: PrivateProjectEntry(entry.Entry)}
		}
	}
	for _, project := range synced.Unexplained {
		result.Unexplained = append(result.Unexplained, UnexplainedProject(project))
	}
	return result, err
}

// Confirm reads the entry and store identity again, without trusting a remembered list.
func (p *PrivateProjects) Confirm(ctx context.Context, project, storeID string, expected StoredPrivateProject) (bool, error) {
	return p.writer.Confirm(ctx, project, storeID, bus.StoredPrivateProject{
		Revision: expected.Revision, Entry: privacyentry.Entry(expected.Entry),
	})
}

// WithPrivateProjectsWriteBudget shares one two-second window across a pass's Sync calls.
func WithPrivateProjectsWriteBudget(ctx context.Context) context.Context {
	return bus.WithPrivateProjectsWriteBudget(ctx)
}

// MayWrite checks the private-projects publish grant without changing the list.
func (p *PrivateProjects) MayWrite(ctx context.Context) error {
	return p.writer.MayWrite(ctx)
}
