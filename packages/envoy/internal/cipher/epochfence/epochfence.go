// Package epochfence is the broker's fence of a former Legion daemon leader. A daemon leads a
// project at an epoch, and sends that epoch with each write it makes to the broker, in one
// Legion-Epoch header of <project>/<epoch>. The broker keeps one fence row for each account and
// project (legion_epoch_fences, store/migrations/0058_legion_epoch_fences.up.sql): the highest
// epoch the account raised for that project (Raise). A write of a lower epoch is refused
// STALE_EPOCH, and a write of a higher one, or of any epoch where the account holds no row for the
// project, EPOCH_NOT_RAISED, in the transaction that would make the write (Check), so no write of
// a lower epoch commits after a raise commits. A write with no header, and a write whose login
// proved no ServiceAccount, are served as before: the fence is off until a daemon raises.
//
// The airlock's writes are fenced too, in legion_epoch_writes: each write of a grant of an epoch
// registers before a byte of it leaves the airlock (Register), its cut moves while its request is
// still written and the fence still holds its epoch (Renew), GitHub's status line ends it (End),
// and a raise waits for each write of a lower epoch to end before it answers (Drain).
//
// It imports only pgx and internal/contracts, so each package whose transaction makes a fenced
// write can import it; the revocation a raise makes is the request machine's, which it reaches
// through Revoker.
package epochfence

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Header is the request header a daemon sends its epoch in: one field line of <project>/<epoch>.
const Header = "Legion-Epoch"

// Epoch is one project's Legion epoch, as a daemon sends it: Value is from 1 to 2^63-1.
type Epoch struct {
	Project string
	Value   int64
}

// String is e as the header writes it, <project>/<epoch>.
func (e Epoch) String() string {
	return e.Project + "/" + strconv.FormatInt(e.Value, 10)
}

// ErrInput is every header that is not one field line of a project key, a slash and a decimal
// epoch from 1 to 2^63-1, which each fenced route answers 400 EPOCH_INPUT.
var ErrInput = errors.New("the Legion-Epoch header must be one field line of <project>/<epoch>: a Dispatch project key, a slash, and a decimal epoch from 1 to 9223372036854775807 with no sign and no leading zero")

var (
	projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)
	// epochDigits is Dispatch's rule for an epoch's digits (cybermonklabs/legion#6854): no sign,
	// no comma, no space and no leading zero, at most 19 digits. Parse holds the value to 2^63-1
	// as well, which 19 digits can pass.
	epochDigits = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
)

// Parse reads value as exactly <project>/<digits>: the project a whole Dispatch project key
// (contracts.ProjectKeyPattern) and the digits an epoch from 1 to 2^63-1, written as Dispatch's
// rule writes it. Anything else is ErrInput: the empty string, a second slash, a comma list
// (INFRA/1,INFRA/2), a sign (INFRA/+1, INFRA/-1), a leading zero and a larger number among them.
func Parse(value string) (Epoch, error) {
	project, digits, ok := strings.Cut(value, "/")
	if !ok || !projectKey.MatchString(project) || !epochDigits.MatchString(digits) {
		return Epoch{}, fmt.Errorf("%w; got %q", ErrInput, value)
	}
	epoch, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return Epoch{}, fmt.Errorf("%w; got %q, past 9223372036854775807", ErrInput, value)
	}
	return Epoch{Project: project, Value: epoch}, nil
}

// FromHeader reads the epoch h sends in its Legion-Epoch field lines: nil for none, a write that
// carries no epoch and is served as before; Parse's reading of one, so an empty value is
// ErrInput; and ErrInput for two or more, whatever each holds.
func FromHeader(h http.Header) (*Epoch, error) {
	values := h.Values(Header)
	switch len(values) {
	case 0:
		return nil, nil
	case 1:
		e, err := Parse(values[0])
		if err != nil {
			return nil, err
		}
		return &e, nil
	}
	return nil, fmt.Errorf("%w; got %d field lines", ErrInput, len(values))
}

// serviceAccountPrefix opens every Kubernetes ServiceAccount subject,
// system:serviceaccount:<namespace>:<name>.
const serviceAccountPrefix = "system:serviceaccount:"

// Account is the fence's account of a login's subject: <namespace>/<name> of the Kubernetes
// ServiceAccount system:serviceaccount:<namespace>:<name>, with neither part empty nor holding a
// colon or a slash. Any other subject, a person's machine login's among them, gives false: that
// login's writes are served as before. Every fenced route and the raise take the account from this
// one function, so one daemon's writes and its raise meet one row.
func Account(subject string) (string, bool) {
	rest, ok := strings.CutPrefix(subject, serviceAccountPrefix)
	if !ok {
		return "", false
	}
	namespace, name, ok := strings.Cut(rest, ":")
	if !ok || !accountPart(namespace) || !accountPart(name) {
		return "", false
	}
	return namespace + "/" + name, true
}

