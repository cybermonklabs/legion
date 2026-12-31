package codegraphbases

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"golang.org/x/sys/unix"
)

const pendingDeletions = "pending-index-deletions"
const legacyDatabase = "codegraph.db"
const legacyLock = legacyDatabase + ".flock"
const retirementAlias = ".codegraph.db.retiring"
const retirementMarker = legacyDatabase + ".retirement"
const retirementMarkerStagePrefix = ".codegraph-retirement-marker-"
const retirementMainStage = ".codegraph.db.restore-main"
const retirementDirectoryToken = ".codegraph-directory-id"
const retirementActivation = "activation.json"

const retirementCheckoutWorkers = 16
const retirementDeadline = time.Hour
const retirementReadWindow = 50 * time.Minute
const retirementReportAllowance = 10 * time.Second

var legacyIndexNames = [...]string{legacyDatabase, legacyDatabase + "-wal", legacyDatabase + "-shm"}

var retirementDiscoveryTimeout = 5 * time.Minute
var retirementCheckoutTimeout = 5 * time.Minute
var retirementRecoveryAllowance = 30 * time.Second

var errLegacyBusy = errors.New("retirement lock is held")
var errRetirementIneligible = errors.New("legacy index retirement skipped")
var errRetirementUnknown = errors.New("UNKNOWN legacy index retirement")
var errRetirementRolledBack = errors.New("interrupted legacy retirement was rolled back")
var errRetirementRetryTargetChanged = errors.New("retirement retry directory changed")

type retirementMode int

const (
	retirementDirect retirementMode = iota + 1
	retirementEnqueue
	retirementCollector
	retirementOwner
	retirementMicroVMOwner
)

func (m retirementMode) owner() bool {
	return m == retirementOwner || m == retirementMicroVMOwner
}

const pendingIndexDeletionVersion = 1

type pendingIndexDeletion struct {
	Version                int                                 `json:"version,omitempty"`
	Revision               uint64                              `json:"revision,omitempty"`
	Checkout               string                              `json:"checkout"`
	CheckoutToken          string                              `json:"checkoutToken,omitempty"`
	ReceiptOrigin          string                              `json:"receiptOrigin,omitempty"`
	GitDirectory           string                              `json:"gitDirectory,omitempty"`
	CheckoutIdentity       *retirementIdentity                 `json:"checkoutIdentity,omitempty"`
	ConservativeRollbacks  int                                 `json:"conservativeRollbacks,omitempty"`
	QueuedAt               time.Time                           `json:"queuedAt,omitzero"`
	EligibleAt             time.Time                           `json:"eligibleAt,omitzero"`
	Deadline               time.Time                           `json:"deadline,omitzero"`
	VerificationCheckpoint *retirementCheckpoint               `json:"verificationCheckpoint,omitempty"`
	Removals               map[string]retirementRemoval        `json:"removals,omitempty"`
	RetryTargets           map[string]retirementDirectoryRetry `json:"retryTargets,omitempty"`
	UnwitnessedTargets     []string                            `json:"discovery,omitempty"`
}

// UnmarshalJSON decodes the versioned retirement receipt or a historical unversioned receipt.
func (r *pendingIndexDeletion) UnmarshalJSON(data []byte) error {
	type receipt pendingIndexDeletion
	var header struct {
		Version jsontext.Value `json:"version"`
	}
	if err := jsonv2.Unmarshal(data, &header); err != nil {
		return err
	}
	if len(header.Version) != 0 {
		var version int
		if err := jsonv2.Unmarshal(header.Version, &version); err != nil || version != pendingIndexDeletionVersion {
			return fmt.Errorf("%w: unsupported pending receipt version", errRetirementUnknown)
		}
	}
	var wire receipt
	if err := jsonv2.Unmarshal(data, &wire); err != nil {
		return err
	}
	decoded := pendingIndexDeletion(wire)
	if decoded.Version == pendingIndexDeletionVersion {
		if decoded.legacyCheckout() {
			return fmt.Errorf("%w: versioned pending receipt has a legacy checkout witness", errRetirementUnknown)
		}
		for _, removal := range decoded.Removals {
			if removal.legacyFormat() {
				return fmt.Errorf("%w: versioned pending receipt has a legacy index witness", errRetirementUnknown)
			}
		}
	}
	*r = decoded
	return nil
}

type retirementDirectoryRetry struct {
	Path     string             `json:"path"`
	Identity retirementIdentity `json:"identity"`
	Alias    string             `json:"alias"`
}

func (r *retirementDirectoryRetry) Error() string {
	return fmt.Sprintf("retirement needs to retry the exclusive holder at %q", r.Path)
}

type retirementRemoval struct {
	Directory          retirementIdentity `json:"directory"`
	DirectoryPath      string             `json:"directoryPath,omitempty"`
	DirectoryToken     string             `json:"directoryToken,omitempty"`
	DirectoryBirth     *retirementBirth   `json:"directoryBirth,omitempty"`
	Aliases            []string           `json:"aliases,omitempty"`
	RequiredAlias      string             `json:"requiredAlias,omitempty"`
	Database           *legacyFile        `json:"database,omitempty"`
	Lock               retirementIdentity `json:"lock"`
	LockBirth          *retirementBirth   `json:"lockBirth,omitempty"`
	Files              []legacyFile       `json:"files,omitempty"`
	Staging            bool               `json:"staging,omitempty"`
	Marker             string             `json:"marker,omitempty"`
	Restoring          bool               `json:"restoring,omitempty"`
	Canceled           bool               `json:"canceled,omitempty"`
	Aliased            bool               `json:"aliased,omitempty"`
	Complete           bool               `json:"complete,omitempty"`
	RetryAfterRollback bool               `json:"retryAfterRollback,omitempty"`
	Released           bool               `json:"released,omitempty"`
	ReleasedFiles      []legacyFile       `json:"releasedFiles,omitempty"`
}

type retirementIdentity struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}

type retirementBirth struct {
	Seconds     int64  `json:"seconds"`
	Nanoseconds uint32 `json:"nanoseconds"`
}

type legacyFile struct {
	Name     string             `json:"name"`
	Link     string             `json:"link,omitempty"`
	Digest   string             `json:"digest,omitempty"`
	Identity retirementIdentity `json:"identity"`
	Size     int64              `json:"size"`
	Changed  unix.Timespec      `json:"changed"`
	Birth    *retirementBirth   `json:"birth,omitempty"`
	modified unix.Timespec
}

type retirementStatus struct {
	IndexPath              string                 `json:"indexPath"`
	Mode                   string                 `json:"mode"`
	State                  string                 `json:"state"`
	ContentCheck           string                 `json:"contentCheck"`
	Unreadable             []string               `json:"unreadable"`
	SandboxOnly            []string               `json:"sandboxOnly"`
	Records                []json.RawMessage      `json:"records"`
	Publication            *retirementPublication `json:"publication"`
	VerificationCheckpoint *retirementCheckpoint  `json:"verificationCheckpoint,omitempty"`
}

type retirementCheckpoint struct {
	Cursor         string               `json:"cursor"`
	CheckedFiles   int                  `json:"checkedFiles"`
	Reason         string               `json:"reason"`
	Directory      string               `json:"directory,omitempty"`
	DirectoryToken string               `json:"directoryToken,omitempty"`
	Phase          string               `json:"phase,omitempty"`
	First          *retirementFirstPass `json:"first,omitempty"`
	SandboxVerdict string               `json:"sandboxVerdict,omitempty"`
}

const (
	retirementPhaseNativeFirst = "native-first"
	retirementPhaseSandbox     = "sandbox"
	retirementPhaseNativeFinal = "native-final"
)

// retirementFirstPass keeps a native first pass across a time cap, so that the
// in-sandbox reader and the native final pass resume against the same records,
// paths and publication. Its evidence is checked again on every resume.
type retirementFirstPass struct {
	IndexPath   string                 `json:"indexPath"`
	Mode        string                 `json:"mode"`
	State       string                 `json:"state"`
	SandboxOnly []string               `json:"sandboxOnly"`
	Records     []json.RawMessage      `json:"records"`
	Publication *retirementPublication `json:"publication"`
}

func (checkpoint *retirementCheckpoint) valid() bool {
	if checkpoint == nil {
		return false
	}
	switch checkpoint.Phase {
	case "", retirementPhaseNativeFirst:
		if checkpoint.First != nil || checkpoint.SandboxVerdict != "" {
			return false
		}
	case retirementPhaseSandbox:
		if checkpoint.First == nil || checkpoint.SandboxVerdict != "" {
			return false
		}
	case retirementPhaseNativeFinal:
		if checkpoint.First == nil {
			return false
		}
		switch checkpoint.SandboxVerdict {
		case "", "match", "mismatch", "unknown":
		default:
			return false
		}
	default:
		return false
	}
	return checkpoint.Reason == "time-cap" && checkpoint.CheckedFiles > 0 &&
		checkpoint.Cursor != "" && len(checkpoint.Cursor) <= 256 &&
		strings.IndexFunc(checkpoint.Cursor, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.')
		}) == -1
}

func readerCheckpointFault(status retirementStatus) bool {
	checkpoint := status.VerificationCheckpoint
	return checkpoint != nil && (checkpoint.Phase != "" || checkpoint.First != nil || checkpoint.SandboxVerdict != "")
}

func retirementTimeCap(status retirementStatus) bool {
	return status.Mode == "shared" && status.State == "ready" &&
		(status.ContentCheck == "pending" || status.ContentCheck == "unknown") && len(status.Unreadable) == 0 &&
		status.VerificationCheckpoint.valid()
}

type retirementVerificationYield struct {
	checkpoint retirementCheckpoint
}

func (*retirementVerificationYield) Error() string {
	return "legacy index content verification reached its time cap"
}

type retirementObservation struct {
	opaque        bool
	hidden        map[string]string
	admitVerifier func(context.Context) (context.Context, func(), error)
}

// RetireIndex removes a checkout's legacy index after verifying the shared replacement.
func (c Consumer) RetireIndex(ctx context.Context, checkout string) error {
	c.retirementMode = retirementDirect
	return c.retireRequestedIndex(ctx, checkout)
}

func (c Consumer) retireRequestedIndex(ctx context.Context, checkout string) error {
	root, err := retirementCheckoutRoot(ctx, checkout)
	if err != nil {
		return err
	}
	queue := filepath.Join(c.Root, pendingDeletions)
	token, err := checkoutRetirementToken(ctx, root, filepath.Join(queue, checkoutHash(root)+".json"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(queue, 0700); err != nil {
		return err
	}
	queueDir, err := unix.Open(queue, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open pending retirement directory %q: %w", queue, err)
	}
	defer unix.Close(queueDir)
	if err := c.activateRetirementQueue(queueDir); err != nil {
		c.log("retire-index: record activation of %q: %v", queue, err)
	}
	retry := time.NewTicker(25 * time.Millisecond)
	defer retry.Stop()
	for ctx.Err() == nil {
		owner, err := lockRetirementEntry(queueDir, "checkout-"+token+".lock", true)
		if err == nil {
			defer unix.Close(owner)
			current, err := observeRetirementDirectory(root)
			if err != nil || current.token != token || current.path != root {
				return fmt.Errorf("%w: checkout %q changed while claiming retirement: %v", errRetirementUnknown, root, err)
			}
			if err := checkOpenIndexEntry(unix.AT_FDCWD, queue, queueDir, unix.S_IFDIR); err != nil {
				return err
			}
			pending, err := pendingRetirementAt(queue, root)
			if err != nil {
				return err
			}
			return c.retireIndexAt(ctx, root, pending, queueDir, token)
		}
		if !errors.Is(err, errLegacyBusy) {
			return err
		}
		pending, err := pendingRetirementAt(queue, root)
		if err != nil {
			return err
		}
		record, err := readJSONFile[pendingIndexDeletion](pending)
		if err == nil && record.CheckoutToken == token && record.validName(filepath.Base(pending)) {
			c.log("retire-index %q: another process owns retirement receipt %q", root, pending)
			return nil
		}
		select {
		case <-ctx.Done():
		case <-retry.C:
		}
	}
	return ctx.Err()
}

func checkoutRetirementToken(ctx context.Context, root, pending string) (string, error) {
	dir, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", fmt.Errorf("%w: open checkout %q: %v", errRetirementUnknown, root, err)
	}
	defer unix.Close(dir)
	if err := checkOpenIndexEntry(unix.AT_FDCWD, root, dir, unix.S_IFDIR); err != nil {
		return "", err
	}
	if err := excludeRetirementTokens(ctx, root); err != nil {
		return "", err
	}
	token, err := readRetirementDirectoryToken(dir)
	if !errors.Is(err, os.ErrNotExist) {
		return token, err
	}
	if err := unix.Flock(dir, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return "", fmt.Errorf("%w: lock checkout %q for its directory token: %v", errRetirementUnknown, root, err)
	}
	token, err = readRetirementDirectoryToken(dir)
	if errors.Is(err, os.ErrNotExist) {
		record, readErr := readJSONFile[pendingIndexDeletion](pending)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return "", fmt.Errorf("%w: read pending retirement %q: %v", errRetirementUnknown, pending, privateRetirementError(readErr))
		}
		if record.CheckoutToken != "" {
			return "", fmt.Errorf("%w: checkout %q is missing its recorded directory token", errRetirementUnknown, root)
		}
		token, err = ensureRetirementDirectoryToken(dir)
	}
	if err != nil {
		return "", err
	}
	return token, checkOpenIndexEntry(unix.AT_FDCWD, root, dir, unix.S_IFDIR)
}

func retirementCheckoutRoot(ctx context.Context, checkout string) (string, error) {
	root, err := checkoutRoot(ctx, checkout)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", ctxErr
	}
	if err != nil {
		return "", fmt.Errorf("%w: cannot resolve checkout (%s)", errRetirementUnknown, retirementPrivateBytes([]byte(err.Error())))
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("%w: resolve canonical checkout: %w", errRetirementUnknown, privateRetirementError(err))
	}
	return canonical, nil
}

func (c Consumer) retirementStatus(ctx context.Context, checkout string) (retirementStatus, error) {
	args := []string{"status", "--json"}
	cmd := c.command(ctx, args...)
	cmd.Dir = checkout
	cmd.Env = append(cmd.Environ(), "CODEGRAPH_SHARED_CONFIG="+filepath.Join(c.Root, "shared.json"))
	var stderr retirementOutputDigest
	cmd.Stderr = &stderr
	body, err := cmd.Output()
	if stderr.bytes != 0 {
		c.log("codegraph status stderr %s", &stderr)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return retirementStatus{}, ctxErr
	}
	if err != nil {
		return retirementStatus{}, fmt.Errorf("codegraph %s in %q: %w", strings.Join(args, " "), checkout, err)
	}
	return decodeRetirementStatus(body, checkout, "")
}

func retirementRequestBudget(ctx context.Context) int64 {
	budget := retirementReadWindow
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)-retirementReportAllowance)
	}
	return max(1, budget.Milliseconds())
}

