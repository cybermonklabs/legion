package secretstore

import (
	"context"
	"errors"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
)

var ErrNotFound = errors.New("secret not found in the store")

func NotFound(err error) error { return notFound{err} }

type notFound struct{ err error }

func (n notFound) Error() string        { return n.err.Error() }
func (n notFound) Unwrap() error        { return n.err }
func (n notFound) Is(target error) bool { return target == ErrNotFound }

var ErrValueNotText = errors.New("value is not a non-empty UTF-8 string")

func NotText(words string) error { return notText(words) }

type notText string

func (n notText) Error() string        { return string(n) }
func (n notText) Is(target error) bool { return target == ErrValueNotText }

type SecretFailure struct {
	ID  string
	Err error
}

func (f SecretFailure) Error() string { return f.Err.Error() }
func (f SecretFailure) Unwrap() error { return f.Err }

const CreateLabel = "agent-secrets-create"

const DefaultName = "aws-secrets-manager"

var DefaultRereadBudget = ratelimit.Limit{Every: 250 * time.Millisecond, Burst: 10}

type Reader interface {
	Read(ctx context.Context, source string, opts ReadOptions) (string, error)
}

// VersionedReader reads a value only when the store returned the listed version with it.
type VersionedReader interface {
	ReadVersion(ctx context.Context, source, listedVersion string, opts ReadOptions) (value, version string, err error)
}

type ReadOptions struct {
	IncludeDeleted bool
	Versions       bool
	FromLastList   bool
}

type Store interface {
	Reader
	List(ctx context.Context, prefix string, opts ReadOptions) ([]Listing, error)
	Describe(ctx context.Context, id string, opts ReadOptions) (Listing, error)
	ValidName(id string) error
	ListLag() time.Duration
}

type HeldLister interface {
	ListHeld(ctx context.Context, prefix string, opts ReadOptions) (listings []Listing, held bool, err error)
}

type Listing struct {
	ID                                  string
	Source                              string
	Tags                                map[string]string
	KeyReference                        string
	OnKey                               func(ctx context.Context) (bool, error)
	HasCurrentValue                     bool
	Version                             string
	Created                             time.Time
	Unfilled                            bool
	LastChanged, Deleted, EarliestPurge time.Time
	PurgeWindow                         string
	Versions                            map[string][]string
	Duplicates                          []string
	DuplicateTags                       map[string]map[string]string
	Held                                bool
}
