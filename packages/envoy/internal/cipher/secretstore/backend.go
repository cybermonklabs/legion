package secretstore

import (
	"context"

	"github.com/sjawhar/envoy/internal/ratelimit"
)

// Config is one store's configuration, as its Backend parsed it from the broker's environment.
type Config interface {
	Store() string
	Prefix() string
	Settings() map[string]string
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

// Opened is a store Backend.OpenStore opened: the Store, the credentials it reads with as the
// broker's boot line names them, and Close, which releases its client and may be nil.
type Opened struct {
	Store       Store
	Credentials string
	Close       func() error
}

type HelpRow struct {
	Variable string
	Lines    []string
}

type Backend interface {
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
	Variables() []string
	// ParseConfig reads the store's configuration from getenv, prefix being
	// BROKER_SECRETS_PREFIX, and refuses one the store cannot read with, naming the variable. It
	// takes a stand on SecondPrefixVariable too: a store whose sources a move to another prefix
	// keeps reads a set value, held to its prefix form where it has one, and answers it as
	// Config.SecondPrefix; a store whose sources such a move changes refuses every value.
	ParseConfig(prefix string, getenv func(string) string) (Config, error)
	// OpenStore opens the store cfg, a Config this Backend parsed, describes.
	OpenStore(ctx context.Context, cfg Config) (Opened, error)

	// Kind is the store's kind as the agent-secrets CLI's lines name it ("AWS Secrets Manager").
	Kind() string
	// Place is where the broker's settings s put the agent secrets, as a line names it after
	// Kind ("account <id> in <region>"), "" where they name nowhere.
	Place(s Settings) string
	OpenWriter(ctx context.Context, s Settings, opts WriterOptions) (Writer, error)
	HelpRows() []HelpRow
	ProfileHint() (ProfileHint, bool)
}