func (c Consumer) verifyRetirementContent(ctx context.Context, checkout string, checkoutDir int, target string, resume *retirementCheckpoint) (retirementVerdict, error) {
	name := ""
	if target != "" {
		name = filepath.Base(target)
		if !validRetirementScope(name) {
			return retirementVerdict{}, fmt.Errorf("%w: cannot scope CodeGraph status to index path (%s)", errRetirementUnknown, retirementPrivatePaths([]string{target}))
		}
	}
	binding, err := bindRetirementCheckout(checkout, checkoutDir)
	if err != nil {
		return retirementVerdict{}, err
	}
	defer binding.root.Close()
	route, err := c.retirementViewRoute(binding)
	if err != nil {
		return retirementVerdict{}, err
	}
	request := retirementRequest{Checkout: checkout, Directory: name, Route: route}
	verify := c.retirementVerifier
	if verify == nil {
		workers := verifierPool{ctx: ctx, consumer: c}
		defer workers.close()
		verify = workers.verify
	}
	if c.retirementNative != nil && route == retirementRouteSandbox {
		request.Route = retirementRouteNativeRunc
		return verifyRetirementOnTwoRoutes(ctx, request, resume, binding, c.retirementNative, verify)
	}
	verdict := decideRetirementVerdict(request, resume, nil, nil, nil)
	verdict.next.BudgetMS = retirementRequestBudget(ctx)
	reply, err := verify(ctx, verdict.next, binding)
	if err != nil {
		return retirementVerdict{}, err
	}
	if err := checkRetirementStatus(reply, checkout, request.target()); err != nil {
		return retirementVerdict{}, err
	}
	return decideRetirementVerdict(request, resume, nil, &reply, nil), nil
}

func verifyRetirementOnTwoRoutes(ctx context.Context, request retirementRequest, resume *retirementCheckpoint, binding *retirementCheckoutBinding,
	native retirementNativeReader, sandbox func(context.Context, retirementRequest, *retirementCheckoutBinding) (retirementStatus, error)) (retirementVerdict, error) {
	mounts, err := retirementRoleMounts(request.Checkout)
	if err != nil {
		return retirementVerdict{}, err
	}
	if resume != nil && resume.First != nil && checkRetirementStatus(retirementStatus{IndexPath: resume.First.IndexPath}, request.Checkout, request.target()) != nil {
		resume = nil
	}
	var first, local, final *retirementStatus
	for {
		verdict := decideRetirementVerdict(request, resume, first, local, final)
		next := verdict.next
		if next.Route == "" {
			return verdict, nil
		}
		if verdict.restart {
			resume, first, local, final = nil, nil, nil, nil
		}
		next.BudgetMS = retirementRequestBudget(ctx)
		var reply retirementStatus
		switch {
		case next.Route == retirementRouteSandbox:
			reply, err = sandbox(ctx, next, binding)
			local = &reply
		default:
			next.RoleMounts = mounts
			reply, err = native(ctx, next, binding)
			if err != nil {
				err = privateRetirementError(err)
			}
			if next.FinalPass {
				final = &reply
			} else {
				first = &reply
			}
		}
		if err != nil {
			return retirementVerdict{}, err
		}
		if err := checkRetirementStatus(reply, request.Checkout, request.target()); err != nil {
			return retirementVerdict{}, err
		}
	}
}

type retirementAction string

const (
	retirementRetire        retirementAction = "retire"
	retirementCancel        retirementAction = "cancel"
	retirementKeepPending   retirementAction = "pending"
	retirementYield         retirementAction = "yield"
	retirementCancelLocal   retirementAction = "local"
	retirementContractFault retirementAction = "contract-fault"
)

type retirementVerdict struct {
	action     retirementAction
	reason     string
	detail     string
	indexPath  string
	route      string
	checkpoint *retirementCheckpoint
	next       retirementRequest
	restart    bool
}

type retirementCompletedUnknown struct {
	reason, detail string
}

func (e *retirementCompletedUnknown) Error() string {
	if e.detail == "" {
		return fmt.Sprintf("%v: %s", errRetirementUnknown, e.reason)
	}
	return fmt.Sprintf("%v: %s (%s)", errRetirementUnknown, e.reason, e.detail)
}

func (*retirementCompletedUnknown) Unwrap() error { return errRetirementUnknown }

func retirementPending(reason, detail string) retirementVerdict {
	return retirementVerdict{action: retirementKeepPending, reason: reason, detail: detail}
}

func decideRetirementVerdict(request retirementRequest, resume *retirementCheckpoint, first, local, final *retirementStatus) retirementVerdict {
	phase, cursor := "", ""
	if resume.valid() {
		phase, cursor = resume.Phase, resume.Cursor
	} else {
		resume = nil
	}
	if request.Route != retirementRouteNativeRunc {
		if local == nil {
			if phase == "" {
				request.Cursor = cursor
			}
			return retirementVerdict{next: request}
		}
		return singleRetirementVerdict(request, *local)
	}

	readingSavedFirst := phase == retirementPhaseSandbox || phase == retirementPhaseNativeFinal
	if readingSavedFirst {
		saved := resume.First
		first = &retirementStatus{IndexPath: saved.IndexPath, Mode: saved.Mode, State: saved.State,
			ContentCheck: "sandbox-required", SandboxOnly: saved.SandboxOnly, Records: saved.Records, Publication: saved.Publication}
	}
	if first == nil {
		request.Cursor = cursor
		return retirementVerdict{next: request}
	}
	if first.ContentCheck != "sandbox-required" {
		if len(first.SandboxOnly) != 0 {
			return retirementPending("the native reader gave a final pass before the in-sandbox reader read its paths", retirementPrivatePaths(first.SandboxOnly))
		}
		verdict := singleRetirementVerdict(request, *first)
		if verdict.action == retirementYield {
			verdict.checkpoint.Phase = retirementPhaseNativeFirst
		}
		return verdict
	}
	if readerCheckpointFault(*first) || first.VerificationCheckpoint != nil || len(first.Unreadable) != 0 || first.Mode != "shared" || first.State != "ready" {
		if readingSavedFirst {
			return retirementVerdict{next: request, restart: true}
		}
		return retirementReaderVerdict(*first)
	}
	if reason, detail := checkRetirementCoverage(first.Publication, first.Records, first.SandboxOnly); reason != "" {
		if readingSavedFirst {
			return retirementVerdict{next: request, restart: true}
		}
		return retirementPending(reason, detail)
	}

	stopAt := func(verdict retirementVerdict, phase, sandboxVerdict string) retirementVerdict {
		verdict.checkpoint.Phase = phase
		verdict.checkpoint.SandboxVerdict = sandboxVerdict
		verdict.checkpoint.First = &retirementFirstPass{IndexPath: first.IndexPath, Mode: first.Mode, State: first.State,
			SandboxOnly: first.SandboxOnly, Records: first.Records, Publication: first.Publication}
		return verdict
	}
	sameReading := func(reply retirementStatus) retirementVerdict {
		reason, detail := sameRetirementReading(*first, reply)
		if reason == "" {
			return retirementVerdict{}
		}
		if readingSavedFirst {
			return retirementVerdict{next: request, restart: true}
		}
		return retirementPending(reason, detail)
	}

	sandboxVerdict := "match"
	if phase == retirementPhaseNativeFinal {
		if resume.SandboxVerdict != "" {
			sandboxVerdict = resume.SandboxVerdict
		}
	} else {
		if local == nil {
			next := request
			next.Route = retirementRouteSandbox
			next.Paths = append([]string{}, first.SandboxOnly...)
			next.Publication = first.Publication
			if phase == retirementPhaseSandbox {
				next.Cursor = cursor
			}
			return retirementVerdict{next: next}
		}
		if readerCheckpointFault(*local) {
			return retirementReaderVerdict(*local)
		}
		if local.ContentCheck == "sandbox-required" || len(local.SandboxOnly) != 0 {
			return retirementDelegationFault(retirementRouteSandbox, *local)
		}
		if verdict := sameReading(*local); verdict.action != "" || verdict.restart {
			return verdict
		}
		verdict := retirementReaderVerdict(*local)
		if verdict.action == retirementYield {
			return stopAt(verdict, retirementPhaseSandbox, "")
		}
		if verdict.action == retirementKeepPending && !terminalRetirementUnknown(*local) {
			return verdict
		}
		sandboxVerdict = local.ContentCheck
	}
	if final == nil {
		next := request
		next.FinalPass = true
		next.Records = append([]json.RawMessage{}, first.Records...)
		next.Publication = first.Publication
		if phase == retirementPhaseNativeFinal {
			next.Cursor = cursor
		}
		return retirementVerdict{next: next}
	}
	if readerCheckpointFault(*final) {
		return retirementReaderVerdict(*final)
	}
	if final.ContentCheck == "sandbox-required" || len(final.SandboxOnly) != 0 {
		return retirementPending("contract fault: the native final pass delegated to the sandbox", retirementPrivatePaths(final.SandboxOnly))
	}
	if verdict := sameReading(*final); verdict.action != "" || verdict.restart {
		return verdict
	}
	verdict := retirementReaderVerdict(*final)
	if verdict.action == retirementYield {
		return stopAt(verdict, retirementPhaseNativeFinal, sandboxVerdict)
	}
	if verdict.action == retirementKeepPending && !terminalRetirementUnknown(*final) {
		return verdict
	}
	if sandboxVerdict == "mismatch" {
		return retirementVerdict{action: retirementCancel, indexPath: final.IndexPath}
	}
	if sandboxVerdict == "unknown" && verdict.action == retirementRetire {
		return retirementPending("the in-sandbox reader gave no verified match", "")
	}
	return verdict
}

func singleRetirementVerdict(request retirementRequest, reply retirementStatus) retirementVerdict {
	if !readerCheckpointFault(reply) {
		if reply.ContentCheck == "sandbox-required" || len(reply.SandboxOnly) != 0 {
			return retirementDelegationFault(request.Route, reply)
		}
		if reply.Mode == "local" {
			if request.Directory != "" {
				return retirementPending("no shared overlay was verified for scoped retirement", "")
			}
			if reply.ContentCheck != "mismatch" {
				return retirementVerdict{action: retirementCancelLocal, indexPath: reply.IndexPath}
			}
		}
	}
	return retirementReaderVerdict(reply)
}

func retirementDelegationFault(route string, reply retirementStatus) retirementVerdict {
	return retirementVerdict{action: retirementContractFault, route: route, reason: "delegated to the sandbox", detail: retirementPrivatePaths(reply.SandboxOnly)}
}

func terminalRetirementUnknown(reply retirementStatus) bool {
	return reply.ContentCheck == "unknown" && reply.VerificationCheckpoint == nil && len(reply.Unreadable) == 0
}

func retirementReaderVerdict(reply retirementStatus) retirementVerdict {
	switch {
	case readerCheckpointFault(reply):
		return retirementPending("contract fault: the reader's checkpoint contains owner fields", retirementPrivateBytes([]byte(reply.VerificationCheckpoint.Phase)))
	case len(reply.Unreadable) != 0:
		return retirementPending("retirement coverage failure: content verification could not read its paths", retirementPrivatePaths(reply.Unreadable))
	case reply.VerificationCheckpoint != nil || reply.ContentCheck == "pending":
		if retirementTimeCap(reply) {
			checkpoint := *reply.VerificationCheckpoint
			return retirementVerdict{action: retirementYield, indexPath: reply.IndexPath, checkpoint: &checkpoint}
		}
		return retirementPending("unverified content checkpoint", retirementPrivateBytes([]byte(reply.ContentCheck)))
	case reply.Mode == "shared" && reply.State == "ready":
		switch reply.ContentCheck {
		case "match":
			return retirementVerdict{action: retirementRetire, indexPath: reply.IndexPath}
		case "mismatch":
			return retirementVerdict{action: retirementCancel, indexPath: reply.IndexPath}
		}
	}
	return retirementPending("index has no verified ready shared match", retirementPrivateBytes(fmt.Appendf(nil, "%q", []string{reply.Mode, reply.State, reply.ContentCheck})))
}

func sameRetirementReading(first, next retirementStatus) (reason, detail string) {
	if first.IndexPath != next.IndexPath || first.Mode != next.Mode || first.State != next.State {
		return "the readers disagree on index path, mode, or state",
			retirementPrivateBytes(fmt.Appendf(nil, "%q", []string{first.IndexPath, first.Mode, first.State, next.IndexPath, next.Mode, next.State}))
	}
	if first.Publication == nil || next.Publication == nil || *next.Publication != *first.Publication {
		return "the readers disagree on publication", retirementPrivateBytes(fmt.Appendf(nil, "%+v %+v", next.Publication, first.Publication))
	}
	return "", ""
}

func checkRetirementCoverage(publication *retirementPublication, records []json.RawMessage, sandboxOnly []string) (reason, detail string) {
	if !publication.complete() {
		return "the native reader named no complete publication", retirementPrivateBytes(fmt.Appendf(nil, "%+v", publication))
	}
	scope := make([]string, 0, len(records)+len(sandboxOnly))
	for _, record := range records {
		var proven struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(record, &proven); err != nil {
			return "unreadable native first-read record", retirementPrivateBytes(record)
		}
		scope = append(scope, proven.Path)
	}
	scope = append(scope, sandboxOnly...)
	seen := make(map[string]bool, len(scope))
	for _, name := range scope {
		if seen[name] || !validRetirementManifestPath(name) {
			return "the native reader named a path twice or used an invalid manifest path", retirementPrivatePaths([]string{name})
		}
		seen[name] = true
	}
	if retirementScopeDigest(scope) != publication.ScopeDigest {
		return "the native reader's proven and sandbox-only paths do not cover scope",
			fmt.Sprintf("proven=%d sandbox-only=%d sha256=%s", len(records), len(sandboxOnly), publication.ScopeDigest)
	}
	return "", ""
}

func validRetirementManifestPath(name string) bool {
	return name != "" && !strings.ContainsRune(name, 0) && !filepath.IsAbs(name) && filepath.Clean(name) == name &&
		name != ".." && !strings.HasPrefix(name, "../")
}

