package secretstore

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/ratelimit"
)

type Config interface {
	Store() string
	Prefix() string
	KeySelection() string
	Settings() map[string]string
	SecondPrefix() string
	SourcePrefixes() (prefix, second string)
}

// BROKER_SECRETS_SECOND_PREFIX: a second prefix, for a deployment that moves its store to another
// prefix: a grant whose request froze a secret's source under it counts as one of the source the
// broker serves the same name from under BROKER_SECRETS_PREFIX, the same remainder after the
// prefix and the same type, so that grant is released, reused and connected through the airlock,
// and not ended as a grant of another secret. A release still reads the value from
// BROKER_SECRETS_PREFIX's secret alone, which the broker listed and checked; nothing of the broker
// lists, reads, serves, freezes or writes under the second prefix. Empty (the default) is a broker
// that counts a frozen source only when it is the one served. Each store's registry entry reads it
// or refuses it (Backend.ParseConfig, Config.SecondPrefix): gcp-secret-manager reads one of
// BROKER_SECRETS_PREFIX's form, projects/<project number>/secrets/<secret-id prefix>-; memory, the
// development store, reads one so that a local run or a test can rehearse a move; and the broker
// refuses to start on any value under aws-secrets-manager, whose source is an ARN a move to another
// name always changes. Neither of the two prefixes may start with the other. A deployment sets it
// to the new store's prefix before the move, swaps the two at the move, rewrites the frozen sources
// of its live grants and pending requests to the new prefix once no pod of the earlier setting
// serves, and removes it once its database holds no such source under the old prefix.
const SecondPrefixVariable = "BROKER_SECRETS_SECOND_PREFIX"

type OpenEnv struct {
	Log      *slog.Logger
	Database Database
	Now      func() time.Time
}

type Database interface {
	InTx(ctx context.Context, fn func(Tx) error) error
}

type Tx interface {
	Exec(ctx context.Context, sql string, args ...any) error
	QueryRow(ctx context.Context, sql string, args ...any) Row
}

type Row interface {
	Scan(dest ...any) error
}

type Opened struct {
	Store       Store
	Credentials string
	Close       func() error
	Writer      BrokerWriter
}

type BrokerWriter interface {
	Describe(ctx context.Context, id string, opts ReadOptions) (Listing, error)
	PrepareCreate(id string, tags map[string]string) Create
	CurrentTags(ctx context.Context, id string) (HeldTags, error)
	SetTags(ctx context.Context, id string, held HeldTags, tags map[string]string, check TagCheck) error
	Set(ctx context.Context, id, value string) error
}

type HelpRow struct {
	Variable string
	Lines    []string
}

type Backend interface {
	Name() string
	ID() string
	ServiceSDKs() []string
	Development() bool
	RereadBudget() ratelimit.Limit
	Variables() []string
	OpenVariables() []string
	ParseConfig(prefix string, getenv func(string) string) (Config, error)
	ParseOpen(cfg Config, getenv func(string) string) (Config, error)
	OpenStore(ctx context.Context, cfg Config, env OpenEnv) (Opened, error)

	Kind() string
	Place(s Settings) string
	OpenWriter(ctx context.Context, s Settings, opts WriterOptions) (Writer, error)
	HelpRows() []HelpRow
	ProfileHint() (ProfileHint, bool)
}

// Empty is a store that holds no secret whatever its settings, so it lists none and refuses every
// secret it is asked for; backends.Holding leaves it out.
type Empty interface {
	HoldsNoSecret()
}
