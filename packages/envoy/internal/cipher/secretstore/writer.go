package secretstore

import (
	"context"
	"errors"
	"os/exec"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
)

type SignIn interface {
	Identity() string
	ChooseAnother() string
	RerunPrefix() string
	PersonEmail(ctx context.Context) (string, error)
}

type AccountGuard interface {
	RequireAccount(ctx context.Context) error
}

type Failures interface {
	AccessDenied(err error) bool
	DefiniteRefusal(err error) bool
	TagReadPermission() string
	ValueReadPermission() string
}

type Failure struct {
	Call, Words, Permission string
	Err                     error
}

func (f Failure) Error() string {
	msg := f.Call + ": " + f.Words
	if f.Permission != "" {
		msg += " (needs " + f.Permission + ")"
	}
	return msg
}

func (f Failure) Unwrap() error { return f.Err }

type DiscardOutcome int

const (
	MadeNothing DiscardOutcome = iota
	DeletedEmpty
	KeptEmpty
	KeptMayHoldValue
	KeptOthers
	KeptUnknown
)

type Create interface {
	Begin(ctx context.Context) (DiscardOutcome, error)
	Store(ctx context.Context, value string) error
	Discard(ctx context.Context) (DiscardOutcome, error)
	Unsettled() string
	MadeBeforeValue() bool
}

type HeldTags struct {
	Tags   map[string]string
	Etag   string
	Source string
}

type TagCheck struct {
	Holds func(after map[string]string) error
	What  string
}

var ErrTagsChanged = errors.New("another write changed the secret after this retag read it")

type TagsLanded struct{ Err error }

func (e TagsLanded) Error() string { return e.Err.Error() }

func (e TagsLanded) Unwrap() error { return e.Err }

type OutcomeUnknown struct{ Err error }

func (e OutcomeUnknown) Error() string {
	return e.Err.Error() + "; the store's answer leaves open whether this write landed"
}

func Landed(err error) bool {
	var landed TagsLanded
	return errors.As(err, &landed)
}

func Unknown(err error) bool {
	var unknown OutcomeUnknown
	return errors.As(err, &unknown)
}

var ErrNoRestore = errors.New("the store has no call that restores a deleted secret")

const RecoveryWindowDays = 30

type RunChild func(cmd *exec.Cmd) error

type Settings struct {
	Store, Prefix string
	Fields        map[string]string
	Words         func(string) string
}

func (s Settings) Print(text string) string {
	if s.Words == nil {
		return cipheraddr.WordsNotPrinted
	}
	return s.Words(text)
}

type WriterOptions struct {
	Run          RunChild
	CallDeadline CallDeadline
	Stores       []StoreOptions
}

type ProfileHint struct {
	Rank   int
	Clause string
}

type Writer interface {
	Store
	SignIn
	Failures
	PrepareCreate(id string, tags map[string]string) Create
	Set(ctx context.Context, id, value string) error
	CurrentTags(ctx context.Context, id string) (HeldTags, error)
	SetTags(ctx context.Context, id string, held HeldTags, tags map[string]string, check TagCheck) error
	RemoveTags(ctx context.Context, id string, held HeldTags, keys []string, check TagCheck) error
	Delete(ctx context.Context, id string) (time.Time, error)
	Restore(ctx context.Context, id string) error
	Close() error
}

// VersionedWriter identifies the exact version returned by the store's write.
type VersionedWriter interface {
	SetVersion(ctx context.Context, id, value string) (version string, err error)
}