// retirementScopeDigest is the lowercase hex SHA-256 of the scope's manifest
// paths in bytewise order, each followed by one zero byte.
func retirementScopeDigest(paths []string) string {
	sorted := slices.Clone(paths)
	slices.Sort(sorted)
	sum := sha256.New()
	for _, name := range sorted {
		sum.Write([]byte(name))
		sum.Write([]byte{0})
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func decodeRetirementStatus(body []byte, checkout, target string) (retirementStatus, error) {
	var status retirementStatus
	if err := decodeStoreRecord(body, &status); err != nil {
		return retirementStatus{}, fmt.Errorf("read codegraph status in %q: %w", checkout,
			retirementPrivateError{cause: err, summary: retirementPrivateBytes(body)})
	}
	if err := checkRetirementStatus(status, checkout, target); err != nil {
		return retirementStatus{}, err
	}
	return status, nil
}

func checkRetirementStatus(status retirementStatus, checkout, target string) error {
	if !filepath.IsAbs(status.IndexPath) || filepath.Clean(status.IndexPath) != status.IndexPath || filepath.Dir(status.IndexPath) != checkout {
		return fmt.Errorf("%w: unsupported index path (%s)", errRetirementUnknown, retirementPrivatePaths([]string{status.IndexPath}))
	}
	if target != "" && !sameRetirementIndexPath(status.IndexPath, target) {
		return fmt.Errorf("%w: scoped CodeGraph status returned a different index path (%s)", errRetirementUnknown, retirementPrivatePaths([]string{target, status.IndexPath}))
	}
	return nil
}

func retirementPrivateBytes(body []byte) string {
	return fmt.Sprintf("bytes=%d sha256=%x", len(body), sha256.Sum256(body))
}

func retirementPrivatePaths(paths []string) string {
	return fmt.Sprintf("count=%d sha256=%s", len(paths), retirementScopeDigest(paths))
}

type retirementPrivateError struct {
	cause   error
	summary string
}

func (e retirementPrivateError) Error() string {
	return e.summary
}

func (e retirementPrivateError) Unwrap() error {
	return e.cause
}

func privateRetirementError(err error) error {
	return retirementPrivateError{cause: err, summary: retirementPrivateBytes([]byte(err.Error()))}
}

func (c Consumer) retireIndexAt(ctx context.Context, checkout, pending string, queueDir int, tokenGuard string) error {
	queue := filepath.Dir(pending)
	queueLock, err := waitRetirementLock(ctx, func() (int, error) {
		return lockRetirementEntry(queueDir, filepath.Base(pending)+".lock", true)
	})
	if err != nil {
		return err
	}
	defer unix.Close(queueLock)
	if err := checkOpenIndexEntry(unix.AT_FDCWD, queue, queueDir, unix.S_IFDIR); err != nil {
		return err
	}
	return c.retireCheckedOutIndex(ctx, checkout, pending, queueDir, tokenGuard, nil)
}

// The caller holds the checkout's pending receipt lock.
func (c Consumer) retireCheckedOutIndex(ctx context.Context, checkout, pending string, queueDir int, tokenGuard string, observation *retirementObservation) error {
	var requested bool
	switch c.retirementMode {
	case retirementDirect, retirementEnqueue:
		requested = true
	case retirementCollector, retirementOwner, retirementMicroVMOwner:
	default:
		return fmt.Errorf("retirement mode %d is not set", c.retirementMode)
	}
	queue := filepath.Dir(pending)
	receiptPath := fmt.Sprintf("/proc/self/fd/%d/%s", queueDir, filepath.Base(pending))
	if observation == nil {
		observation = new(retirementObservation)
	}
	markOpaque := func() { observation.opaque = true }

	persisted, err := os.ReadFile(receiptPath)
	var record pendingIndexDeletion
	if err == nil {
		err = decodeStoreRecord(persisted, &record)
	}
	newReceipt := errors.Is(err, os.ErrNotExist)
	dirty := newReceipt
	if dirty {
		record = pendingIndexDeletion{Version: pendingIndexDeletionVersion, Checkout: checkout, QueuedAt: c.retirementNow()}
	} else if err != nil {
		return fmt.Errorf("%w: read pending retirement %q: %w", errRetirementUnknown, pending, privateRetirementError(err))
	} else if !record.validName(filepath.Base(pending)) {
		return fmt.Errorf("%w: pending retirement %q does not match checkout %q", errRetirementUnknown, pending, checkout)
	}
	c.reportRetirementRollbacks(checkout, record.ConservativeRollbacks)
	if len(record.UnwitnessedTargets) != 0 {
		markOpaque()
		c.log("pending retirement %q: %v: no saved directory witness (%s)", pending, errRetirementUnknown, retirementPrivatePaths(record.UnwitnessedTargets))
	}
	unwitnessed := !dirty && len(record.Removals) == 0 && len(record.RetryTargets) == 0
	legacy := record.legacyCheckout()
	witnessed := !dirty && !unwitnessed && !legacy
	if !requested && (record.CheckoutToken == "" || unwitnessed) {
		markOpaque()
		c.log("pending retirement %q: %v: no original checkout and index identities could be verified", pending, errRetirementUnknown)
		return nil
	}
	if legacy && record.Checkout != checkout {
		return fmt.Errorf("%w: old retirement receipt %q needs its original checkout path %q", errRetirementUnknown, pending, record.Checkout)
	}
	var resolvedIdentity retirementIdentity
	var gitDir string
	if witnessed {
		resolved, err := record.resolveCheckout(ctx, checkout)
		if err != nil {
			markOpaque()
			return err
		}
		if requested && checkout != resolved.path {
			current, err := observeRetirementDirectory(checkout)
			if retirementDiscoveryWitness.decide(observeRetirementToken(resolved.token, current.token, err)) == retirementRefuse || current.identity != resolved.identity {
				return fmt.Errorf("%w: requested checkout %q does not resolve to pending directory %q: %v", errRetirementUnknown, checkout, resolved.path, err)
			}
		}
		resolvedIdentity = resolved.identity
		gitDir = resolved.gitDir
		checkout = resolved.path
	}
	checkoutDir, err := unix.Open(checkout, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%w: open checkout %q: %v", errRetirementUnknown, checkout, err)
	}
	defer unix.Close(checkoutDir)
	identity, err := openIndexIdentity(unix.AT_FDCWD, checkout, checkoutDir, unix.S_IFDIR)
	if err != nil {
		return err
	}
	if legacy && *record.CheckoutIdentity != identity {
		return fmt.Errorf("%w: original checkout identity at %q differs from the old retirement receipt", errRetirementUnknown, checkout)
	}
	checkoutToken, checkoutStage, err := inspectRetirementDirectoryToken(checkoutDir)
	if tokenGuard != "" && retirementDiscoveryWitness.decide(observeRetirementToken(tokenGuard, checkoutToken, err)) == retirementRefuse {
		return fmt.Errorf("%w: checkout %q changed under its retirement lock: %v", errRetirementUnknown, checkout, err)
	}
	if checkoutStage != "" && !witnessed {
		unbound := pendingIndexDeletion{Checkout: checkout, CheckoutToken: checkoutToken}
		if _, err := unbound.resolveCheckout(ctx, checkout); err != nil {
			return err
		}
	}
	if checkoutStage != "" || errors.Is(err, os.ErrNotExist) && !witnessed {
		if err := unix.Flock(checkoutDir, unix.LOCK_EX|unix.LOCK_NB); err != nil {
			return fmt.Errorf("%w: lock checkout %q for its directory token: %v", errRetirementUnknown, checkout, err)
		}
		publishErr := excludeRetirementTokens(ctx, checkout)
		var token string
		if publishErr == nil {
			token, publishErr = ensureRetirementDirectoryToken(checkoutDir)
		}
		if unlockErr := errors.Join(publishErr, unix.Flock(checkoutDir, unix.LOCK_UN)); unlockErr != nil {
			return fmt.Errorf("%w: publish checkout directory token at %q: %v", errRetirementUnknown, checkout, unlockErr)
		}
		checkoutToken = token
		err = nil
	}
	if err != nil || witnessed && (retirementDiscoveryWitness.decide(observeRetirementToken(record.CheckoutToken, checkoutToken, nil)) == retirementRefuse || identity != resolvedIdentity) {
		markOpaque()
		return fmt.Errorf("%w: checkout directory token for %q differs from the receipt or could not be verified: %v", errRetirementUnknown, checkout, err)
	}
	if legacy && tokenGuard == "" {
		owner, err := lockRetirementEntry(queueDir, "checkout-"+checkoutToken+".lock", true)
		if errors.Is(err, errLegacyBusy) {
			markOpaque()
			return nil
		}
		if err != nil {
			return err
		}
		defer unix.Close(owner)
	}
	if !witnessed {
		unbound := pendingIndexDeletion{Checkout: checkout, CheckoutToken: checkoutToken}
		resolved, err := unbound.resolveCheckout(ctx, checkout)
		if err != nil {
			return err
		}
		if resolved.identity != identity || resolved.path != checkout {
			return fmt.Errorf("%w: checkout %q changed during retirement discovery", errRetirementUnknown, checkout)
		}
		gitDir = resolved.gitDir
	}
	var recovery []string
	if record.Removals == nil {
		record.Removals = make(map[string]retirementRemoval)
	}
	targets := retirementTargetClaims{
		removals: record.Removals,
		tokens:   make(map[string]string),
		retries:  make(map[retirementIdentity]retirementDirectoryRetry),
	}
	for name, removal := range record.Removals {
		if !validRetirementEntryName(name) || removal.RequiredAlias != "" && !validRetirementEntryName(removal.RequiredAlias) {
			return fmt.Errorf("%w: invalid pending retirement directory or alias (%s)", errRetirementUnknown, retirementPrivatePaths([]string{name, removal.RequiredAlias}))
		}
		if removal.RequiredAlias != "" && !completeRetirementDirectoryIdentity(removal) {
			return fmt.Errorf("%w: pending retirement alias lacks a directory witness (%s)", errRetirementUnknown, retirementPrivatePaths([]string{removal.RequiredAlias}))
		}
		if err := targets.addRemoval(name, removal); err != nil {
			return err
		}
		if removal.Released && !validReleasedRetirement(removal) {
			markOpaque()
			c.log("retire-index %q: %v: released cancellation has no verified restored set for %q",
				checkout, errRetirementUnknown, filepath.Join(checkout, name))
			return nil
		}
		if removal.Marker != "" || removal.Restoring || removal.Complete || removal.Canceled {
			recovery = append(recovery, name)
		}
	}
	for name, retry := range record.RetryTargets {
		if !validRetirementEntryName(name) || !validRetirementEntryName(retry.Alias) || filepath.Base(retry.Path) != name ||
			!filepath.IsAbs(retry.Path) || filepath.Clean(retry.Path) != retry.Path || retry.Identity.Inode == 0 {
			return fmt.Errorf("%w: invalid retirement retry (%s)", errRetirementUnknown, retirementPrivatePaths([]string{name, retry.Path, retry.Alias}))
		}
		targets.retries[retry.Identity] = retry
	}
	slices.Sort(recovery)
	if record.Removals == nil {
		record.Removals = make(map[string]retirementRemoval)
	}
	queueSynced := false
	originalCheckout := record.Checkout
	save := func() error {
		if err := checkOpenIndexEntry(unix.AT_FDCWD, queue, queueDir, unix.S_IFDIR); err != nil {
			return err
		}
		body, err := json.Marshal(record)
		if err != nil {
			return err
		}
		body = append(body, '\n')
		if !queueSynced {
			if err := syncDirectory(filepath.Dir(queue)); err != nil {
				return err
			}
		}
		if !bytes.Equal(persisted, body) {
			record.Revision++
			if body, err = json.Marshal(record); err != nil {
				return err
			}
			body = append(body, '\n')
			if err := atomicWriteInDirectory(receiptPath, body, 0600); err != nil {
				persisted = nil
				return err
			}
			persisted = body
		} else if !queueSynced {
			if err := syncDirectory(filepath.Dir(receiptPath)); err != nil {
				return err
			}
		}
		queueSynced = true
		dirty = false
		return nil
	}
	var failures []error
	keep := false
	var cancellation error
	countedRollback := false
	yielded := false
	rememberReceipt := func() error {
		if err := checkOpenIndexEntry(unix.AT_FDCWD, checkout, checkoutDir, unix.S_IFDIR); err != nil {
			return err
		}
		token, err := readRetirementDirectoryToken(checkoutDir)
		if retirementDiscoveryWitness.decide(observeRetirementToken(checkoutToken, token, err)) == retirementRefuse {
			return fmt.Errorf("%w: checkout directory token for %q changed: %v", errRetirementUnknown, checkout, err)
		}
		if record.ReceiptOrigin == "" && originalCheckout != checkout {
			record.ReceiptOrigin = originalCheckout
		}
		previous := record.Checkout
		record.Checkout, record.CheckoutToken, record.CheckoutIdentity = checkout, checkoutToken, &identity
		record.GitDirectory = gitDir
		unwitnessed = false
		if err := save(); err != nil {
			return err
		}
		if previous != checkout {
			c.log("retire-index: rebound pending checkout from %q to %q", previous, checkout)
		}
		return nil
	}
	attempt := func(name string, status retirementStatus, scope map[string]retirementRemoval) bool {
		remember := func(removal retirementRemoval) error {
			if err := targets.addRemoval(name, removal); err != nil {
				return err
			}
			record.Removals[name] = removal
			delete(record.RetryTargets, name)
			return rememberReceipt()
		}
		removal, recorded := record.Removals[name]
		retry, retrying := record.RetryTargets[name]
		if !requested && !recorded && !retrying {
			return true
		}
		if !requested && recorded && !completeRetirementDirectoryIdentity(removal) {
			markOpaque()
			keep = true
			c.log("retire-index %q: %v: pending index directory has no saved token", filepath.Join(checkout, name), errRetirementUnknown)
			return false
		}
		if !recorded && len(record.UnwitnessedTargets) != 0 {
			if requested {
				failures = append(failures, fmt.Errorf("%w: pending directory %q has no saved witness", errRetirementUnknown, filepath.Join(checkout, name)))
			}
			return true
		}
		// A recorded index at the checkout's former canonical hash was
		// already tied to this checkout before it moved.
		origin := record.ReceiptOrigin
		if origin == "" {
			origin = originalCheckout
		}
		witnessedHistorical := recorded && completeRetirementDirectoryIdentity(removal) &&
			name == ".codegraph-worktree-"+checkoutHash(origin)[:24]
		resume := record.VerificationCheckpoint
		if !resume.valid() || resume.Directory != name || resume.DirectoryToken != removal.DirectoryToken {
			resume = nil
		}
		var progress *retirementVerificationYield
		admit := func(persist func() error, closed time.Time) (context.Context, func(), error) {
			if record.startDeadline(c.retirementNow(), c.retirementCloseTime(queueDir, closed)) {
				if err := persist(); err != nil {
					return nil, nil, err
				}
			}
			if c.retirementMode == retirementEnqueue {
				return nil, nil, errRetirementDeferred
			}
			if observation.admitVerifier != nil {
				verifyCtx, release, err := observation.admitVerifier(ctx)
				if err == nil {
					ctx = verifyCtx
				}
				return verifyCtx, release, err
			}
			return ctx, func() {}, nil
		}
		err := c.retireDirectory(ctx, retirementDirectoryInput{
			checkout: checkout, checkoutDir: checkoutDir, name: name, status: status, scope: scope,
			removal: removal, retry: retry, targets: targets, recorded: recorded,
			cancel: scope == nil && cancellation != nil, witnessedHistorical: witnessedHistorical,
			resume: resume, remember: remember, admit: admit,
		})
		var deferRetry *retirementDirectoryRetry
		switch {
		case errors.As(err, &deferRetry):
			if record.RetryTargets == nil {
				record.RetryTargets = make(map[string]retirementDirectoryRetry)
			}
			canonical := filepath.Base(deferRetry.Path)
			record.RetryTargets[canonical] = *deferRetry
			targets.retries[deferRetry.Identity] = *deferRetry
			record.startDeadline(c.retirementNow(), time.Time{})
			if err := rememberReceipt(); err != nil {
				failures = append(failures, err)
			}
			keep = true
			return false
		case errors.Is(err, errRetirementRetryTargetChanged):
			c.log("retire-index %q: %v", checkout, err)
			markOpaque()
			if _, pending := record.RetryTargets[name]; pending {
				delete(record.RetryTargets, name)
				dirty = true
			}
			if requested {
				failures = append(failures, err)
				return false
			}
		case errors.As(err, &progress):
			markOpaque()
			keep, yielded = true, true
			checkpoint := progress.checkpoint
			checkpoint.Directory = name
			record.VerificationCheckpoint = &checkpoint
			if err := save(); err != nil {
				failures = append(failures, err)
			}
			return false
		case errors.Is(err, errRetirementDeferred):
			markOpaque()
			keep = true
			return false
		case errors.Is(err, errLegacyBusy):
			c.log("retire-index %q: %v", filepath.Join(checkout, name), err)
			if retrying {
				markOpaque()
			}
			if c.retirementHeld != nil && status.Mode == "shared" && status.State == "ready" &&
				status.IndexPath != "" && completeRetirementDirectoryIdentity(record.Removals[name]) {
				markOpaque()
				c.retirementHeld(checkout, record.Removals[name].DirectoryPath, checkoutDir)
			}
			keep = true
			return false
		case errors.Is(err, errRetirementIneligible):
			if scope == nil {
				cancellation = err
			} else {
				c.log("retire-index %q: %v", filepath.Join(checkout, name), err)
			}
			delete(record.Removals, name)
			delete(record.RetryTargets, name)
			dirty = true
			if resume != nil {
				record.VerificationCheckpoint = nil
			}
		case errors.Is(err, errRetirementRolledBack):
			keep = true
			if resume != nil {
				record.VerificationCheckpoint = nil
			}
			receipt := record.Removals[name]
			reset := retirementRemoval{Directory: receipt.Directory, DirectoryPath: receipt.DirectoryPath, DirectoryToken: receipt.DirectoryToken, DirectoryBirth: receipt.DirectoryBirth, Aliases: receipt.Aliases, RequiredAlias: receipt.RequiredAlias}
			if receipt.RequiredAlias != "" {
				reset.Files = receipt.ReleasedFiles
			}
			record.Removals[name] = reset
			if !countedRollback {
				record.ConservativeRollbacks++
				countedRollback = true
				c.reportRetirementRollbacks(checkout, record.ConservativeRollbacks)
			}
			dirty = true
		case errors.Is(err, errRetirementUnknown):
			var completed *retirementCompletedUnknown
			if resume != nil && errors.As(err, &completed) {
				record.VerificationCheckpoint = nil
				dirty = true
			}
			markOpaque()
			c.log("retire-index %q: %v", checkout, err)
			if c.retirementMode == retirementEnqueue && status.Mode == "shared" && status.State == "ready" &&
				!completeRetirementDirectoryIdentity(record.Removals[name]) {
				failures = append(failures, err)
			}
			keep = true
			return false
		case err != nil:
			failures = append(failures, fmt.Errorf("retire-index %q: %w", checkout, err))
			keep = true
			return false
		default:
			if retrying {
				delete(record.RetryTargets, name)
				dirty = true
			}
			if _, exists := record.Removals[name]; exists {
				delete(record.Removals, name)
				dirty = true
			}
			if resume != nil {
				record.VerificationCheckpoint = nil
				dirty = true
			}
		}
		return true
	}
	finish := func() error {
		if err := ctx.Err(); err != nil {
			return errors.Join(errors.Join(failures...), err)
		}
		if len(record.UnwitnessedTargets) != 0 || len(record.RetryTargets) != 0 || len(record.Removals) != 0 {
			if dirty {
				return errors.Join(errors.Join(failures...), save())
			}
			return errors.Join(failures...)
		}
		if keep {
			if newReceipt && len(persisted) == 0 {
				return errors.Join(failures...)
			}
			if witnessed {
				return errors.Join(errors.Join(failures...), removeRetirementReceipt(queueDir, pending))
			}
			if !dirty {
				return errors.Join(failures...)
			}
			return errors.Join(errors.Join(failures...), save())
		}
		if unwitnessed {
			c.log("pending retirement %q: %v: no original index directory could be verified", pending, errRetirementUnknown)
			return nil
		}
		if cancellation != nil {
			c.log("retire-index %q: %v", checkout, cancellation)
		}
		return errors.Join(errors.Join(failures...), removeRetirementReceipt(queueDir, pending))
	}
	discardedRetry := false
	for name, retry := range record.RetryTargets {
		if cause := retry.check(checkout, checkoutDir); errors.Is(cause, errRetirementRetryTargetChanged) {
			c.log("retire-index %q: %v", checkout, cause)
			if requested {
				failures = append(failures, cause)
			}
			markOpaque()
			delete(record.RetryTargets, name)
			dirty, discardedRetry = true, true
		}
	}
	if discardedRetry && !requested && len(record.RetryTargets) == 0 && len(record.Removals) == 0 {
		return finish()
	}
	onlyRecovery := !requested && len(recovery) > 0 && len(recovery) == len(record.Removals) && len(record.RetryTargets) == 0
	blockedRecovery := false
	hidden := make(map[string]retirementRemoval)
	for _, name := range recovery {
		if discardedRetry && c.retirementMode == retirementEnqueue {
			continue
		}
		removal := record.Removals[name]
		_, _, indexErr := retirementIndexPath(checkout, name, removal, true)
		if removal.Marker != "" && indexErr != nil && retirementIndexInvisible(checkout, checkoutDir, name, removal) {
			hidden[name] = removal
			markOpaque()
			keep = true
			if observation.hidden[name] != removal.Marker {
				if observation.hidden == nil {
					observation.hidden = make(map[string]string)
				}
				observation.hidden[name] = removal.Marker
				record.ConservativeRollbacks++
				dirty = true
				c.log("retire-index %q: one-hour retirement deadline at risk: %v: marked index invisible in this view",
					filepath.Join(checkout, name), errRetirementUnknown)
				c.reportRetirementRollbacks(checkout, record.ConservativeRollbacks)
			}
			continue
		}
		if !attempt(name, retirementStatus{}, nil) {
			blockedRecovery = true
			markOpaque()
		}
	}
	if countedRollback && !requested && !blockedRecovery && ctx.Err() == nil {
		if err := finish(); err != nil {
			return err
		}
		return errRetirementRolledBack
	}
	if onlyRecovery || blockedRecovery || countedRollback || ctx.Err() != nil {
		return finish()
	}
	if len(hidden) != 0 {
		names := slices.AppendSeq(slices.Collect(maps.Keys(record.Removals)), maps.Keys(record.RetryTargets))
		slices.Sort(names)
		for _, name := range slices.Compact(names) {
			if !slices.Contains(recovery, name) {
				attempt(name, retirementStatus{IndexPath: filepath.Join(checkout, name)}, hidden)
				if yielded {
					break
				}
			}
		}
		return finish()
	}
	if len(recovery) > 0 && dirty && len(record.Removals) > 0 {
		if err := save(); err != nil {
			return err
		}
	}
	status, err := c.retirementStatus(ctx, checkout)
	switch {
	case errors.Is(err, errRetirementUnknown):
		markOpaque()
		c.log("retire-index %q: %v", checkout, err)
		keep = true
		return finish()
	case err != nil:
		failures = append(failures, err)
		keep = true
		return finish()
	}
	if err := checkOpenIndexEntry(unix.AT_FDCWD, checkout, checkoutDir, unix.S_IFDIR); err != nil {
		return err
	}
	names := []string{".codegraph", ".codegraph-worktree-" + checkoutHash(checkout)[:24]}
	switch status.Mode {
	case "shared":
		names = append(names, filepath.Base(status.IndexPath))
		var gitLink unix.Stat_t
		gitErr := unix.Fstatat(checkoutDir, ".git", &gitLink, unix.AT_SYMLINK_NOFOLLOW)
		if gitErr != nil && !errors.Is(gitErr, os.ErrNotExist) {
			return fmt.Errorf("%w: inspect worktree registry link in %q: %v", errRetirementUnknown, checkout, gitErr)
		}
		if requested && gitLink.Mode&unix.S_IFMT == unix.S_IFREG {
			entries, err := os.ReadDir(fmt.Sprintf("/proc/self/fd/%d", checkoutDir))
			if err != nil {
				return fmt.Errorf("%w: enumerate checkout %q for legacy index directories: %v", errRetirementUnknown, checkout, err)
			}
			for _, entry := range entries {
				if isHistoricalRetirementIndex(entry.Name()) {
					names = append(names, entry.Name())
				}
			}
		}
	case "local":
		cancellation = fmt.Errorf("%w: index mode is %q", errRetirementIneligible, status.Mode)
	default:
		c.log("retire-index %q: %v: unrecognized index mode (%s)", checkout, errRetirementUnknown, retirementPrivateBytes([]byte(status.Mode)))
		markOpaque()
		keep = true
		return finish()
	}
	for name, removal := range record.Removals {
		if !slices.Contains(names, name) && !slices.Contains(recovery, name) {
			if cancellation == nil && !completeRetirementDirectoryIdentity(removal) && !removal.legacyFormat() {
				keep = true
				failures = append(failures, fmt.Errorf("%w: pending retirement directory %q is outside current index targets", errRetirementUnknown, filepath.Join(checkout, name)))
				continue
			}
			names = append(names, name)
		}
	}
	for name := range record.RetryTargets {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		if !slices.Contains(recovery, name) {
			attempt(name, status, nil)
			if yielded {
				break
			}
		}
	}
	return finish()
}

func (c Consumer) reportRetirementRollbacks(checkout string, rollbacks int) {
	if rollbacks >= 2 {
		c.log("retire-index %q: one-hour retirement deadline at risk after %d consecutive conservative rollbacks", checkout, rollbacks)
	}
}

func (r *pendingIndexDeletion) startDeadline(now, closed time.Time) bool {
	if !r.EligibleAt.IsZero() {
		return false
	}
	r.EligibleAt = now
	if r.Deadline.IsZero() {
		r.Deadline = now.Add(retirementDeadline)
		if !closed.IsZero() && closed.Before(now) {
			r.Deadline = closed.Add(retirementDeadline)
		}
	}
	return true
}

func retirementLastClose(dir int) time.Time {
	var directory unix.Stat_t
	if err := unix.Fstat(dir, &directory); err != nil {
		return time.Time{}
	}
	closed := time.Unix(directory.Mtim.Unix())
	entries, err := os.ReadDir(fmt.Sprintf("/proc/self/fd/%d", dir))
	if err != nil {
		return time.Time{}
	}
	database := false
	for _, entry := range entries {
		var stat unix.Stat_t
		if err := unix.Fstatat(dir, entry.Name(), &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return time.Time{}
		}
		changed := time.Unix(stat.Ctim.Unix())
		switch entry.Name() {
		case legacyDatabase + "-wal", legacyDatabase + "-shm":
			return time.Time{}
		case legacyDatabase:
			database = stat.Mode&unix.S_IFMT == unix.S_IFREG && !changed.After(closed)
			if !database {
				return time.Time{}
			}
		default:
			if !changed.Before(closed) {
				return time.Time{}
			}
		}
	}
	if !database {
		return time.Time{}
	}
	return closed
}

type retirementDirectoryInput struct {
	checkout            string
	checkoutDir         int
	name                string
	status              retirementStatus
	scope               map[string]retirementRemoval
	removal             retirementRemoval
	retry               retirementDirectoryRetry
	targets             retirementTargetClaims
	recorded            bool
	cancel              bool
	witnessedHistorical bool
	resume              *retirementCheckpoint
	remember            func(retirementRemoval) error
	admit               func(func() error, time.Time) (context.Context, func(), error)
}

func (c Consumer) retireDirectory(ctx context.Context, in retirementDirectoryInput) error {
	removal, recorded, witnessedHistorical := in.removal, in.recorded, in.witnessedHistorical
	legacy := recorded && removal.legacyFormat()
	started := len(removal.Files) != 0 && !legacy
	retrying := in.retry.Path != ""
	kind := retirementNewTarget
	savedAlias := removal.RequiredAlias
	requiredAlias := removal.requiredAlias()
	if recorded {
		kind = removal.identityKind(false)
	} else if retrying {
		kind = retirementTokenlessRetry
		savedAlias = in.retry.Alias
		if in.retry.Alias != filepath.Base(in.retry.Path) {
			requiredAlias = in.retry.Alias
		}
	}
	if in.cancel && !recorded {
		return nil
	}
	path, alias, err := retirementIndexPath(in.checkout, in.name, removal, recorded && !legacy)
	if retrying && (errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR) || err == nil && path != in.retry.Path) {
		return in.retry.changed(in.checkout)
	}
	if errors.Is(err, os.ErrNotExist) && !recorded {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: resolve pending index directory (%s): %v", errRetirementUnknown, retirementPrivatePaths([]string{filepath.Join(in.checkout, in.name)}), err)
	}
	canonical := filepath.Base(path)
	if in.cancel && !sameRetirementIndexPath(path, in.status.IndexPath) {
		return fmt.Errorf("%w: local status cannot cancel pending index %q (%s)", errRetirementUnknown, path, retirementPrivatePaths([]string{in.status.IndexPath}))
	}
	dir, err := unix.Openat(in.checkoutDir, canonical, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if retrying && (errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR)) {
		return in.retry.changed(in.checkout)
	}
	if errors.Is(err, os.ErrNotExist) && !recorded {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: open pending index directory %q: %v", errRetirementUnknown, path, err)
	}
	defer unix.Close(dir)
	directory, err := openIndexIdentity(in.checkoutDir, canonical, dir, unix.S_IFDIR)
	if err != nil {
		return err
	}
	if retrying {
		if err := in.retry.checkDirectory(in.checkout, directory); err != nil {
			return err
		}
	}
	discovery := !recorded && !retrying
	if discovery {
		blocked, err := in.targets.observesRetry(in.checkout, in.checkoutDir, directory)
		if blocked || err != nil {
			return err
		}
	}
	token, stage, err := inspectRetirementDirectoryToken(dir)
	if owner, protected := in.targets.tokens[token]; protected && owner != in.name {
		if discovery {
			return nil
		}
		return fmt.Errorf("%w: retirement of %q shares the directory token of %q", errRetirementUnknown, path, filepath.Join(in.checkout, owner))
	}
	if recorded && !legacy && kind.decide(observeRetirementToken(removal.DirectoryToken, token, err)) == retirementRefuse ||
		err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: index directory token at %q could not be verified: %v", errRetirementUnknown, path, err)
	}
	checkDiscoveryAliases := func() error {
		if !discovery {
			return nil
		}
		return in.targets.checkDiscoveryAliases(in.checkoutDir, path, token, directory, false)
	}
	if err := checkDiscoveryAliases(); err != nil {
		return err
	}
	checkDirectoryPath := func() error {
		if err := checkOpenIndexEntry(unix.AT_FDCWD, in.checkout, in.checkoutDir, unix.S_IFDIR); err != nil {
			return err
		}
		if err := checkOpenIndexEntry(in.checkoutDir, canonical, dir, unix.S_IFDIR); err != nil {
			return err
		}
		aliasAction := kind.decide(retirementAliasChanged)
		if aliasAction == retirementRestore || aliasAction == retirementRemoveRecoveryLinks {
			return nil
		}
		for i, spelling := range [...]string{alias, requiredAlias} {
			if i == 1 && (spelling == "" || spelling == alias) {
				continue
			}
			matches, err := retirementDirectoryEntryMatches(in.checkoutDir, spelling, directory, 0)
			switch kind.decide(observeRetirementAlias(matches, err)) {
			case retirementDropRetry:
				return in.retry.changed(in.checkout)
			case retirementRefuse:
				return fmt.Errorf("%w: index alias %q changed: %v", errRetirementUnknown, filepath.Join(in.checkout, spelling), err)
			}
		}
		return checkDiscoveryAliases()
	}
	persist := in.remember
	priorAliases := removal.Aliases
	witnessedAliases := sync.OnceValues(func() ([]string, error) {
		known := append(slices.Clone(priorAliases), in.name, alias)
		if requiredAlias != "" {
			known = append(known, requiredAlias)
		}
		return retirementDirectoryAliases(in.checkoutDir, canonical, directory, known)
	})
	tokenSynced := false
	remember := func(record retirementRemoval) error {
		if err := checkDiscoveryAliases(); err != nil {
			return err
		}
		aliases, err := witnessedAliases()
		if err != nil {
			return err
		}
		if !tokenSynced {
			if err := syncRetirementDirectoryToken(dir, token); err != nil {
				return fmt.Errorf("sync index directory token at %q: %w", path, err)
			}
			tokenSynced = true
		}
		record.Directory, record.DirectoryPath, record.DirectoryToken, record.Aliases = directory, path, token, aliases
		record.RequiredAlias = savedAlias
		if savedAlias != "" && requiredAlias == "" {
			record.RequiredAlias = canonical
		}
		return persist(record)
	}

	rememberTarget := func(cause error) error {
		if !recorded && !retrying && token != "" {
			if err := verifyRetirementIndexToken(in.checkout, path, token, directory, removal.DirectoryPath); err != nil {
				return err
			}
			if err := remember(retirementRemoval{Directory: directory}); err != nil {
				return fmt.Errorf("record pending index after %v: %w", cause, err)
			}
		}
		return cause
	}
	var files []legacyFile
	if !removal.Released {
		files, err = legacyFiles(dir)
		if err != nil {
			return rememberTarget(fmt.Errorf("%w: enumerate legacy entries in %q: %v", errRetirementUnknown, path, err))
		}
		if len(files) == 0 && !recorded && !retrying {
			var stat unix.Stat_t
			if err := unix.Fstatat(dir, retirementMarker, &stat, unix.AT_SYMLINK_NOFOLLOW); errors.Is(err, os.ErrNotExist) {
				return nil
			}
		}
	}
	if err := unix.Flock(dir, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			busy := fmt.Errorf("%w: canonical index directory %q", errLegacyBusy, path)
			if token == "" && (retrying || in.status.Mode == "shared" && in.status.State == "ready") {
				if err := unix.Flock(dir, unix.LOCK_SH|unix.LOCK_NB); err != nil {
					if !errors.Is(err, unix.EWOULDBLOCK) {
						return fmt.Errorf("%w: cannot bind busy index directory %q: %v", errRetirementUnknown, path, err)
					}
					if err := checkDirectoryPath(); err != nil {
						return err
					}
					if recorded || retrying {
						return busy
					}
					if err := in.targets.checkDiscoveryAliases(in.checkoutDir, path, token, directory, true); err != nil {
						return err
					}
					return &retirementDirectoryRetry{Path: path, Identity: directory, Alias: alias}
				}
				if err := checkDirectoryPath(); err != nil {
					return err
				}
				if retrying {
					return busy
				}
				token, err = readRetirementDirectoryToken(dir)
				if errors.Is(err, os.ErrNotExist) {
					staged, stageErr := stageRetirementDirectoryToken(dir)
					if stageErr != nil {
						return fmt.Errorf("stage directory token at %q: %w", path, stageErr)
					}
					token, err = publishReaderHeldDirectoryToken(dir, staged)
				}
				if err != nil {
					return fmt.Errorf("bind reader-held index directory %q: %w", path, err)
				}
			}
			return rememberTarget(busy)
		}
		return rememberTarget(fmt.Errorf("%w: lock canonical index directory %q: %v", errRetirementUnknown, path, err))
	}
	closed := retirementLastClose(dir)
	if retrying || discovery {
		if err := checkDirectoryPath(); err != nil {
			return err
		}
	}
	oldLock := removal.Lock
	if legacy {
		observed, err := legacyFiles(dir)
		originals := removal.Files
		if err != nil || directory != removal.Directory || len(observed) == 0 || observed[0].Name != legacyDatabase ||
			len(originals) != 0 && !slices.EqualFunc(observed, originals, func(a, b legacyFile) bool {
				return sameLegacyFile(a, b) && a.Size == b.Size && a.Changed == b.Changed
			}) {
			return fmt.Errorf("%w: old retirement receipt for %q lacks an intact original set: %v", errRetirementUnknown, path, err)
		}
		if oldLock.Inode != 0 {
			liveLock, err := legacyFileAt(dir, legacyLock)
			if err != nil || liveLock.Identity != oldLock {
				return fmt.Errorf("%w: sidecar for old retirement receipt at %q differs from the witnessed inode: %v", errRetirementUnknown, path, err)
			}
		}
		if err := verifyRetirementLinks(dir, nil, false); err != nil {
			return err
		}
		if _, err := checkRetirementMarker(dir, ""); err != nil {
			return err
		}
		if _, err := legacyFileAt(dir, retirementMainStage); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: staged rollback main in %q cannot be ruled out: %v", errRetirementUnknown, path, err)
		}
		files, removal = observed, retirementRemoval{}
	}
	if stage != "" {
		if err := verifyRetirementIndexToken(in.checkout, path, token, directory, removal.DirectoryPath); err != nil {
			return err
		}
	}
	if token == "" || stage != "" {
		current, err := ensureRetirementDirectoryToken(dir)
		if err != nil || token != "" && token != current {
			return fmt.Errorf("%w: publish index directory token at %q: %v", errRetirementUnknown, path, err)
		}
		token = current
	}
	if err := verifyRetirementIndexToken(in.checkout, path, token, directory, removal.DirectoryPath); err != nil {
		return err
	}
	marked, err := checkRetirementMarker(dir, removal.Marker)
	if err != nil {
		return rememberTarget(err)
	}
	if recorded && !legacy {
		kind = removal.identityKind(marked)
	}
	checkLocation := func() error {
		if err := checkDirectoryPath(); err != nil {
			return err
		}
		witness, err := readRetirementDirectoryToken(dir)
		if kind.decide(observeRetirementToken(token, witness, err)) == retirementRefuse {
			return fmt.Errorf("%w: index directory token at %q changed: %v", errRetirementUnknown, path, err)
		}
		return nil
	}
	if err := checkLocation(); err != nil {
		return err
	}
	if retrying && in.scope != nil {
		witness := retirementRemoval{Directory: directory, DirectoryPath: path, DirectoryToken: token}
		if err := verifyIndependentRetirementTarget(in.checkout, in.checkoutDir, in.name, witness, in.scope); err != nil {
			return err
		}
	}
	refresh := func() error {
		if !recorded || legacy || (!started && removal.Database == nil && !removal.Released) {
			return nil
		}
		oldPath := removal.DirectoryPath
		if oldPath == path && kind.decide(retirementIdentitySame) != retirementRemoveRecoveryLinks {
			return nil
		}
		if err := remember(removal); err != nil {
			return err
		}
		removal.Directory, removal.DirectoryPath, removal.DirectoryToken = directory, path, token
		if oldPath != path {
			c.log("retire-index: rebound pending index from %q to %q", oldPath, path)
		}
		return nil
	}
	if removal.Released {
		if !validReleasedRetirement(removal) {
			return fmt.Errorf("%w: released cancellation has no verified restored set for %q", errRetirementUnknown, path)
		}
		if !marked {
			removal.ReleasedFiles, err = bindRetirementFiles(ctx, dir, kind, removal.ReleasedFiles, true)
			if err != nil {
				return err
			}
			if err := refresh(); err != nil {
				return err
			}
			return c.finishReleasedRetirement(ctx, path, dir, removal, checkLocation)
		}
	}
	if in.cancel && !started && !marked && removal.Database == nil {
		return checkOpenIndexEntry(unix.AT_FDCWD, in.checkout, in.checkoutDir, unix.S_IFDIR)
	}
	hasDatabase := removal.Released || len(files) > 0 && files[0].Name == legacyDatabase
	lock, err := lockRetirementEntry(dir, legacyLock, hasDatabase && !started && removal.Database == nil)
	if err != nil {
		if errors.Is(err, errLegacyBusy) {
			return rememberTarget(err)
		}
		return err
	}
	defer unix.Close(lock)
	sidecar, err := openIndexIdentity(dir, legacyLock, lock, unix.S_IFREG)
	if err != nil {
		return err
	}
	if legacy && oldLock.Inode != 0 && oldLock != sidecar {
		return fmt.Errorf("%w: sidecar at %q changed during old receipt recovery", errRetirementUnknown, path)
	}
	if birth, err := retirementFileBirth(lock, legacyLock); err == nil {
		removal.LockBirth = &birth
	}
	removal.Lock = sidecar
	checkDirectory := func() error {
		if err := checkLocation(); err != nil {
			return err
		}
		return checkOpenIndexEntry(dir, legacyLock, lock, unix.S_IFREG)
	}
	if err := checkDirectory(); err != nil {
		return err
	}
	recordedUnlink := removal.Staging || started || removal.Aliased || removal.Complete || removal.Canceled || removal.Restoring || removal.Marker != ""
	validFiles := validRetirementFiles(removal.Files)
	if removal.Staging {
		validFiles = removal.Marker == "" && !removal.Restoring && !removal.Complete && !removal.Canceled && !removal.Released &&
			removal.Database == nil && validStagedRetirementFiles(removal.Files)
	}
	if (recordedUnlink && !validFiles) ||
		(removal.Complete && (!removal.Aliased || removal.Canceled || removal.Restoring)) ||
		(removal.Restoring && (!removal.Aliased || removal.Canceled)) ||
		(!removal.Released && len(removal.ReleasedFiles) != 0) ||
		(removal.RetryAfterRollback && !removal.Restoring && !removal.Canceled) {
		return fmt.Errorf("%w: incomplete or conflicting unlink receipt for %q", errRetirementUnknown, path)
	}
	if recorded && savedAlias != "" && !started && removal.Database == nil {
		return fmt.Errorf("%w: converted retirement retry at %q has no file witness", errRetirementUnknown, path)
	}
	if removal.Restoring && !marked {
		return fmt.Errorf("%w: rollback intent for %q has no durable retirement marker", errRetirementUnknown, path)
	}
	_, aliasErr := legacyFileAt(dir, retirementAlias)
	if aliasErr != nil && !errors.Is(aliasErr, os.ErrNotExist) {
		return rememberTarget(fmt.Errorf("%w: inspect database recovery link in %q: %v", errRetirementUnknown, path, aliasErr))
	}
	if removal.Complete && len(files) != 0 {
		return fmt.Errorf("%w: legacy entries were visible before locking completed retirement in %q", errRetirementUnknown, path)
	}
	if removal.Complete && errors.Is(aliasErr, os.ErrNotExist) {
		if err := refresh(); err != nil {
			return err
		}
		return c.confirmCompletedRetirement(ctx, path, dir, removal.Marker)
	}
	dbName := legacyDatabase
	if aliasErr == nil {
		if !started {
			return fmt.Errorf("%w: unowned database recovery link in %q", errRetirementUnknown, path)
		}
		dbName = retirementAlias
	} else if !hasDatabase || removal.Aliased && !removal.Canceled {
		return rememberTarget(fmt.Errorf("%w: missing database recovery link in %q", errRetirementUnknown, path))
	}
	db, err := lockRetirementEntry(dir, dbName, false)
	if err != nil {
		if errors.Is(err, errLegacyBusy) {
			return rememberTarget(err)
		}
		return err
	}
	defer unix.Close(db)
	check := func() error {
		if err := checkDirectory(); err != nil {
			return err
		}
		return checkOpenIndexEntry(dir, dbName, db, unix.S_IFREG)
	}
	dbIdentity, err := openIndexIdentity(dir, dbName, db, unix.S_IFREG)
	if err != nil {
		return err
	}
	if err := verifyRetirementFilesystem(dir, directory, dbIdentity); err != nil {
		return rememberTarget(fmt.Errorf("%q: %w", path, err))
	}
	if removal.Released {
		removal.ReleasedFiles, err = bindRetirementFiles(ctx, dir, kind, removal.ReleasedFiles, false)
		if err != nil {
			return err
		}
		restored, err := legacyFiles(dir)
		if err != nil {
			return fmt.Errorf("%w: enumerate released originals in %q: %v", errRetirementUnknown, path, err)
		}
		if err := verifyOriginals(dir, restored, removal.ReleasedFiles, true); err != nil {
			return err
		}
		if err := refresh(); err != nil {
			return err
		}
		return c.finishReleasedRetirement(ctx, path, dir, removal, check)
	}
	if started && !removal.Staging {
		removal.Files, err = bindRetirementFiles(ctx, dir, kind, removal.Files, false)
		if err != nil {
			return err
		}
		if removal.Files[0].Identity != dbIdentity {
			return fmt.Errorf("%w: database reached through %q differs from the unlink receipt", errRetirementUnknown, filepath.Join(path, dbName))
		}
	}
	if removal.Database != nil {
		if removal.Database.Name != legacyDatabase || !validRetirementFile(*removal.Database) {
			return fmt.Errorf("%w: incomplete reset receipt for %q", errRetirementUnknown, path)
		}
		bound, err := bindRetirementFiles(ctx, dir, kind, []legacyFile{*removal.Database}, false)
		if err != nil {
			return err
		}
		if bound[0].Identity != dbIdentity {
			return fmt.Errorf("%w: database reached through %q differs from the reset receipt", errRetirementUnknown, filepath.Join(path, dbName))
		}
		removal.Database = &bound[0]
	}
	if err := refresh(); err != nil {
		return err
	}
	finishRemoval := func() error {
		return c.finishRetirement(ctx, path, dir, removal, check, remember)
	}
	if kind.decide(retirementIdentitySame) == retirementRemoveRecoveryLinks {
		return finishRemoval()
	}
	mark := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if removal.Staging {
			current, err := legacyFiles(dir)
			if err != nil {
				return fmt.Errorf("%w: enumerate originals before marking %q: %v", errRetirementUnknown, path, err)
			}
			if !slices.EqualFunc(removal.Files, current, sameLegacyFile) {
				return fmt.Errorf("%w: original set changed before marking %q", errRetirementUnknown, path)
			}
			witnesses, err := witnessLegacyRetirementSet(ctx, dir, current)
			if err != nil {
				return err
			}
			if err := verifyRetirementLinks(dir, witnesses, false); err != nil {
				return err
			}
			if err := check(); err != nil {
				return err
			}
			removal.Files, removal.Staging = witnesses, false
		}
		if removal.Marker == "" {
			var token [16]byte
			if _, err := rand.Read(token[:]); err != nil {
				return err
			}
			removal.Marker = fmt.Sprintf("%x", token)
			if err := remember(removal); err != nil {
				return err
			}
		}
		return publishRetirementMarker(dir, removal.Marker)
	}
	conservative := removal.Marker != ""
	cancelRemoval := func() error {
		if !started {
			return nil
		}
		if removal.Aliased {
			if err := mark(); err != nil {
				return err
			}
			if !removal.Restoring {
				removal.Restoring = true
				removal.RetryAfterRollback = conservative
				if err := remember(removal); err != nil {
					return err
				}
			}
			if err := restoreRetirementFiles(ctx, dir, db, removal.Files, check); err != nil {
				return err
			}
		}
		restored, err := legacyFiles(dir)
		if err != nil {
			return fmt.Errorf("%w: enumerate restored legacy entries in %q: %v", errRetirementUnknown, path, err)
		}
		if err := verifyOriginals(dir, restored, removal.Files, true); err != nil {
			return err
		}
		if !removal.Aliased {
			if err := mark(); err != nil {
				return err
			}
		}
		removal.Restoring, removal.Canceled = false, true
		if err := remember(removal); err != nil {
			return err
		}
		return finishRemoval()
	}
	// Complete is the intent to discard the last pinned links. Before it,
	// a marked transaction must restore the original set before discovery.
	if kind.decide(retirementIdentitySame) == retirementRestore {
		return cancelRemoval()
	}
	if removal.Staging {
		if !hasDatabase {
			return fmt.Errorf("%w: original database is absent during link staging in %q", errRetirementUnknown, path)
		}
		observed, err := legacyFiles(dir)
		if err != nil || !slices.Equal(files, observed) {
			return fmt.Errorf("%w: cannot verify changed legacy inventory in %q: %v", errRetirementUnknown, path, err)
		}
		if dbIdentity != files[0].Identity {
			return fmt.Errorf("%w: a different database stands at %q", errRetirementUnknown, filepath.Join(path, legacyDatabase))
		}
		originalName := dbName
		dbName = legacyDatabase
		if err := check(); err != nil {
			return err
		}
		redundant, err := redundantRetirementLinks(dir, removal.Files, !removal.Aliased)
		if err != nil {
			return err
		}
		if removal.Aliased && slices.EqualFunc(redundant, observed, sameLegacyFile) {
			removal.Files = redundant
			dbName = originalName
		} else {
			if removal.Aliased {
				removal.Aliased = false
				if err := remember(removal); err != nil {
					return err
				}
			}
			if err := removeRetirementLinks(ctx, dir, redundant, check); err != nil {
				return err
			}
			fresh, err := legacyFiles(dir)
			if err != nil || !slices.EqualFunc(files, fresh, sameLegacyFile) {
				return fmt.Errorf("%w: cannot verify refreshed inventory in %q: %v", errRetirementUnknown, path, err)
			}
			files = fresh
			removal = retirementRemoval{Directory: directory, Lock: sidecar, LockBirth: removal.LockBirth}
			if err := remember(removal); err != nil {
				return err
			}
			started = false
		}
	}
	if started {
		if err := verifyOriginals(dir, files, removal.Files, hasDatabase || !removal.Aliased); err != nil {
			return err
		}
	}
	if !recorded {
		removal = retirementRemoval{Directory: directory, DirectoryPath: path, DirectoryToken: token}
		if retrying || c.retirementMode == retirementEnqueue {
			current, err := legacyFiles(dir)
			if err != nil || !slices.Equal(files, current) {
				return fmt.Errorf("%w: legacy inventory changed while witnessing %q: %v", errRetirementUnknown, path, err)
			}
			removal.Files, err = witnessLegacyRetirementSet(ctx, dir, current)
			if err != nil {
				return err
			}
			if err := check(); err != nil {
				return err
			}
			started = true
		}
		if err := remember(removal); err != nil {
			return err
		}
		recorded = true
		if retrying && in.name == ".codegraph-worktree-"+checkoutHash(in.checkout)[:24] {
			witnessedHistorical = true
		}
	}
	if in.cancel || conservative {
		return cancelRemoval()
	}

	target := ""
	if in.scope != nil {
		if err := verifyIndependentRetirementTarget(in.checkout, in.checkoutDir, in.name, removal, in.scope); err != nil {
			return err
		}
		target = path
	}
	if isHistoricalRetirementIndex(in.name) && !witnessedHistorical && !sameRetirementIndexPath(path, in.status.IndexPath) {
		target = path
	}
	if c.retirementMode.owner() && target == "" {
		target = in.status.IndexPath
	}
	ctx, releaseSlot, err := in.admit(func() error { return remember(removal) }, closed)
	if err != nil {
		return err
	}
	defer releaseSlot()
	if err := check(); err != nil {
		return rememberTarget(err)
	}
	verdict, err := c.verifyRetirementContent(ctx, in.checkout, in.checkoutDir, target, in.resume)
	if err != nil {
		return rememberTarget(err)
	}
	lockedFiles, err := legacyFiles(dir)
	if err != nil {
		return rememberTarget(fmt.Errorf("%w: enumerate locked legacy entries in %q: %v", errRetirementUnknown, path, err))
	}
	if len(files) > 0 && len(lockedFiles) == 0 {
		return rememberTarget(fmt.Errorf("%w: legacy files in %q disappeared during the locked enumeration", errRetirementUnknown, path))
	}
	if !slices.Equal(files, lockedFiles) {
		return rememberTarget(fmt.Errorf("%w: legacy files in %q changed during content verification", errRetirementUnknown, path))
	}
	if err := check(); err != nil {
		return err
	}
	if in.scope != nil {
		if err := verifyIndependentRetirementTarget(in.checkout, in.checkoutDir, in.name, removal, in.scope); err != nil {
			return err
		}
	}
	switch verdict.action {
	case retirementContractFault:
		c.log("retire-index %q: retirement coverage failure: contract fault: route %q %s (%s)",
			path, verdict.route, verdict.reason, verdict.detail)
		if err := cancelRemoval(); err != nil {
			return err
		}
		return fmt.Errorf("%w: the %s reader broke its contract, so the index stays", errRetirementIneligible, verdict.route)
	case retirementCancelLocal:
		if !sameRetirementIndexPath(path, verdict.indexPath) {
			return fmt.Errorf("%w: local status cannot cancel pending index %q (%s)", errRetirementUnknown, path, retirementPrivatePaths([]string{verdict.indexPath}))
		}
		if err := cancelRemoval(); err != nil {
			return err
		}
		return fmt.Errorf("%w: verified index at %q is local", errRetirementIneligible, path)
	case retirementKeepPending:
		return rememberTarget(&retirementCompletedUnknown{reason: verdict.reason, detail: verdict.detail})
	}
	expectedPath := in.status.IndexPath
	if target != "" {
		expectedPath = target
	}
	if !sameRetirementIndexPath(verdict.indexPath, expectedPath) {
		return rememberTarget(fmt.Errorf("%w: verified index path changed during retirement of %q (%s)", errRetirementUnknown,
			path, retirementPrivatePaths([]string{expectedPath, verdict.indexPath})))
	}
	if err := verifyRetirementIndexToken(in.checkout, path, token, directory, removal.DirectoryPath); err != nil {
		return err
	}
	switch verdict.action {
	case retirementYield:
		checkpoint := *verdict.checkpoint
		checkpoint.DirectoryToken = token
		return &retirementVerificationYield{checkpoint: checkpoint}
	case retirementCancel:
		if err := cancelRemoval(); err != nil {
			return err
		}
		return fmt.Errorf("%w: shared index at %q has content check \"mismatch\"", errRetirementIneligible, path)
	case retirementRetire:
	default:
		return fmt.Errorf("%w: no retirement verdict for %q", errRetirementUnknown, path)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !started {
		receipts := slices.Clone(lockedFiles)
		for i := range receipts {
			if receipts[i].Identity.Device != directory.Device {
				return rememberTarget(fmt.Errorf("%w: legacy entry %q is on a different device", errRetirementUnknown, receipts[i].Name))
			}
			receipts[i].Link = retirementLink(receipts[i].Name)
		}
		removal = retirementRemoval{Directory: directory, Lock: sidecar, LockBirth: removal.LockBirth, Files: receipts, Staging: true}
		if err := remember(removal); err != nil {
			return err
		}
	}
	if !removal.Aliased {
		if err := retainRetirementFiles(ctx, dir, removal.Files, check); err != nil {
			return err
		}
		removal.Aliased = true
		if err := remember(removal); err != nil {
			return err
		}
	}
	if err := verifyRetirementLinks(dir, removal.Files, false); err != nil {
		return err
	}
	dbName = retirementAlias
	lockedFiles, err = legacyFiles(dir)
	if err != nil {
		return fmt.Errorf("%w: enumerate retained legacy entries in %q: %v", errRetirementUnknown, path, err)
	}
	if err := verifyOriginals(dir, lockedFiles, removal.Files, hasDatabase); err != nil {
		return err
	}
	if err := mark(); err != nil {
		return err
	}
	if err := c.unlinkLegacyFiles(ctx, path, dir, db, lockedFiles, check); err != nil {
		return err
	}
	removal.Complete = true
	if err := remember(removal); err != nil {
		return err
	}
	return finishRemoval()
}

