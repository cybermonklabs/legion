package secretstore

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/ratelimit"
)

// Config is one store's configuration, as its Backend parsed it from the broker's environment.
type Config interface {
	// Store is the store's name, BROKER_SECRETS_STORE's value (Backend.Name).
	Store() string
	// Prefix is BROKER_SECRETS_PREFIX, the namespace every agent secret's name starts with.
	Prefix() string
	// KeySelection is the agent-secrets key the store was configured with, its name or ARN as the
	// store's setting gives it, or, for 1Password, which encrypts each item with its vault's key,
	// the vault's id; "" for a store with no key of its own. It is a static policy input
	// (policy.Configuration's key_selection): it names a key, holds no credential and reads no
	// value.
	KeySelection() string
	// Settings is the store's own fields of GET /v1/settings, by JSON name, each "" left out:
	// settingsfields.Of of the store's SettingsFields struct.
	Settings() map[string]string
	// SecondPrefix is BROKER_SECRETS_SECOND_PREFIX as the store read it (SecondPrefixVariable),
	// "" for none: the prefix a move of the store leaves or reaches, which config.Load holds to
	// what any two prefixes keep. A store that refuses the variable answers "".
	SecondPrefix() string
	// SourcePrefixes are the prefixes every source the store answers (Listing.Source) begins with
	// for a secret under Prefix and for one under SecondPrefix, second "" when SecondPrefix is:
	// the forms the grant re-checks compare a frozen source in (requests' sourceRule), since a
	// store's source can carry a lead of its own before the secret's name. A store whose sources
	// begin with no fixed prefix answers "" for both, and must refuse a second prefix.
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

// OpenEnv is what the broker lends a store it opens, beyond the store's own configuration: what
// every replica shares. A store that needs none of it reads none.
type OpenEnv struct {
	// Log is the broker's logger, which a store logs its own lines through (the 1Password store's
	// budget hold).
	Log *slog.Logger
	// Database is the broker's Postgres, which every replica shares: where a store keeps what all
	// of them count together, such as the 1Password store's daily request budget. cipherd hands
	// each store the one its own database answers (store.Store.SecretStoreDatabase); a store that
	// counts nothing shared leaves it nil.
	Database Database
	// Now is the broker's clock, which a store that keeps a window of its own reads.
	Now func() time.Time
}

// Database is the broker's Postgres as a store reads and writes it: one transaction at a time,
// over plain Go values. It names no database driver's type, so a store package, and the
// agent-secrets CLI which links every store, link no driver
// (TestTheAgentSecretsBinaryLinksNoDatabaseDriver).
type Database interface {
	// InTx runs fn in one transaction, committed when fn returns nil and rolled back otherwise.
	InTx(ctx context.Context, fn func(Tx) error) error
}

// Tx is one transaction of a Database.
type Tx interface {
	// Exec runs a statement with args.
	Exec(ctx context.Context, sql string, args ...any) error
	// QueryRow runs a query of one row with args; its Scan reads the row's columns into dest.
	QueryRow(ctx context.Context, sql string, args ...any) Row
	// LockRequestCount serializes replicas' read-and-add of the shared 1Password request count
	// until the transaction ends. The Database owns the key so store packages name no lock.
	LockRequestCount(ctx context.Context) error
}

// Row is one row a Tx's QueryRow answered.
type Row interface {
	Scan(dest ...any) error
}

// Opened is a store Backend.OpenStore opened: the Store, the credentials it reads with as the
// broker's boot line names them, Close, which releases its client and may be nil, and Writer, the
// writes the broker makes in it with those same credentials, nil for a store the broker does not
// write.
type Opened struct {
	Store       Store
	Credentials string
	Close       func() error
	Writer      BrokerWriter
}

// BrokerWriter is what the broker writes in its own store, under its own credentials: a person's
// container, which the person stores through the broker rather than with a cloud credential of
// their own (api's PUT /v1/operator/containers/{name}). It is the part of a Writer that write
// needs, each method as the Writer's: Describe reads whether the secret is there and as whose,
// PrepareCreate makes a new one with its tags and value, and CurrentTags, SetTags and Set give an
// existing one its tags and a new value.
type BrokerWriter interface {
	Describe(ctx context.Context, id string, opts ReadOptions) (Listing, error)
	PrepareCreate(id string, tags map[string]string) Create
	CurrentTags(ctx context.Context, id string) (HeldTags, error)
	SetTags(ctx context.Context, id string, held HeldTags, tags map[string]string, check TagCheck) error
	Set(ctx context.Context, id, value string) error
}

// HelpRow is one variable of the agent-secrets CLI's environment table: its name, and its
// description as lines broken where the store chooses, which the CLI indents under the table's
// description column.
type HelpRow struct {
	Variable string
	Lines    []string
}

// Backend is a store's entry in the registry (secretstore/backends): what cipherd and the
// agent-secrets CLI know of a store beyond its Store. No package outside the store's own, the
// registry and the test-support packages names a store (TestEachStoreStaysInItsPackage); each
// reads it through this.
type Backend interface {
	// Name is the store's BROKER_SECRETS_STORE value and the store field of GET /v1/settings.
	Name() string
	// ID is the store's short name: its package's and its registry file's name, the suffix of the
	// build tag that leaves it out (cipher_no_<id>), and the subtest name of every test that runs
	// on each store.
	ID() string
	// ServiceSDKs are the import path prefixes of the store's service SDK. No package of the
	// module but the store's own, the registry and the test-support packages imports them outside
	// its tests (TestEachStoreStaysInItsPackage), so a build that leaves the store out links none
	// of them (TestABuildWithoutAStoreLinksNoneOfItsSDK).
	ServiceSDKs() []string
	// Development is true for a store that serves tests and local runs alone, with which cipherd
	// accepts its development-only settings.
	Development() bool
	// RereadBudget is the whole fleet's budget of rereads on this store (DefaultRereadBudget, or a
	// budget the store's own quota sets).
	RereadBudget() ratelimit.Limit
	// Variables are the BROKER_* variables only this store reads that ParseConfig reads: each is a
	// policy setting, which the policy parse reads and `cipherd policy-config settings` prints, and
	// config.Load refuses each with another store.
	Variables() []string
	// OpenVariables are the BROKER_* variables only this store reads that are no policy input: a
	// credential's file, a runtime budget. ParseConfig reads none of them, so neither the policy
	// parse nor a settings file names one; ParseOpen reads them, and config.Load refuses each with
	// another store. A store with no such variable answers none.
	OpenVariables() []string
	// ParseConfig reads the store's configuration from getenv, prefix being
	// BROKER_SECRETS_PREFIX, and refuses one the store cannot read with, naming the variable. It
	// takes a stand on SecondPrefixVariable too: a store whose sources a move to another prefix
	// keeps reads a set value, held to its prefix form where it has one, and answers it as
	// Config.SecondPrefix; a store whose sources such a move changes refuses every value.
	ParseConfig(prefix string, getenv func(string) string) (Config, error)
	// ParseOpen reads the store's OpenVariables from getenv into cfg, a Config this Backend's
	// ParseConfig answered, and answers the Config OpenStore opens, refusing a missing or malformed
	// one and naming it; config.Load runs it at boot, after the policy parse. A store with no
	// OpenVariables answers cfg as it is.
	ParseOpen(cfg Config, getenv func(string) string) (Config, error)
	// OpenStore opens the store cfg, a Config this Backend's ParseOpen answered, describes, with
	// env what the broker lends it: its logger, the database every replica shares and its clock. A
	// store that needs none of them reads none, and opens as well for a caller that lends nothing.
	OpenStore(ctx context.Context, cfg Config, env OpenEnv) (Opened, error)

	// Kind is the store's kind as the agent-secrets CLI's lines name it ("AWS Secrets Manager").
	Kind() string
	// Place is where the broker's settings s put the agent secrets, as a line names it after
	// Kind ("account <id> in <region>"), "" where they name nowhere.
	Place(s Settings) string
	// OpenWriter checks s, then signs in as the CLI's caller and opens the store's writer.
	OpenWriter(ctx context.Context, s Settings, opts WriterOptions) (Writer, error)
	// HelpRows are this store's rows of the CLI's environment table, none for a store that reads
	// no variable of the CLI's; the CLI lays the table out.
	HelpRows() []HelpRow
	// ProfileHint is this store's clause of the CLI's --profile refusal; false for none.
	ProfileHint() (ProfileHint, bool)
}