// accountPart reports whether part can be one half of an account: not empty, with no colon and no
// slash, so an account names one ServiceAccount and Subject gives it back.
func accountPart(part string) bool {
	return part != "" && !strings.ContainsAny(part, ":/")
}

// Subject is the ServiceAccount subject whose account is account: Account's inverse, for a store
// that reads an account's rows by the launcher login subject it stored.
func Subject(account string) string {
	return serviceAccountPrefix + strings.Replace(account, "/", ":", 1)
}

// The codes of a Refusal.
const (
	// StaleEpoch is an epoch below the account's fence for the project: a later leader raised it.
	StaleEpoch = "STALE_EPOCH"
	// EpochNotRaised is an epoch above the account's fence for the project, or any epoch where the
	// account holds no row for it: the leader of that epoch has not raised it yet.
	EpochNotRaised = "EPOCH_NOT_RAISED"
)

// Refusal is a write the fence refuses, which each fenced route answers 409 with its Code.
type Refusal struct {
	// Code is StaleEpoch or EpochNotRaised.
	Code string
	// Project, Sent and Fence are the project, the epoch the write sent, and the epoch the
	// account's fence row for the project holds, 0 for no row.
	Project     string
	Sent, Fence int64
}

func (r *Refusal) Error() string {
	sent := Epoch{Project: r.Project, Value: r.Sent}
	if r.Code == StaleEpoch {
		return fmt.Sprintf("the Legion epoch %s is below the fence of project %s, which holds epoch %d: a later leader raised it", sent, r.Project, r.Fence)
	}
	return fmt.Sprintf("the Legion epoch %s is above the fence of project %s, which holds epoch %d: its leader raises it (POST /v1/legion-epoch/raise) before it writes", sent, r.Project, r.Fence)
}

// Querier is what the fence is read through: the one method a pgx.Tx, a pool and oauthstore's
// transaction all have.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// fenceRead is an account's fence epoch for a project; no row is epoch 0.
const fenceRead = `select epoch from legion_epoch_fences where account=$1 and project=$2`

// Check is the fence of a write, read in the transaction q that makes the write, before its first
// write: nil for no epoch or no account, a write served as before; else the account's row for the
// project is read FOR SHARE, no row reading as epoch 0, and an epoch other than the row's is a
// *Refusal naming the project, the sent epoch and the fence's. A raise moves the row FOR UPDATE,
// so it waits for every write that read the row, and a write that reads it after the raise reads
// the raised epoch; a write that read no row is refused (EpochNotRaised), so none commits after
// the first raise either, though FOR SHARE locks no row that is not there. The hold WithHold puts
// on ctx runs right after the read, with the row's lock held.
func Check(ctx context.Context, q Querier, account string, e *Epoch) error {
	if e == nil || account == "" {
		return nil
	}
	fence, err := read(ctx, q, fenceRead+` for share`, account, e.Project)
	if err != nil {
		return err
	}
	if hold, ok := ctx.Value(holdKey{}).(func()); ok {
		hold()
	}
	return judge(*e, fence)
}

// Peek is Check read with no lock and no hold, on the pool before a write's transaction opens: a
// write that calls GitHub or writes rows before that transaction refuses a stale or unraised epoch
// here first, so it reaches none of them, and its transaction's Check decides.
func Peek(ctx context.Context, q Querier, account string, e *Epoch) error {
	if e == nil || account == "" {
		return nil
	}
	fence, err := read(ctx, q, fenceRead, account, e.Project)
	if err != nil {
		return err
	}
	return judge(*e, fence)
}

// read is the fence epoch statement answers for account and project, 0 for no row.
func read(ctx context.Context, q Querier, statement, account, project string) (int64, error) {
	var fence int64
	err := q.QueryRow(ctx, statement, account, project).Scan(&fence)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return fence, err
}

// judge is the fence's verdict on e against the epoch its row holds.
func judge(e Epoch, fence int64) error {
	switch {
	case e.Value < fence:
		return &Refusal{Code: StaleEpoch, Project: e.Project, Sent: e.Value, Fence: fence}
	case e.Value > fence:
		return &Refusal{Code: EpochNotRaised, Project: e.Project, Sent: e.Value, Fence: fence}
	}
	return nil
}

type holdKey struct{}

// WithHold is ctx with hold, which Check calls right after its read, inside the write's
// transaction with the fence row's lock held: a test holds a write there while a raise runs. No
// production caller sets one, and Peek runs none.
func WithHold(ctx context.Context, hold func()) context.Context {
	return context.WithValue(ctx, holdKey{}, hold)
}