func retirementDirectoryAliases(checkoutDir int, name string, identity retirementIdentity, prior []string) ([]string, error) {
	entries, err := os.ReadDir(fmt.Sprintf("/proc/self/fd/%d", checkoutDir))
	if err != nil {
		return nil, fmt.Errorf("%w: enumerate retirement directory aliases for %q: %v", errRetirementUnknown, name, err)
	}
	aliases := append(slices.Clone(prior), name)
	for _, entry := range entries {
		if entry.Name() == name || (!entry.IsDir() && entry.Type()&os.ModeSymlink == 0) {
			continue
		}
		var stat unix.Stat_t
		if err := unix.Fstatat(checkoutDir, entry.Name(), &stat, 0); errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ELOOP) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("%w: identify possible retirement alias (%s): %v", errRetirementUnknown, retirementPrivatePaths([]string{entry.Name()}), err)
		}
		if stat.Mode&unix.S_IFMT == unix.S_IFDIR && (retirementIdentity{uint64(stat.Dev), stat.Ino}) == identity {
			aliases = append(aliases, entry.Name())
		}
	}
	slices.Sort(aliases)
	return slices.Compact(aliases), nil
}

func retirementAliasesInvisible(checkoutDir int, name string, aliases []string) bool {
	if !slices.Contains(aliases, name) {
		return false
	}
	for _, alias := range aliases {
		if alias == "" || alias == "." || alias == ".." || filepath.Base(alias) != alias {
			return false
		}
		var stat unix.Stat_t
		if err := unix.Fstatat(checkoutDir, alias, &stat, 0); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

func retirementIndexInvisible(checkout string, checkoutDir int, name string, removal retirementRemoval) bool {
	aliases := removal.Aliases
	if removal.RequiredAlias != "" && removal.RequiredAlias != name && !slices.Contains(aliases, removal.RequiredAlias) {
		aliases = append(slices.Clone(aliases), removal.RequiredAlias)
	}
	if !retirementAliasesInvisible(checkoutDir, name, aliases) {
		return false
	}
	if !validRetirementDirectoryToken(removal.DirectoryToken) {
		return true
	}
	candidates, err := retirementDirectoryCandidates(checkout)
	if err != nil {
		return false
	}
	if removal.DirectoryPath != "" {
		candidates = append(candidates, removal.DirectoryPath)
	}
	_, err = matchRetirementDirectory(removal.DirectoryToken, candidates)
	return errors.Is(err, os.ErrNotExist)
}

func verifyIndependentRetirementTarget(checkout string, checkoutDir int, name string, removal retirementRemoval, hidden map[string]retirementRemoval) error {
	if !completeRetirementDirectoryIdentity(removal) {
		return fmt.Errorf("%w: visible directory %q has no pinned identity for scoped retirement", errRetirementUnknown, name)
	}
	for _, sibling := range slices.Sorted(maps.Keys(hidden)) {
		record := hidden[sibling]
		if record.DirectoryToken == removal.DirectoryToken && validRetirementDirectoryToken(record.DirectoryToken) {
			return fmt.Errorf("%w: duplicate directory token for marked index %q and scoped index %q", errRetirementUnknown, record.DirectoryPath, removal.DirectoryPath)
		}
		if !completeRetirementDirectoryIdentity(record) || !retirementIndexInvisible(checkout, checkoutDir, sibling, record) {
			return fmt.Errorf("%w: marked index %q cannot be ruled out as a scoped retirement target for %q", errRetirementUnknown, sibling, name)
		}
	}
	return nil
}

func completeRetirementDirectoryIdentity(removal retirementRemoval) bool {
	return filepath.IsAbs(removal.DirectoryPath) && filepath.Clean(removal.DirectoryPath) == removal.DirectoryPath &&
		validRetirementDirectoryToken(removal.DirectoryToken)
}

func verifyRetirementFilesystem(dir int, directory, database retirementIdentity) error {
	if directory.Device != database.Device {
		return fmt.Errorf("%w: directory and database are on different devices", errRetirementUnknown)
	}
	var filesystem unix.Statfs_t
	if err := unix.Fstatfs(dir, &filesystem); err != nil {
		return fmt.Errorf("%w: cannot identify the directory filesystem: %v", errRetirementUnknown, err)
	}
	if filesystem.Type == unix.OVERLAYFS_SUPER_MAGIC {
		return fmt.Errorf("%w: cannot retain a retirement inode on overlayfs", errRetirementUnknown)
	}
	return nil
}

func retirementFileBirth(fd int, entry string) (retirementBirth, error) {
	var stat unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_BTIME, &stat); err != nil {
		return retirementBirth{}, fmt.Errorf("%w: %s creation time is unavailable: %v", errRetirementUnknown, entry, err)
	}
	if stat.Mask&unix.STATX_BTIME == 0 {
		return retirementBirth{}, fmt.Errorf("%w: %s creation time is unavailable (statx mask 0x%x)", errRetirementUnknown, entry, stat.Mask)
	}
	return retirementBirth{Seconds: stat.Btime.Sec, Nanoseconds: stat.Btime.Nsec}, nil
}

func verifyOriginals(dir int, present, receipts []legacyFile, requireAll bool) error {
	if requireAll && len(present) != len(receipts) {
		return fmt.Errorf("%w: original legacy inventory differs from the unlink receipt", errRetirementUnknown)
	}
	for _, file := range present {
		index := slices.IndexFunc(receipts, func(receipt legacyFile) bool { return receipt.Name == file.Name })
		if index < 0 {
			return fmt.Errorf("%w: %q is absent from the unlink receipt", errRetirementUnknown, file.Name)
		}
		if err := verifyRetirementFile(dir, file.Name, receipts[index]); err != nil {
			return err
		}
	}
	return nil
}

func retirementLink(name string) string {
	return retirementAlias + strings.TrimPrefix(name, legacyDatabase)
}

func verifyRetirementLinks(dir int, receipts []legacyFile, allowMissing bool) error {
	for _, name := range legacyIndexNames {
		alias := retirementLink(name)
		index := slices.IndexFunc(receipts, func(file legacyFile) bool { return file.Name == name })
		if index < 0 {
			if _, err := legacyFileAt(dir, alias); !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("%w: cannot establish absence of unrecorded recovery link %q: %v", errRetirementUnknown, alias, err)
			}
			continue
		}
		if err := verifyRetirementFile(dir, alias, receipts[index]); err != nil && !(allowMissing && errors.Is(err, os.ErrNotExist)) {
			return err
		}
	}
	return nil
}

func retainRetirementFiles(ctx context.Context, dir int, files []legacyFile, check func() error) error {
	if err := verifyRetirementLinks(dir, files, true); err != nil {
		return err
	}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		if err := linkRetirementFile(dir, file.Name, file.Link, file); err != nil {
			return err
		}
	}
	return unix.Fsync(dir)
}

func linkRetirementFile(dir int, source, target string, file legacyFile) error {
	if err := verifyRetirementFile(dir, target, file); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fd, err := unix.Openat(dir, source, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("%w: open source for recovery link %q: %v", errRetirementUnknown, source, err)
	}
	defer unix.Close(fd)
	if err := checkOpenRetirementFile(dir, source, fd, file); err != nil {
		return err
	}
	if err := unix.Linkat(unix.AT_FDCWD, fmt.Sprintf("/proc/self/fd/%d", fd), dir, target, unix.AT_SYMLINK_FOLLOW); err != nil {
		return fmt.Errorf("link held legacy entry to %q: %w", target, err)
	}
	return checkOpenIndexEntry(dir, target, fd, unix.S_IFREG)
}

func checkRetirementMarker(dir int, owner string) (bool, error) {
	fd, err := unix.Openat(dir, retirementMarker, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: open retirement marker %q: %v", errRetirementUnknown, retirementMarker, err)
	}
	file := os.NewFile(uintptr(fd), retirementMarker)
	defer file.Close()
	if err := checkOpenIndexEntry(dir, retirementMarker, fd, unix.S_IFREG); err != nil {
		return false, err
	}
	body, err := io.ReadAll(io.LimitReader(file, int64(len(owner)+2)))
	if err != nil {
		return false, fmt.Errorf("%w: read retirement marker %q: %v", errRetirementUnknown, retirementMarker, err)
	}
	if owner == "" || string(body) != owner+"\n" {
		return false, fmt.Errorf("%w: retirement marker %q does not belong to this pending receipt", errRetirementUnknown, retirementMarker)
	}
	return true, nil
}

func publishRetirementEntry(dir int, source, target string) error {
	// Link the staged inode at the destination before removing its staging
	// name. An occupied destination makes the kernel refuse publication.
	if err := unix.Linkat(dir, source, dir, target, 0); err != nil {
		return err
	}
	if err := unix.Unlinkat(dir, source, 0); err != nil {
		return err
	}
	return unix.Fsync(dir)
}

func publishRetirementMarker(dir int, owner string) error {
	present, err := checkRetirementMarker(dir, owner)
	if err != nil {
		return err
	}
	if !present {
		file, err := os.CreateTemp(fmt.Sprintf("/proc/self/fd/%d", dir), retirementMarkerStagePrefix)
		if err != nil {
			return fmt.Errorf("stage retirement marker: %w", err)
		}
		defer os.Remove(file.Name())
		if _, err = file.WriteString(owner + "\n"); err == nil {
			err = file.Sync()
		}
		if err := errors.Join(err, file.Close()); err != nil {
			return fmt.Errorf("write retirement marker: %w", err)
		}
		if err := publishRetirementEntry(dir, filepath.Base(file.Name()), retirementMarker); err != nil {
			return fmt.Errorf("%w: publish retirement marker %q without replacement: %v", errRetirementUnknown, retirementMarker, err)
		}
		return nil
	}
	return unix.Fsync(dir)
}

func clearRetirementMarker(dir int, owner string) error {
	present, err := checkRetirementMarker(dir, owner)
	if err != nil {
		return err
	}
	if _, err := legacyFileAt(dir, retirementMainStage); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: staged rollback main %q cannot be ruled out: %v", errRetirementUnknown, retirementMainStage, err)
	}
	if present {
		if err := clearPublishedMarkerStages(dir); err != nil {
			return err
		}
		if err := unix.Unlinkat(dir, retirementMarker, 0); err != nil {
			return fmt.Errorf("clear verified retirement marker %q: %w", retirementMarker, err)
		}
	}
	return unix.Fsync(dir)
}

func clearPublishedMarkerStages(dir int) error {
	var marker unix.Stat_t
	if err := unix.Fstatat(dir, retirementMarker, &marker, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("%w: inspect owned retirement marker during stage cleanup: %v", errRetirementUnknown, err)
	}
	if marker.Nlink == 1 {
		return nil
	}
	entries, err := os.ReadDir(fmt.Sprintf("/proc/self/fd/%d", dir))
	if err != nil {
		return fmt.Errorf("%w: enumerate retirement marker stages: %v", errRetirementUnknown, err)
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), retirementMarkerStagePrefix) {
			continue
		}
		var stage unix.Stat_t
		if err := unix.Fstatat(dir, entry.Name(), &stage, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fmt.Errorf("%w: inspect possible retirement marker stage (%s): %v", errRetirementUnknown, retirementPrivatePaths([]string{entry.Name()}), err)
		}
		if stage.Dev == marker.Dev && stage.Ino == marker.Ino {
			if err := unix.Unlinkat(dir, entry.Name(), 0); err != nil {
				return fmt.Errorf("remove verified retirement marker stage %q: %w", entry.Name(), err)
			}
		}
	}
	return unix.Fsync(dir)
}

func restoreRetirementMain(dir, db int, file legacyFile) error {
	main, err := legacyFileAt(dir, legacyDatabase)
	switch {
	case err == nil && file.Identity == main.Identity:
		if err := checkOpenIndexEntry(dir, legacyDatabase, db, unix.S_IFREG); err != nil {
			return err
		}
		if err := verifyRetirementFile(dir, retirementMainStage, file); err == nil {
			return unix.Unlinkat(dir, retirementMainStage, 0)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("%w: inspect original main during rollback: %v", errRetirementUnknown, err)
	}
	if err := linkRetirementFile(dir, retirementAlias, retirementMainStage, file); err != nil {
		return err
	}
	if err := publishRetirementEntry(dir, retirementMainStage, legacyDatabase); err != nil {
		if errors.Is(err, unix.EEXIST) {
			return errors.Join(
				fmt.Errorf("%w: original main name %q is occupied during rollback, preserving the complete recovery set", errRetirementUnknown, legacyDatabase),
				unix.Unlinkat(dir, retirementMainStage, 0), unix.Fsync(dir))
		}
		return fmt.Errorf("publish rollback main without replacing an existing file: %w", err)
	}
	return checkOpenIndexEntry(dir, legacyDatabase, db, unix.S_IFREG)
}

func restoreRetirementFiles(ctx context.Context, dir, db int, files []legacyFile, check func() error) error {
	if err := verifyRetirementLinks(dir, files, false); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	for _, file := range files {
		if err := verifyRetirementFile(dir, file.Name, file); err != nil && !errors.Is(err, os.ErrNotExist) {
			if file.Name == legacyDatabase {
				return fmt.Errorf("%w: original main name %q is occupied during rollback, preserving the complete recovery set", errRetirementUnknown, file.Name)
			}
			return fmt.Errorf("%w: original name %q cannot be restored without replacement: %v", errRetirementUnknown, file.Name, err)
		}
	}
	if err := restoreRetirementMain(dir, db, files[0]); err != nil {
		return err
	}
	for _, file := range files[1:] {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		if err := checkOpenIndexEntry(dir, legacyDatabase, db, unix.S_IFREG); err != nil {
			return err
		}
		if err := linkRetirementFile(dir, file.Link, file.Name, file); err != nil {
			return err
		}
	}
	return unix.Fsync(dir)
}

func (c Consumer) completedLegacyInventory(dir int, path string) error {
	files, err := legacyFiles(dir)
	if err != nil {
		return fmt.Errorf("%w: enumerate completed retirement in %q: %v", errRetirementUnknown, path, err)
	}
	if len(files) != 0 {
		return fmt.Errorf("%w: legacy entries remain after recorded completion in %q", errRetirementUnknown, path)
	}
	switch _, err := legacyFileAt(dir, retirementDirectoryToken); {
	case err == nil:
		c.log("retire-index %q: cleanup inventory retained 1 known CodeGraph directory token", path)
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("%w: enumerate retained directory token in %q: %v", errRetirementUnknown, path, err)
	}
	return nil
}

func (c Consumer) confirmCompletedRetirement(ctx context.Context, path string, dir int, marker string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.completedLegacyInventory(dir, path); err != nil {
		return err
	}
	if err := verifyRetirementLinks(dir, nil, false); err != nil {
		return err
	}
	if err := clearRetirementMarker(dir, marker); err != nil {
		return err
	}
	c.log("retire-index %q: clearing completed receipt after verifying an empty legacy inventory and absent recovery links", path)
	return nil
}

func (c Consumer) finishRetirement(ctx context.Context, path string, dir int, removal retirementRemoval, check func() error, remember func(retirementRemoval) error) error {
	if removal.Complete {
		if err := c.completedLegacyInventory(dir, path); err != nil {
			return err
		}
		if err := removeRetirementLinks(ctx, dir, removal.Files, check); err != nil {
			return err
		}
		return clearRetirementMarker(dir, removal.Marker)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	files, err := legacyFiles(dir)
	if err != nil {
		return fmt.Errorf("%w: enumerate restored legacy entries in %q: %v", errRetirementUnknown, path, err)
	}
	if err := verifyOriginals(dir, files, removal.Files, true); err != nil {
		return err
	}
	removal.Released = true
	removal.ReleasedFiles = slices.Clone(removal.Files)
	if err := remember(removal); err != nil {
		return err
	}
	return c.finishReleasedRetirement(ctx, path, dir, removal, check)
}

func validReleasedRetirement(removal retirementRemoval) bool {
	if !removal.Canceled || removal.Complete || removal.Restoring || removal.Staging || removal.Database != nil || removal.Marker == "" ||
		!completeRetirementDirectoryIdentity(removal) ||
		!validRetirementFiles(removal.Files) || !validRetirementFiles(removal.ReleasedFiles) {
		return false
	}
	return slices.EqualFunc(removal.Files, removal.ReleasedFiles, func(a, b legacyFile) bool {
		return a.Name == b.Name && a.Link == b.Link && a.Size == b.Size && a.Digest == b.Digest
	})
}

func (c Consumer) finishReleasedRetirement(ctx context.Context, path string, dir int, removal retirementRemoval, check func() error) error {
	if err := removeRetirementLinks(ctx, dir, removal.ReleasedFiles, check); err != nil {
		return err
	}
	if err := clearRetirementMarker(dir, removal.Marker); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c.log("retire-index %q: clearing canceled receipt using the durable restored inventory", path)
	if removal.RetryAfterRollback {
		return errRetirementRolledBack
	}
	return nil
}

func removeRetirementLinks(ctx context.Context, dir int, files []legacyFile, check func() error) error {
	if err := verifyRetirementLinks(dir, files, true); err != nil {
		return err
	}
	for _, file := range slices.Backward(files) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		alias := file.Link
		if err := verifyRetirementFile(dir, alias, file); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := unix.Unlinkat(dir, alias, 0); err != nil {
			return fmt.Errorf("remove recovery link %q: %w", alias, err)
		}
	}
	return unix.Fsync(dir)
}

func sameLegacyFile(a, b legacyFile) bool {
	return a.Name == b.Name && a.Identity == b.Identity
}

func (c Consumer) unlinkLegacyFiles(ctx context.Context, path string, dir, db int, files []legacyFile, check func() error) (err error) {
	var bytes int64
	unlinked := 0
	defer func() {
		if unlinked > 0 {
			c.log("retire-index %s: %d bytes unlinked (logical file sizes, disk space returned is measured separately)", path, bytes)
		}
		if unlinked > 0 || err == nil {
			err = errors.Join(err, unix.Fsync(dir))
		}
	}()
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		if file.Name == legacyDatabase {
			if err := checkOpenIndexEntry(dir, file.Name, db, unix.S_IFREG); err != nil {
				return err
			}
		} else if _, err := legacyFileAt(dir, legacyDatabase); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: cannot verify the database in %q is absent before removing %q", errRetirementUnknown, path, file.Name)
		}
		if current, err := legacyFileAt(dir, file.Name); err != nil || current != file {
			return fmt.Errorf("%w: legacy entry %q changed before unlink", errRetirementUnknown, filepath.Join(path, file.Name))
		}
		if err := unix.Unlinkat(dir, file.Name, 0); err != nil {
			return fmt.Errorf("remove %q: %w", file.Name, err)
		}
		unlinked++
		bytes += file.Size
	}
	remaining, err := legacyFiles(dir)
	if err != nil {
		return err
	}
	if len(remaining) != 0 {
		return fmt.Errorf("%w: legacy files appeared in %q during unlink", errRetirementUnknown, path)
	}
	return nil
}

func lockRetirementEntry(dir int, name string, create bool) (int, error) {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	if create {
		flags |= unix.O_CREAT
	}
	fd, err := unix.Openat(dir, name, flags, 0600)
	if err != nil {
		return -1, fmt.Errorf("open retirement lock %q: %w", name, err)
	}
	if err = checkOpenIndexEntry(dir, name, fd, unix.S_IFREG); err == nil {
		err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
	}
	if err != nil {
		unix.Close(fd)
		if errors.Is(err, unix.EWOULDBLOCK) {
			return -1, fmt.Errorf("%w: %q", errLegacyBusy, name)
		}
		return -1, err
	}
	return fd, nil
}

func checkOpenIndexEntry(parent int, name string, fd int, fileType uint32) error {
	_, err := openIndexIdentity(parent, name, fd, fileType)
	return err
}

func openIndexIdentity(parent int, name string, fd int, fileType uint32) (retirementIdentity, error) {
	var held, current unix.Stat_t
	if err := unix.Fstat(fd, &held); err != nil {
		return retirementIdentity{}, err
	}
	if err := unix.Fstatat(parent, name, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return retirementIdentity{}, fmt.Errorf("%w: look up %q: %v", errRetirementUnknown, name, err)
	}
	if uint32(held.Mode)&unix.S_IFMT != fileType || held.Dev != current.Dev || held.Ino != current.Ino {
		return retirementIdentity{}, fmt.Errorf("%w: %q has an unsupported type or was replaced", errRetirementUnknown, name)
	}
	return retirementIdentity{uint64(held.Dev), held.Ino}, nil
}

func legacyFileAt(dir int, name string) (legacyFile, error) {
	var stat unix.Stat_t
	if err := unix.Fstatat(dir, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return legacyFile{}, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return legacyFile{}, fmt.Errorf("unsupported legacy index entry %q", name)
	}
	return legacyFile{Name: name, Identity: retirementIdentity{uint64(stat.Dev), stat.Ino}, Size: stat.Size, Changed: stat.Ctim, modified: stat.Mtim}, nil
}

func legacyFiles(dir int) ([]legacyFile, error) {
	var files []legacyFile
	for _, name := range legacyIndexNames {
		file, err := legacyFileAt(dir, name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, nil
}

func removeRetirementReceipt(dir int, pending string) error {
	name := filepath.Base(pending)
	var failures []error
	for _, entry := range []string{name, name + ".attempt"} {
		if err := unix.Unlinkat(dir, entry, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, fmt.Errorf("remove retirement queue entry %q: %w", entry, err))
		}
	}
	return errors.Join(errors.Join(failures...), unix.Fsync(dir))
}

func (c Consumer) retryPendingRetirements(ctx context.Context) error {
	c.retirementMode = retirementCollector
	workers := c.retirementSlots
	if workers == 0 {
		workers = retirementCheckoutWorkers
	}
	return c.collectPendingRetirements(ctx, workers)
}

func (c Consumer) collectPendingRetirements(ctx context.Context, workers int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := filepath.Join(c.Root, pendingDeletions)
	lock, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open pending retirement queue %q: %w", dir, err)
	}
	defer unix.Close(lock)
	if err := checkOpenIndexEntry(unix.AT_FDCWD, dir, lock, unix.S_IFDIR); err != nil {
		return err
	}
	if err := c.activateRetirementQueue(lock); err != nil {
		c.log("retire-index: record activation of %q: %v", dir, err)
	}
	snapshot := time.Now()
	pending, scanErr := c.listPendingRetirements(dir)
	failures := []error{scanErr}
	if c.Log != nil {
		c.Log = &retirementLog{Writer: c.Log}
	}
	var queueMu sync.Mutex
	popOldest := func() (pendingRetirement, bool) {
		queueMu.Lock()
		defer queueMu.Unlock()
		if len(pending) == 0 {
			return pendingRetirement{}, false
		}
		entry := pending[0]
		pending = pending[1:]
		return entry, true
	}
	slots := c.retirementSlots
	if slots == 0 {
		slots = retirementCheckoutWorkers
	}
	var running sync.WaitGroup
	for range min(workers, len(pending)) {
		running.Go(func() {
			for ctx.Err() == nil {
				// Two one-shot collectors can share a snapshot. Do not let
				// their preflight calls queue for verifier slots out of order.
				dispatch, err := waitRetirementLock(ctx, func() (int, error) {
					return lockRetirementEntry(lock, "collection-dispatch.lock", true)
				})
				if err != nil {
					queueMu.Lock()
					failures = append(failures, err)
					queueMu.Unlock()
					return
				}
				releaseDispatch := sync.OnceFunc(func() { unix.Close(dispatch) })
				entry, ok := popOldest()
				if !ok {
					releaseDispatch()
					return
				}
				admit := func() (int, error) {
					slot, err := lockRetirementWorker(ctx, lock, slots)
					releaseDispatch()
					return slot, err
				}
				err = c.retryRetirement(ctx, lock, entry.checkout, filepath.Join(dir, entry.name), snapshot, admit, nil)
				releaseDispatch()
				if err != nil {
					queueMu.Lock()
					failures = append(failures, fmt.Errorf("pending retirement %q: %w", entry.checkout, err))
					queueMu.Unlock()
				}
			}
		})
	}
	running.Wait()
	return errors.Join(errors.Join(failures...), ctx.Err())
}

type pendingRetirement struct {
	name     string
	checkout string
	queued   time.Time
	deadline time.Time
}

func (p pendingRetirement) due() time.Time {
	if !p.deadline.IsZero() {
		return p.deadline
	}
	return p.queued.Add(retirementDeadline)
}

func retirementReceiptName(name string) bool {
	hash, ok := strings.CutSuffix(name, ".json")
	return ok && ValidEngineHash(hash)
}

func (c Consumer) listPendingRetirements(dir string) ([]pendingRetirement, error) {
	entries, err := listDirs(dir)
	if err != nil {
		return nil, err
	}
	var failures []error
	for _, name := range entries.names {
		if retirementReceiptName(name) {
			failures = append(failures, fmt.Errorf("%w: pending retirement %s is not a regular file", ErrObjectIntegrity, filepath.Join(dir, name)))
		}
	}
	var pending []pendingRetirement
	for _, entry := range entries.skipped {
		if !retirementReceiptName(entry.Name()) {
			continue
		}
		filename := filepath.Join(dir, entry.Name())
		if !entry.Type().IsRegular() {
			failures = append(failures, fmt.Errorf("%w: pending retirement %s is not a regular file", ErrObjectIntegrity, filename))
			continue
		}
		record, err := readJSONFile[pendingIndexDeletion](filename)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				failures = append(failures, fmt.Errorf("%w: read pending retirement %q: %w", errRetirementUnknown, filename, privateRetirementError(err)))
			}
			continue
		}
		if !record.validName(entry.Name()) {
			failures = append(failures, fmt.Errorf("pending retirement %q does not match its checkout (%s)", filename, retirementPrivatePaths([]string{record.Checkout})))
			continue
		}
		pending = append(pending, pendingRetirement{entry.Name(), record.Checkout, record.QueuedAt, record.Deadline})
	}
	slices.SortFunc(pending, func(a, b pendingRetirement) int {
		return cmp.Or(a.due().Compare(b.due()), a.queued.Compare(b.queued), strings.Compare(a.name, b.name))
	})
	now := c.retirementNow()
	for _, entry := range pending {
		if !entry.deadline.IsZero() && !entry.deadline.After(now) {
			c.log("retire-index %q: still pending past its retirement deadline %s", entry.checkout, entry.deadline.UTC().Format(time.RFC3339))
		}
	}
	return pending, errors.Join(failures...)
}

func (c Consumer) retirementNow() time.Time {
	if c.retirementClock != nil {
		return c.retirementClock.Now()
	}
	return time.Now()
}

type retirementActivationRecord struct {
	ActivatedAt    time.Time `json:"activatedAt"`
	FilesystemTime time.Time `json:"filesystemTime"`
}

func (c Consumer) activateRetirementQueue(queueDir int) error {
	var current unix.Stat_t
	if err := unix.Fstatat(queueDir, retirementActivation, &current, unix.AT_SYMLINK_NOFOLLOW); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(fmt.Sprintf("/proc/self/fd/%d", queueDir), atomicWritePrefix+"*")
	if err != nil {
		return err
	}
	stage := filepath.Base(file.Name())
	defer unix.Unlinkat(queueDir, stage, 0)
	var created unix.Stat_t
	err = unix.Fstat(int(file.Fd()), &created)
	var body []byte
	if err == nil {
		body, err = json.Marshal(retirementActivationRecord{ActivatedAt: c.retirementNow(), FilesystemTime: time.Unix(created.Mtim.Unix())})
	}
	if err == nil {
		_, err = file.Write(append(body, '\n'))
	}
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if err := unix.Linkat(queueDir, stage, queueDir, retirementActivation, 0); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return unix.Fsync(queueDir)
}

func (c Consumer) retirementCloseTime(queueDir int, closed time.Time) time.Time {
	if closed.IsZero() {
		return time.Time{}
	}
	fd, err := unix.Openat(queueDir, retirementActivation, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	var record retirementActivationRecord
	if err == nil {
		file := os.NewFile(uintptr(fd), retirementActivation)
		var body []byte
		body, err = io.ReadAll(io.LimitReader(file, 4096))
		file.Close()
		if err == nil {
			err = decodeStoreRecord(body, &record)
		}
	}
	if err == nil && (record.ActivatedAt.IsZero() || record.FilesystemTime.IsZero()) {
		err = errors.New("incomplete record")
	}
	if err != nil {
		c.log("retire-index: activation record %q is unreadable, so the deadline starts at first eligibility: %v",
			filepath.Join(c.Root, pendingDeletions, retirementActivation), err)
		return time.Time{}
	}
	if !closed.After(record.FilesystemTime) {
		return time.Time{}
	}
	return record.ActivatedAt.Add(closed.Sub(record.FilesystemTime))
}

// All collectors for this queue share the same worker slots. The lock is
// held for one checkout, allowing collectors in other mount views to work.
func lockRetirementWorker(ctx context.Context, dir, slots int) (int, error) {
	return waitRetirementLock(ctx, func() (int, error) { return tryRetirementWorker(dir, slots) })
}

func waitRetirementLock(ctx context.Context, acquire func() (int, error)) (int, error) {
	retry := time.NewTicker(100 * time.Millisecond)
	defer retry.Stop()
	for ctx.Err() == nil {
		fd, err := acquire()
		if !errors.Is(err, errLegacyBusy) {
			return fd, err
		}
		select {
		case <-ctx.Done():
		case <-retry.C:
		}
	}
	return -1, ctx.Err()
}

func lockRetirementWorkerSlot(dir, slot int) (int, error) {
	return lockRetirementEntry(dir, fmt.Sprintf("collection-worker-%d.lock", slot), true)
}

func tryRetirementWorker(dir, slots int) (int, error) {
	for i := range slots {
		fd, err := lockRetirementWorkerSlot(dir, i)
		if !errors.Is(err, errLegacyBusy) {
			return fd, err
		}
	}
	return -1, errLegacyBusy
}

type retirementLog struct {
	mu sync.Mutex
	io.Writer
}

func (w *retirementLog) Write(body []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.Writer.Write(body)
}

type retirementAttempt struct {
	At       time.Time `json:"at"`
	Revision uint64    `json:"revision"`
}

func readRetirementAttempt(path string) (retirementAttempt, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return retirementAttempt{}, nil
	}
	if err != nil {
		return retirementAttempt{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return retirementAttempt{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > 128 {
		return retirementAttempt{}, fmt.Errorf("invalid retirement attempt entry %q", path)
	}
	body, err := io.ReadAll(io.LimitReader(file, 129))
	if err != nil {
		return retirementAttempt{}, err
	}
	var stamp retirementAttempt
	err = decodeStoreRecord(body, &stamp)
	return stamp, err
}

func (c Consumer) retryRetirement(ctx context.Context, queueDir int, checkout, pending string, snapshot time.Time, admit func() (int, error), hidden map[string]string) error {
	attemptClock := c.retirementClock
	if attemptClock == nil {
		attemptClock = clock.Real()
	}
	started := attemptClock.Now()
	bounded, cancel := attemptClock.WithTimeout(ctx, retirementDiscoveryTimeout)
	defer func() { cancel() }()
	lockName := filepath.Base(pending) + ".lock"
	lock, err := lockRetirementEntry(queueDir, lockName, true)
	switch {
	case errors.Is(err, errLegacyBusy):
		c.log("retire-index %q: another process holds the pending retirement lock %q", checkout, pending+".lock")
		return nil
	case err != nil:
		return err
	}
	defer unix.Close(lock)
	attemptPath := pending + ".attempt"
	last, stampReadErr := readRetirementAttempt(attemptPath)
	if stampReadErr != nil {
		stampReadErr = fmt.Errorf("%w: read completed attempt %q: %v", errRetirementUnknown, attemptPath, privateRetirementError(stampReadErr))
	}
	if stampReadErr == nil && !last.At.IsZero() && !last.At.Before(snapshot) && !last.At.After(time.Now()) {
		current, err := readJSONFile[pendingIndexDeletion](pending)
		if errors.Is(err, os.ErrNotExist) || err == nil && current.Revision == last.Revision {
			return nil
		}
	}
	if err := checkOpenIndexEntry(unix.AT_FDCWD, filepath.Dir(pending), queueDir, unix.S_IFDIR); err != nil {
		return errors.Join(err, stampReadErr)
	}

	verificationBudget := retirementCheckoutTimeout
	if c.retirementMode.owner() {
		verificationBudget = retirementReadWindow + retirementReportAllowance
	}
	verificationStarted := false
	observation := &retirementObservation{
		hidden: hidden,
		admitVerifier: func(context.Context) (context.Context, func(), error) {
			slot, err := admit()
			if errors.Is(err, errLegacyBusy) {
				return nil, nil, errRetirementDeferred
			}
			if err != nil {
				return nil, nil, fmt.Errorf("acquire retirement verifier slot: %w", err)
			}
			if !verificationStarted {
				// Slot contention does not spend the verification budget.
				cancel()
				bounded, cancel = attemptClock.WithTimeout(ctx, verificationBudget)
				verificationStarted = true
			}
			return bounded, func() { unix.Close(slot) }, nil
		},
	}
	err = c.retireCheckedOutIndex(bounded, checkout, pending, queueDir, "", observation)
	if errors.Is(err, errRetirementUnknown) {
		c.log("pending retirement %q: %v", pending, err)
		return stampReadErr
	}
	if errors.Is(err, errRetirementRolledBack) {
		cancel()
		if attemptClock.Now().Sub(started) > retirementRecoveryAllowance {
			c.log("retire-index %q: one-hour retirement deadline at risk, rollback exceeded the %s recovery allowance; deferring fresh verification", checkout, retirementRecoveryAllowance)
			return stampReadErr
		}
		retryBounded, retryCancel := attemptClock.WithTimeout(ctx, retirementDiscoveryTimeout)
		defer retryCancel()
		bounded, cancel = retryBounded, retryCancel
		verificationStarted = false
		err = c.retireCheckedOutIndex(bounded, checkout, pending, queueDir, "", observation)
	}
	if (!verificationStarted || observation.opaque) && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return errors.Join(err, stampReadErr)
	}
	observed := !observation.opaque && (err == nil || errors.Is(err, context.DeadlineExceeded))
	err = errors.Join(err, stampReadErr)
	if ctx.Err() != nil || !observed {
		return err
	}
	current, readErr := readJSONFile[pendingIndexDeletion](pending)
	if errors.Is(readErr, os.ErrNotExist) {
		return err
	} else if readErr != nil {
		return errors.Join(err, fmt.Errorf("%w: read pending retirement %q: %w", errRetirementUnknown, pending, privateRetirementError(readErr)))
	}
	if stampErr := writeJSONFile(attemptPath, retirementAttempt{At: time.Now(), Revision: current.Revision}); stampErr != nil {
		err = errors.Join(err, fmt.Errorf("record completed attempt in %q: %w", attemptPath, stampErr))
	}
	return err
}
