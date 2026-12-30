package codegraphbases

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

type pendingIndexDeletion struct {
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

	route string // the reader route that gave this reply; never decoded
}

type retirementCheckpoint struct {
	Cursor         string `json:"cursor"`
	CheckedFiles   int    `json:"checkedFiles"`
	Reason         string `json:"reason"`
	Directory      string `json:"directory,omitempty"`
	DirectoryToken string `json:"directoryToken,omitempty"`
	// Phase and First are written only by the owner, for the combined route
	// of a Legion issue pod: Phase names the later reader that Cursor
	// belongs to, and First is the native first pass that reader continues.
	// A checkpoint with no phase belongs to the reader the request names.
	Phase string               `json:"phase,omitempty"`
	First *retirementFirstPass `json:"first,omitempty"`
}

// The combined route's later readers, in their order (ruling 189 item 4).
const (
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
	case "":
		if checkpoint.First != nil {
			return false
		}
	case retirementPhaseSandbox, retirementPhaseNativeFinal:
		if checkpoint.First == nil {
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

// readerCheckpointFault refuses a reader's checkpoint that names a phase or a
// first pass: only the owner writes those.
func readerCheckpointFault(status retirementStatus) error {
	if checkpoint := status.VerificationCheckpoint; checkpoint != nil && (checkpoint.Phase != "" || checkpoint.First != nil) {
		return fmt.Errorf("%w: contract fault: the %s reader's checkpoint names a phase or a first pass (phase %s, first pass present=%t)",
			errRetirementUnknown, status.route, retirementPrivateBytes([]byte(checkpoint.Phase)), checkpoint.First != nil)
	}
	return nil
}

// retirementTimeCap reports a reader reply that stopped at its time cap with a
// checkpoint to resume from: "pending" from today's S1 head, or "unknown" with
// a checkpoint from S1's next head (ruling 189a item 1 lists four verdicts).
func retirementTimeCap(status retirementStatus) bool {
	return (status.ContentCheck == "pending" || status.ContentCheck == "unknown") && len(status.Unreadable) == 0 &&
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
			return c.retireIndexAt(ctx, root, pending, true, queueDir, token)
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

// verifyRetirementContent asks the reader for the content check, resuming from
// resume when it names a time cap of the same route.
func (c Consumer) verifyRetirementContent(ctx context.Context, checkout string, checkoutDir int, target string, resume *retirementCheckpoint) (retirementStatus, error) {
	name := ""
	if target != "" {
		name = filepath.Base(target)
		if !validRetirementScope(name) {
			return retirementStatus{}, fmt.Errorf("%w: cannot scope CodeGraph status to index path (%s)", errRetirementUnknown, retirementPrivatePaths([]string{target}))
		}
	}
	budget := retirementRequestBudget(ctx)
	binding, err := bindRetirementCheckout(checkout, checkoutDir)
	if err != nil {
		return retirementStatus{}, err
	}
	defer binding.root.Close()
	route, err := c.retirementViewRoute(binding)
	if err != nil {
		return retirementStatus{}, err
	}
	request := retirementRequest{
		Checkout: checkout, Directory: name, BudgetMS: budget, Route: route,
	}
	if resume != nil && resume.Phase == "" {
		request.Cursor = resume.Cursor
	}
	verify := c.retirementVerifier
	if verify == nil {
		workers := verifierPool{ctx: ctx, consumer: c}
		defer workers.close()
		verify = workers.verify
	}
	if c.retirementNative != nil && request.Route == retirementRouteSandbox {
		if resume != nil && resume.Phase != "" {
			status, err := verifyRetirementOnTwoRoutes(ctx, request, resume, binding, c.retirementNative, verify)
			if !errors.Is(err, errRetirementStaleCheckpoint) {
				return status, err
			}
			// The saved first pass no longer describes the checkout's
			// publication, so verify again from a new native first pass.
		}
		return verifyRetirementOnTwoRoutes(ctx, request, nil, binding, c.retirementNative, verify)
	}
	// A checkpoint of the combined route's later readers means nothing to a
	// single reader, which starts again from its first group.
	status, err := verify(ctx, request, binding)
	status.route = request.Route
	if err == nil {
		err = readerCheckpointFault(status)
	}
	return status, err
}

// errRetirementStaleCheckpoint marks a combined-route checkpoint whose saved
// first pass a later reader no longer confirms.
var errRetirementStaleCheckpoint = fmt.Errorf("%w: stale combined-route checkpoint", errRetirementUnknown)

// verifyRetirementOnTwoRoutes runs rulings 189 and 189a for a Legion issue pod:
// the native first pass, then the in-sandbox reader on only the native
// reader's sandbox-only paths with its own final pass, then the native final
// pass over the native first-read records. The result is MATCH only when both
// readers name one publication, their paths split the scope with no gap and no
// overlap, and both terminal verdicts are MATCH; otherwise MISMATCH or UNKNOWN.
// A reader that stops at its time cap gives a checkpoint that names its phase
// and keeps the first pass, so the next attempt resumes that reader (spec v20g
// line 684); resume is such a checkpoint, or nil to start with the first pass.
func verifyRetirementOnTwoRoutes(ctx context.Context, request retirementRequest, resume *retirementCheckpoint, binding *retirementCheckoutBinding,
	native retirementNativeReader, sandbox func(context.Context, retirementRequest, *retirementCheckoutBinding) (retirementStatus, error)) (retirementStatus, error) {
	nativeRequest := request
	nativeRequest.Route = retirementRouteNativeRunc
	roleMounts, err := retirementRoleMounts(request.Checkout)
	if err != nil {
		return retirementStatus{}, err
	}
	nativeRequest.RoleMounts = roleMounts
	phase := ""
	var first retirementStatus
	if resume != nil {
		phase = resume.Phase
		saved := resume.First
		first = retirementStatus{
			IndexPath: saved.IndexPath, Mode: saved.Mode, State: saved.State, ContentCheck: "sandbox-required",
			SandboxOnly: saved.SandboxOnly, Records: saved.Records, Publication: saved.Publication, route: retirementRouteNativeRunc,
		}
		if err := checkRetirementStatus(first, request.Checkout, request.target()); err != nil {
			return retirementStatus{}, fmt.Errorf("%w: %v", errRetirementStaleCheckpoint, err)
		}
		if err := checkRetirementCoverage(first.Publication, first.Records, first.SandboxOnly); err != nil {
			return retirementStatus{}, fmt.Errorf("%w: %v", errRetirementStaleCheckpoint, err)
		}
	} else {
		first, err = native(ctx, nativeRequest, binding)
		if err != nil {
			return retirementStatus{}, privateRetirementError(err)
		}
		if err := checkRetirementStatus(first, request.Checkout, request.target()); err != nil {
			return retirementStatus{}, err
		}
		first.route = retirementRouteNativeRunc
		if err := readerCheckpointFault(first); err != nil {
			return retirementStatus{}, err
		}
		if first.ContentCheck != "sandbox-required" {
			if len(first.SandboxOnly) != 0 {
				return retirementStatus{}, fmt.Errorf("%w: the native reader gave a final pass before the in-sandbox reader read its paths (%s)",
					errRetirementUnknown, retirementPrivatePaths(first.SandboxOnly))
			}
			return first, nil
		}
		if len(first.Unreadable) != 0 {
			return retirementStatus{}, fmt.Errorf("%w: the native reader could not read its paths (%s)", errRetirementUnknown, retirementPrivatePaths(first.Unreadable))
		}
		if err := checkRetirementCoverage(first.Publication, first.Records, first.SandboxOnly); err != nil {
			return retirementStatus{}, err
		}
	}
	// sameReading checks a later reply against the first pass; for a resumed
	// first pass a difference means the checkpoint is stale.
	sameReading := func(next retirementStatus) error {
		err := sameRetirementReading(first, next)
		if err != nil && resume != nil {
			return fmt.Errorf("%w: %v", errRetirementStaleCheckpoint, err)
		}
		return err
	}
	// stopAt turns a later reader's time cap into a checkpoint of its phase.
	stopAt := func(phase string, reply retirementStatus) retirementStatus {
		checkpoint := *reply.VerificationCheckpoint
		checkpoint.Phase = phase
		checkpoint.First = &retirementFirstPass{
			IndexPath: first.IndexPath, Mode: first.Mode, State: first.State,
			SandboxOnly: first.SandboxOnly, Records: first.Records, Publication: first.Publication,
		}
		return retirementStatus{
			IndexPath: reply.IndexPath, Mode: reply.Mode, State: reply.State, ContentCheck: "pending",
			Publication: reply.Publication, VerificationCheckpoint: &checkpoint, route: reply.route,
		}
	}
	if phase != retirementPhaseNativeFinal {
		sandboxRequest := request
		sandboxRequest.Route = retirementRouteSandbox
		sandboxRequest.Cursor = ""
		if phase == retirementPhaseSandbox {
			sandboxRequest.Cursor = resume.Cursor
		}
		// Never nil: an empty sandbox-only list is sent as paths: [] (S1's contract).
		sandboxRequest.Paths = append([]string{}, first.SandboxOnly...)
		sandboxRequest.Publication = first.Publication
		sandboxRequest.BudgetMS = retirementRequestBudget(ctx)
		inSandbox, err := sandbox(ctx, sandboxRequest, binding)
		if err != nil {
			return retirementStatus{}, err
		}
		inSandbox.route = retirementRouteSandbox
		if err := readerCheckpointFault(inSandbox); err != nil {
			return retirementStatus{}, err
		}
		if inSandbox.ContentCheck == "sandbox-required" || len(inSandbox.SandboxOnly) != 0 {
			return inSandbox, nil
		}
		if err := sameReading(inSandbox); err != nil {
			return retirementStatus{}, err
		}
		if inSandbox.ContentCheck == "pending" || inSandbox.VerificationCheckpoint != nil {
			if !retirementTimeCap(inSandbox) {
				return retirementStatus{}, fmt.Errorf("%w: the in-sandbox reader stopped with no usable checkpoint, so the native final pass did not start (%s)",
					errRetirementUnknown, retirementPrivateBytes([]byte(inSandbox.ContentCheck)))
			}
			return stopAt(retirementPhaseSandbox, inSandbox), nil
		}
		if inSandbox.ContentCheck != "match" || len(inSandbox.Unreadable) != 0 {
			// A mismatch or an UNKNOWN on a sandbox-only path stands (ruling 164).
			return inSandbox, nil
		}
	}
	finalRequest := nativeRequest
	finalRequest.Cursor = ""
	if phase == retirementPhaseNativeFinal {
		finalRequest.Cursor = resume.Cursor
	}
	finalRequest.FinalPass = true
	finalRequest.Records = first.Records
	finalRequest.Publication = first.Publication
	finalRequest.BudgetMS = retirementRequestBudget(ctx)
	final, err := native(ctx, finalRequest, binding)
	if err != nil {
		return retirementStatus{}, privateRetirementError(err)
	}
	if err := checkRetirementStatus(final, request.Checkout, request.target()); err != nil {
		return retirementStatus{}, err
	}
	final.route = retirementRouteNativeRunc
	if err := readerCheckpointFault(final); err != nil {
		return retirementStatus{}, err
	}
	if final.ContentCheck == "sandbox-required" || len(final.SandboxOnly) != 0 {
		return retirementStatus{}, fmt.Errorf("%w: contract fault: the native final pass delegated to the sandbox (%s)",
			errRetirementUnknown, retirementPrivatePaths(final.SandboxOnly))
	}
	if err := sameReading(final); err != nil {
		return retirementStatus{}, err
	}
	if final.ContentCheck == "pending" || final.VerificationCheckpoint != nil {
		if !retirementTimeCap(final) {
			return retirementStatus{}, fmt.Errorf("%w: the native final pass stopped with no usable checkpoint (%s)",
				errRetirementUnknown, retirementPrivateBytes([]byte(final.ContentCheck)))
		}
		return stopAt(retirementPhaseNativeFinal, final), nil
	}
	return final, nil
}

// sameRetirementReading requires a later reply to describe the same index and
// the same publication as the native first pass.
func sameRetirementReading(first, next retirementStatus) error {
	if first.IndexPath != next.IndexPath || first.Mode != next.Mode || first.State != next.State {
		return fmt.Errorf("%w: the %s and %s readers disagree on index path, mode, or state (%s)", errRetirementUnknown,
			first.route, next.route, retirementPrivateBytes(fmt.Appendf(nil, "%q", []string{first.IndexPath, first.Mode, first.State, next.IndexPath, next.Mode, next.State})))
	}
	if first.Publication == nil || next.Publication == nil || *next.Publication != *first.Publication {
		return fmt.Errorf("%w: the %s and %s readers disagree on publication (%s)", errRetirementUnknown,
			next.route, first.route, retirementPrivateBytes(fmt.Appendf(nil, "%+v %+v", next.Publication, first.Publication)))
	}
	return nil
}

// checkRetirementCoverage accepts a native first pass only when its proven
// paths and its sandbox-only paths are distinct manifest paths that do not
// overlap and together give the publication's scope digest (ruling 189a item 2).
// The in-sandbox reader still refuses a path outside the request scope
// (ruling 189 item 3).
func checkRetirementCoverage(publication *retirementPublication, records []json.RawMessage, sandboxOnly []string) error {
	if !publication.complete() {
		return fmt.Errorf("%w: the native reader named no complete publication (%s)", errRetirementUnknown, retirementPrivateBytes(fmt.Appendf(nil, "%+v", publication)))
	}
	scope := make([]string, 0, len(records)+len(sandboxOnly))
	for _, record := range records {
		var proven struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(record, &proven); err != nil {
			return fmt.Errorf("%w: unreadable native first-read record count=1 %s", errRetirementUnknown, retirementPrivateBytes(record))
		}
		scope = append(scope, proven.Path)
	}
	scope = append(scope, sandboxOnly...)
	seen := make(map[string]bool, len(scope))
	for _, name := range scope {
		if seen[name] || !validRetirementManifestPath(name) {
			return fmt.Errorf("%w: the native reader named a path twice or used an invalid manifest path (%s)", errRetirementUnknown, retirementPrivatePaths([]string{name}))
		}
		seen[name] = true
	}
	if retirementScopeDigest(scope) != publication.ScopeDigest {
		return fmt.Errorf("%w: the native reader's %d proven and %d sandbox-only paths do not cover scope %s",
			errRetirementUnknown, len(records), len(sandboxOnly), publication.ScopeDigest)
	}
	return nil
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

func (c Consumer) retireIndex(ctx context.Context, checkout, pending string, requested bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	queue := filepath.Dir(pending)
	if err := os.MkdirAll(queue, 0700); err != nil {
		return err
	}
	queueDir, err := unix.Open(queue, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("open pending retirement directory %q: %w", queue, err)
	}
	defer unix.Close(queueDir)
	return c.retireIndexAt(ctx, checkout, pending, requested, queueDir, "")
}

func (c Consumer) retireIndexAt(ctx context.Context, checkout, pending string, requested bool, queueDir int, tokenGuard string) error {
	queue := filepath.Dir(pending)
	acquire := func() (int, error) {
		return lockRetirementEntry(queueDir, filepath.Base(pending)+".lock", true)
	}
	var queueLock int
	var err error
	if requested {
		queueLock, err = waitRetirementLock(ctx, acquire)
	} else {
		queueLock, err = acquire()
	}
	if errors.Is(err, errLegacyBusy) {
		c.log("retire-index %q: another process holds the pending retirement lock %q", checkout, pending+".lock")
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(queueLock)
	if err := checkOpenIndexEntry(unix.AT_FDCWD, queue, queueDir, unix.S_IFDIR); err != nil {
		return err
	}
	return c.retireCheckedOutIndex(ctx, checkout, pending, requested, queueDir, tokenGuard, nil)
}

// The caller holds the checkout's pending receipt lock.
func (c Consumer) retireCheckedOutIndex(ctx context.Context, checkout, pending string, requested bool, queueDir int, tokenGuard string, observation *retirementObservation) error {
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
		record = pendingIndexDeletion{Checkout: checkout, QueuedAt: time.Now()}
	} else if err != nil {
		return fmt.Errorf("%w: read pending retirement %q: %w", errRetirementUnknown, pending, privateRetirementError(err))
	} else if !record.validName(filepath.Base(pending)) {
		return fmt.Errorf("%w: pending retirement %q does not match checkout %q", errRetirementUnknown, pending, checkout)
	}
	reportRollbacks := func() {
		if record.ConservativeRollbacks >= 2 {
			c.log("retire-index %q: one-hour retirement deadline at risk after %d consecutive conservative rollbacks", checkout, record.ConservativeRollbacks)
		}
	}
	reportRollbacks()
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
			if err != nil || current.token != resolved.token || current.identity != resolved.identity {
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
	if tokenGuard != "" && checkoutToken != tokenGuard {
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
	if err != nil || witnessed && (record.CheckoutToken != checkoutToken || identity != resolvedIdentity) {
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
	protectedTargets := make(map[string]string)
	protectedTokens := make(map[string]string)
	protect := func(name, alias string) error {
		for _, spelling := range [...]string{name, alias} {
			owner, protected := protectedTargets[spelling]
			_, recorded := record.Removals[spelling]
			if protected && owner != name || recorded && spelling != name {
				return fmt.Errorf("%w: pending retirement targets overlap (%s)", errRetirementUnknown, retirementPrivatePaths([]string{spelling}))
			}
			protectedTargets[spelling] = name
		}
		return nil
	}
	for name, removal := range record.Removals {
		if !validRetirementEntryName(name) || removal.RequiredAlias != "" && !validRetirementEntryName(removal.RequiredAlias) {
			return fmt.Errorf("%w: invalid pending retirement directory or alias (%s)", errRetirementUnknown, retirementPrivatePaths([]string{name, removal.RequiredAlias}))
		}
		if removal.RequiredAlias != "" {
			if err := protect(name, removal.RequiredAlias); err != nil {
				return err
			}
			if !completeRetirementDirectoryIdentity(removal) {
				return fmt.Errorf("%w: pending retirement alias lacks a directory witness (%s)", errRetirementUnknown, retirementPrivatePaths([]string{removal.RequiredAlias}))
			}
		}
		if removal.DirectoryToken != "" {
			if owner, exists := protectedTokens[removal.DirectoryToken]; exists && owner != name {
				return fmt.Errorf("%w: pending retirement targets share a directory token (%s)", errRetirementUnknown, retirementPrivatePaths([]string{name}))
			}
			protectedTokens[removal.DirectoryToken] = name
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
	protectRetry := func(name string, retry retirementDirectoryRetry) error {
		for removalName, removal := range record.Removals {
			if removalName == name || removalName == retry.Alias || removal.DirectoryPath == retry.Path ||
				slices.Contains(removal.Aliases, name) || slices.Contains(removal.Aliases, retry.Alias) {
				return fmt.Errorf("%w: retry and removal overlap (%s)", errRetirementUnknown, retirementPrivatePaths([]string{name}))
			}
		}
		return protect(name, retry.Alias)
	}
	for name, retry := range record.RetryTargets {
		if !validRetirementEntryName(name) || !validRetirementEntryName(retry.Alias) || filepath.Base(retry.Path) != name ||
			!filepath.IsAbs(retry.Path) || filepath.Clean(retry.Path) != retry.Path || retry.Identity.Inode == 0 {
			return fmt.Errorf("%w: invalid retirement retry (%s)", errRetirementUnknown, retirementPrivatePaths([]string{name, retry.Path, retry.Alias}))
		}
		if err := protectRetry(name, retry); err != nil {
			return err
		}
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
	retryGuards := maps.Clone(record.RetryTargets)
	var failures []error
	keep := false
	var cancellation error
	countedRollback := false
	yielded := false
	startDeadline := func() bool {
		if !record.EligibleAt.IsZero() {
			return false
		}
		record.EligibleAt = time.Now()
		if record.Deadline.IsZero() {
			record.Deadline = record.EligibleAt.Add(retirementDeadline)
		}
		return true
	}
	rememberReceipt := func() error {
		if err := checkOpenIndexEntry(unix.AT_FDCWD, checkout, checkoutDir, unix.S_IFDIR); err != nil {
			return err
		}
		token, err := readRetirementDirectoryToken(checkoutDir)
		if err != nil || token != checkoutToken {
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
			if owner, exists := protectedTokens[removal.DirectoryToken]; exists && owner != name {
				return fmt.Errorf("%w: pending retirement targets share a directory token (%s)", errRetirementUnknown, retirementPrivatePaths([]string{name}))
			}
			protectedTokens[removal.DirectoryToken] = name
			record.Removals[name] = removal
			delete(record.RetryTargets, name)
			if c.retirementEnqueueOnly && status.Mode == "shared" && status.State == "ready" {
				startDeadline()
			}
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
		if _, protected := protectedTargets[name]; protected && !retrying && !recorded {
			return true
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
		admit := func(persist func() error) (context.Context, func(), error) {
			if (c.retirementEnqueueOnly || c.retirementVerifier != nil) && startDeadline() {
				if err := persist(); err != nil {
					return nil, nil, err
				}
			}
			if c.retirementEnqueueOnly {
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
		err := c.retireDirectory(ctx, checkout, checkoutDir, name, status, scope, removal, retry, retryGuards,
			protectedTargets, protectedTokens, recorded, scope == nil && cancellation != nil, witnessedHistorical, resume, remember, admit)
		var deferRetry *retirementDirectoryRetry
		switch {
		case errors.As(err, &deferRetry):
			if record.RetryTargets == nil {
				record.RetryTargets = make(map[string]retirementDirectoryRetry)
			}
			canonical := filepath.Base(deferRetry.Path)
			if err := protectRetry(canonical, *deferRetry); err != nil {
				failures = append(failures, err)
				keep = true
				return false
			}
			record.RetryTargets[canonical] = *deferRetry
			if retryGuards == nil {
				retryGuards = make(map[string]retirementDirectoryRetry)
			}
			retryGuards[canonical] = *deferRetry
			startDeadline()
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
				yielded = true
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
				reportRollbacks()
			}
			dirty = true
		case errors.Is(err, errRetirementUnknown):
			markOpaque()
			c.log("retire-index %q: %v", checkout, err)
			if requested && c.retirementEnqueueOnly && status.Mode == "shared" && status.State == "ready" &&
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
		if discardedRetry && c.retirementEnqueueOnly {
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
				reportRollbacks()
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

func (c Consumer) retireDirectory(ctx context.Context, checkout string, checkoutDir int, name string, status retirementStatus,
	scope map[string]retirementRemoval, removal retirementRemoval, retry retirementDirectoryRetry, activeRetries map[string]retirementDirectoryRetry,
	protectedTargets, protectedTokens map[string]string, recorded, cancel, witnessedHistorical bool, resume *retirementCheckpoint,
	remember func(retirementRemoval) error, admit func(func() error) (context.Context, func(), error)) error {
	legacy := recorded && removal.legacyFormat()
	started := len(removal.Files) != 0 && !legacy
	retrying := retry.Path != ""
	requiredAlias := removal.RequiredAlias
	if retrying {
		requiredAlias = retry.Alias
	}
	if cancel && !recorded {
		return nil
	}
	path, alias, err := retirementIndexPath(checkout, name, removal, recorded && !legacy)
	if retrying && (errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR) || err == nil && path != retry.Path) {
		return retry.changed(checkout)
	}
	if errors.Is(err, os.ErrNotExist) && !recorded {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: resolve pending index directory (%s): %v", errRetirementUnknown, retirementPrivatePaths([]string{filepath.Join(checkout, name)}), err)
	}
	canonical := filepath.Base(path)
	for _, spelling := range [...]string{canonical, alias} {
		if owner, protected := protectedTargets[spelling]; protected && owner != name {
			if recorded || retrying {
				return fmt.Errorf("%w: retirement of %q overlaps the pending target %q", errRetirementUnknown, path, filepath.Join(checkout, owner))
			}
			return nil
		}
	}
	if cancel && !sameRetirementIndexPath(path, status.IndexPath) {
		return fmt.Errorf("%w: local status cannot cancel pending index %q (%s)", errRetirementUnknown, path, retirementPrivatePaths([]string{status.IndexPath}))
	}
	dir, err := unix.Openat(checkoutDir, canonical, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if retrying && (errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR)) {
		return retry.changed(checkout)
	}
	if errors.Is(err, os.ErrNotExist) && !recorded {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: open pending index directory %q: %v", errRetirementUnknown, path, err)
	}
	defer unix.Close(dir)
	directory, err := openIndexIdentity(checkoutDir, canonical, dir, unix.S_IFDIR)
	if err != nil {
		return err
	}
	if retrying && directory != retry.Identity {
		return retry.changed(checkout)
	}
	discovery := !recorded && !retrying
	if discovery {
		// A directory that an active retry holds stays under that retry's
		// checks under any name it has now, so discovery saves no removal for it.
		for _, activeRetry := range activeRetries {
			if directory == activeRetry.Identity {
				return nil
			}
		}
	}
	checkProtectedAliases := func() error {
		if !discovery {
			return nil
		}
		for spelling, owner := range protectedTargets {
			if spelling == owner {
				continue
			}
			matches, err := retirementDirectoryEntryMatches(checkoutDir, spelling, directory, 0)
			if matches || err != nil {
				return fmt.Errorf("%w: cannot separate %q from pending retirement alias (%s): %v", errRetirementUnknown, path, retirementPrivatePaths([]string{spelling}), err)
			}
		}
		return nil
	}
	if err := checkProtectedAliases(); err != nil {
		return err
	}
	canonicalRecovery := false
	checkDirectoryPath := func() error {
		if err := checkOpenIndexEntry(unix.AT_FDCWD, checkout, checkoutDir, unix.S_IFDIR); err != nil {
			return err
		}
		if err := checkOpenIndexEntry(checkoutDir, canonical, dir, unix.S_IFDIR); err != nil {
			return err
		}
		if canonicalRecovery {
			return nil
		}
		for i, spelling := range [...]string{alias, requiredAlias} {
			if i == 1 && (spelling == "" || spelling == alias) {
				continue
			}
			matches, err := retirementDirectoryEntryMatches(checkoutDir, spelling, directory, 0)
			if !matches || err != nil {
				if retrying && err == nil {
					return retry.changed(checkout)
				}
				return fmt.Errorf("%w: index alias %q changed: %v", errRetirementUnknown, filepath.Join(checkout, spelling), err)
			}
		}
		return checkProtectedAliases()
	}
	token, stage, err := inspectRetirementDirectoryToken(dir)
	if owner, protected := protectedTokens[token]; protected && owner != name {
		if recorded || retrying {
			return fmt.Errorf("%w: retirement of %q shares the directory token of %q", errRetirementUnknown, path, filepath.Join(checkout, owner))
		}
		return nil
	}
	if err != nil && (recorded && !legacy || !errors.Is(err, os.ErrNotExist)) || recorded && !legacy && token != removal.DirectoryToken {
		return fmt.Errorf("%w: index directory token at %q could not be verified: %v", errRetirementUnknown, path, err)
	}
	persist := remember
	priorAliases := removal.Aliases
	witnessedAliases := sync.OnceValues(func() ([]string, error) {
		known := append(slices.Clone(priorAliases), name, alias)
		if requiredAlias != "" {
			known = append(known, requiredAlias)
		}
		return retirementDirectoryAliases(checkoutDir, canonical, directory, known)
	})
	tokenSynced := false
	remember = func(record retirementRemoval) error {
		if err := checkProtectedAliases(); err != nil {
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
		record.RequiredAlias = requiredAlias
		return persist(record)
	}

	rememberTarget := func(cause error) error {
		if !recorded && !retrying && token != "" {
			if err := verifyRetirementIndexToken(checkout, path, token, directory, removal.DirectoryPath); err != nil {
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
			if token == "" && (retrying || status.Mode == "shared" && status.State == "ready") {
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
		if err := verifyRetirementIndexToken(checkout, path, token, directory, removal.DirectoryPath); err != nil {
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
	if err := verifyRetirementIndexToken(checkout, path, token, directory, removal.DirectoryPath); err != nil {
		return err
	}
	marked, err := checkRetirementMarker(dir, removal.Marker)
	if err != nil {
		return rememberTarget(err)
	}
	canonicalRecovery = marked && recorded && !legacy && path == removal.DirectoryPath
	checkLocation := func() error {
		if err := checkDirectoryPath(); err != nil {
			return err
		}
		witness, err := readRetirementDirectoryToken(dir)
		if err != nil || witness != token {
			return fmt.Errorf("%w: index directory token at %q changed: %v", errRetirementUnknown, path, err)
		}
		return nil
	}
	if err := checkLocation(); err != nil {
		return err
	}
	if retrying && scope != nil {
		witness := retirementRemoval{Directory: directory, DirectoryPath: path, DirectoryToken: token}
		if err := verifyIndependentRetirementTarget(checkout, checkoutDir, name, witness, scope); err != nil {
			return err
		}
	}
	refresh := func() error {
		if !recorded || legacy || (!started && removal.Database == nil && !removal.Released) {
			return nil
		}
		oldPath := removal.DirectoryPath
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
			removal.ReleasedFiles, err = bindRetirementFiles(ctx, dir, removal.ReleasedFiles, true)
			if err != nil {
				return err
			}
			if err := refresh(); err != nil {
				return err
			}
			return c.finishReleasedRetirement(ctx, path, dir, removal, checkLocation)
		}
	}
	if cancel && !started && !marked && removal.Database == nil {
		return checkOpenIndexEntry(unix.AT_FDCWD, checkout, checkoutDir, unix.S_IFDIR)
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
	if recorded && requiredAlias != "" && !started && removal.Database == nil {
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
		removal.ReleasedFiles, err = bindRetirementFiles(ctx, dir, removal.ReleasedFiles, false)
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
		removal.Files, err = bindRetirementFiles(ctx, dir, removal.Files, false)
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
		bound, err := bindRetirementFiles(ctx, dir, []legacyFile{*removal.Database}, false)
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
	if removal.Complete || removal.Canceled {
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
	if marked {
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
		if retrying {
			current, err := legacyFiles(dir)
			if err != nil || !slices.Equal(files, current) {
				return fmt.Errorf("%w: legacy inventory changed while converting retry at %q: %v", errRetirementUnknown, path, err)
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
		if retrying && name == ".codegraph-worktree-"+checkoutHash(checkout)[:24] {
			witnessedHistorical = true
		}
	}
	if cancel || conservative {
		return cancelRemoval()
	}

	target := ""
	if scope != nil {
		if err := verifyIndependentRetirementTarget(checkout, checkoutDir, name, removal, scope); err != nil {
			return err
		}
		target = path
	}
	if isHistoricalRetirementIndex(name) && !witnessedHistorical && !sameRetirementIndexPath(path, status.IndexPath) {
		target = path
	}
	if c.retirementVerifier != nil && target == "" {
		target = status.IndexPath
	}
	ctx, releaseSlot, err := admit(func() error { return remember(removal) })
	if err != nil {
		return err
	}
	defer releaseSlot()
	if err := check(); err != nil {
		return rememberTarget(err)
	}
	verified, err := c.verifyRetirementContent(ctx, checkout, checkoutDir, target, resume)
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
	if scope != nil {
		if err := verifyIndependentRetirementTarget(checkout, checkoutDir, name, removal, scope); err != nil {
			return err
		}
	}
	if verified.ContentCheck == "sandbox-required" || len(verified.SandboxOnly) != 0 {
		// Ruling 189 items 1 and 5: only the native runc reader may leave paths
		// to the in-sandbox reader. Any other route that does breaks the reader
		// contract: keep the index, count a coverage failure, and do not retry.
		c.log("retire-index %q: retirement coverage failure: contract fault: route %q delegated to the sandbox (%s)",
			path, verified.route, retirementPrivatePaths(verified.SandboxOnly))
		if err := cancelRemoval(); err != nil {
			return err
		}
		return fmt.Errorf("%w: the %s reader broke its contract, so the index stays", errRetirementIneligible, verified.route)
	}
	if target != "" {
		if verified.Mode == "local" {
			return fmt.Errorf("%w: no shared overlay was verified for scoped retirement of %q", errRetirementUnknown, path)
		}
	}
	if verified.Mode == "local" && verified.ContentCheck != "mismatch" {
		if !sameRetirementIndexPath(path, verified.IndexPath) {
			return fmt.Errorf("%w: local status cannot cancel pending index %q (%s)", errRetirementUnknown, path, retirementPrivatePaths([]string{verified.IndexPath}))
		}
		if err := cancelRemoval(); err != nil {
			return err
		}
		return fmt.Errorf("%w: verified index at %q is local", errRetirementIneligible, path)
	}
	expectedPath := status.IndexPath
	if target != "" {
		expectedPath = target
	}
	if !sameRetirementIndexPath(verified.IndexPath, expectedPath) {
		return rememberTarget(fmt.Errorf("%w: verified index path changed during retirement of %q (%s)", errRetirementUnknown,
			path, retirementPrivatePaths([]string{expectedPath, verified.IndexPath})))
	}
	if err := verifyRetirementIndexToken(checkout, path, token, directory, removal.DirectoryPath); err != nil {
		return err
	}
	if len(verified.Unreadable) != 0 {
		return rememberTarget(fmt.Errorf("%w: content verification in %q could not read its paths (%s)", errRetirementUnknown, path, retirementPrivatePaths(verified.Unreadable)))
	}
	// The reader's time cap: "pending" from today's S1 head, "unknown" with a
	// checkpoint from S1's next head (ruling 189a item 1 lists four verdicts).
	if verified.ContentCheck == "pending" || verified.ContentCheck == "unknown" && verified.VerificationCheckpoint != nil {
		if verified.Mode != "shared" || verified.State != "ready" || !verified.VerificationCheckpoint.valid() {
			return fmt.Errorf("%w: unverified content checkpoint for %q", errRetirementUnknown, path)
		}
		checkpoint := *verified.VerificationCheckpoint
		checkpoint.DirectoryToken = token
		return &retirementVerificationYield{checkpoint: checkpoint}
	}
	if verified.Mode == "shared" && verified.State == "ready" && verified.ContentCheck == "mismatch" {
		if err := cancelRemoval(); err != nil {
			return err
		}
		return fmt.Errorf("%w: shared index at %q has content check \"mismatch\"", errRetirementIneligible, path)
	}
	if verified.Mode != "shared" || verified.State != "ready" || verified.ContentCheck != "match" {
		return rememberTarget(fmt.Errorf("%w: index at %q has no verified ready shared match (%s)", errRetirementUnknown, path,
			retirementPrivateBytes(fmt.Appendf(nil, "%q", []string{verified.Mode, verified.State, verified.ContentCheck}))))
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
	modified time.Time
	checkout string
	deadline time.Time
}

func (c Consumer) listPendingRetirements(dir string) ([]pendingRetirement, error) {
	entries, err := listDirs(dir)
	if err != nil {
		return nil, err
	}
	var failures []error
	canonical := func(name string) bool {
		hash, ok := strings.CutSuffix(name, ".json")
		return ok && ValidEngineHash(hash)
	}
	for _, name := range entries.names {
		if canonical(name) {
			failures = append(failures, fmt.Errorf("%w: pending retirement %s is not a regular file", ErrObjectIntegrity, filepath.Join(dir, name)))
		}
	}
	var pending []pendingRetirement
	for _, entry := range entries.skipped {
		if !canonical(entry.Name()) {
			continue
		}
		filename := filepath.Join(dir, entry.Name())
		if !entry.Type().IsRegular() {
			failures = append(failures, fmt.Errorf("%w: pending retirement %s is not a regular file", ErrObjectIntegrity, filename))
			continue
		}
		info, err := entry.Info()
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				failures = append(failures, fmt.Errorf("%w: inspect pending retirement %q: %v", errRetirementUnknown, filename, err))
			}
			continue
		}
		record, err := readJSONFile[pendingIndexDeletion](filename)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				failures = append(failures, fmt.Errorf("read pending retirement %q: %w", filename, privateRetirementError(err)))
			}
			continue
		}
		if !record.validName(entry.Name()) {
			failures = append(failures, fmt.Errorf("pending retirement %q does not match its checkout (%s)", filename, retirementPrivatePaths([]string{record.Checkout})))
			continue
		}
		order := info.ModTime()
		if latest := retirementAttemptForOrder(filename + ".attempt"); latest.After(order) {
			order = latest
		}
		pending = append(pending, pendingRetirement{entry.Name(), order, record.Checkout, record.Deadline})
	}
	slices.SortStableFunc(pending, func(a, b pendingRetirement) int {
		order := func(entry pendingRetirement) time.Time {
			if !entry.deadline.IsZero() {
				return entry.deadline
			}
			return entry.modified.Add(retirementDeadline)
		}
		if comparison := order(a).Compare(order(b)); comparison != 0 {
			return comparison
		}
		return a.modified.Compare(b.modified)
	})
	now := time.Now()
	for _, entry := range pending {
		if !entry.deadline.IsZero() && !entry.deadline.After(now) {
			c.log("retire-index %q: still pending past its retirement deadline %s", entry.checkout, entry.deadline.UTC().Format(time.RFC3339))
		}
	}
	return pending, errors.Join(failures...)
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

func readRetirementAttempt(path string) (time.Time, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return time.Time{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > 128 {
		return time.Time{}, fmt.Errorf("invalid retirement attempt entry %q", path)
	}
	body, err := io.ReadAll(io.LimitReader(file, 129))
	if err != nil {
		return time.Time{}, err
	}
	var stamp time.Time
	err = decodeStoreRecord(body, &stamp)
	return stamp, err
}

func retirementAttemptForOrder(path string) time.Time {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return time.Time{}
	}
	return info.ModTime()
}

func (c Consumer) retryQueuedCheckout(ctx context.Context, queueDir int, checkout, pending string, snapshot time.Time) error {
	return c.retryRetirement(ctx, queueDir, checkout, pending, snapshot, nil, nil)
}

func (c Consumer) retryRetirement(ctx context.Context, queueDir int, checkout, pending string, snapshot time.Time, admit func() (int, error), hidden map[string]string) error {
	attemptClock := c.retirementClock
	if attemptClock == nil {
		attemptClock = clock.Real()
	}
	started := attemptClock.Now()
	bounded, cancel := context.WithTimeout(ctx, retirementDiscoveryTimeout)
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
	if stampReadErr == nil && !last.IsZero() && !last.Before(snapshot) && !last.After(time.Now()) {
		current, err := os.Lstat(pending)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !current.ModTime().After(last) {
			return nil
		}
	}
	if err := checkOpenIndexEntry(unix.AT_FDCWD, filepath.Dir(pending), queueDir, unix.S_IFDIR); err != nil {
		return errors.Join(err, stampReadErr)
	}

	slots := c.retirementSlots
	if slots == 0 {
		slots = retirementCheckoutWorkers
	}
	verificationBudget := retirementCheckoutTimeout
	if c.retirementVerifier != nil {
		verificationBudget = retirementReadWindow + retirementReportAllowance
	}
	verificationStarted := false
	observation := &retirementObservation{
		hidden: hidden,
		admitVerifier: func(attempt context.Context) (context.Context, func(), error) {
			var slot int
			var err error
			if admit != nil {
				slot, err = admit()
			} else if c.retirementVerifier != nil {
				slot, err = tryRetirementWorker(queueDir, slots)
			} else {
				wait := attempt
				if !verificationStarted {
					wait = ctx
				}
				slot, err = lockRetirementWorker(wait, queueDir, slots)
			}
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
	err = c.retireCheckedOutIndex(bounded, checkout, pending, false, queueDir, "", observation)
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
		retryBounded, retryCancel := context.WithTimeout(ctx, retirementDiscoveryTimeout)
		defer retryCancel()
		bounded, cancel = retryBounded, retryCancel
		verificationStarted = false
		err = c.retireCheckedOutIndex(bounded, checkout, pending, false, queueDir, "", observation)
	}
	if (!verificationStarted || observation.opaque) && errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return errors.Join(err, stampReadErr, advanceRetirementOrder(queueDir, pending))
	}
	observed := !observation.opaque && (err == nil || errors.Is(err, context.DeadlineExceeded))
	err = errors.Join(err, stampReadErr)
	if ctx.Err() != nil {
		return err
	}
	if !observed {
		// A resolved attempt can advance queue order without giving another
		// checkout view permission to skip its own verification.
		if c.checkRetirementVisibility(bounded, checkout, pending, false) == nil {
			err = errors.Join(err, advanceRetirementOrder(queueDir, pending))
		}
		return err
	}
	if _, statErr := os.Lstat(pending); errors.Is(statErr, os.ErrNotExist) {
		return err
	} else if statErr != nil {
		return errors.Join(err, statErr)
	}
	if stampErr := writeJSONFile(attemptPath, time.Now()); stampErr != nil {
		err = errors.Join(err, fmt.Errorf("record completed attempt in %q: %w", attemptPath, stampErr))
	}
	return err
}

func advanceRetirementOrder(queueDir int, pending string) error {
	times := []unix.Timespec{{Nsec: unix.UTIME_OMIT}, unix.NsecToTimespec(time.Now().UnixNano())}
	if err := unix.UtimesNanoAt(queueDir, filepath.Base(pending), times, unix.AT_SYMLINK_NOFOLLOW); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("record queue order for %q: %w", pending, err)
	}
	return nil
}

// Give each view a chance to try the witnessed directories it can see.
// retireDirectory checks each directory again and records opaque outcomes.
func (c Consumer) checkRetirementVisibility(ctx context.Context, checkout, pending string, countHidden bool) error {
	record, err := readJSONFile[pendingIndexDeletion](pending)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: pending receipt disappeared", errRetirementUnknown)
	}
	if err != nil {
		return fmt.Errorf("%w: read pending retirement %q: %w", errRetirementUnknown, pending, privateRetirementError(err))
	}
	if !record.validName(filepath.Base(pending)) || len(record.Removals) == 0 {
		return fmt.Errorf("%w: no original checkout and index identities could be verified", errRetirementUnknown)
	}
	if record.legacyCheckout() {
		if checkout != record.Checkout {
			return fmt.Errorf("%w: old retirement receipt %q needs its original checkout path %q", errRetirementUnknown, pending, record.Checkout)
		}
		root, err := retirementCheckoutRoot(ctx, checkout)
		if err != nil || root != checkout {
			return fmt.Errorf("%w: original checkout path %q for old retirement receipt: %v", errRetirementUnknown, checkout, err)
		}
		return nil
	}
	if !validRetirementDirectoryToken(record.CheckoutToken) {
		return fmt.Errorf("%w: no original checkout and index identities could be verified", errRetirementUnknown)
	}
	root, err := record.resolveCheckout(ctx, checkout)
	if err != nil {
		return err
	}
	checkout = root.path
	checkoutDir, err := unix.Open(checkout, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%w: open checkout %q: %v", errRetirementUnknown, checkout, err)
	}
	defer unix.Close(checkoutDir)
	identity, err := openIndexIdentity(unix.AT_FDCWD, checkout, checkoutDir, unix.S_IFDIR)
	if err != nil {
		return err
	}
	token, err := readRetirementDirectoryToken(checkoutDir)
	if err != nil || token != root.token || identity != root.identity {
		return fmt.Errorf("%w: checkout directory token for %q changed during visibility check: %v", errRetirementUnknown, checkout, err)
	}
	var opaque error
	for name, removal := range record.Removals {
		if name == "." || name == ".." || filepath.Base(name) != name || name == "" {
			return fmt.Errorf("%w: invalid pending retirement directory (%s)", errRetirementUnknown, retirementPrivatePaths([]string{name}))
		}
		if _, _, err := retirementIndexPath(checkout, name, removal, !removal.legacyFormat()); err != nil {
			if countHidden && removal.Marker != "" && retirementIndexInvisible(checkout, checkoutDir, name, removal) {
				return nil
			}
			opaque = fmt.Errorf("%w: lookup pending index directory (%s): %v", errRetirementUnknown, retirementPrivatePaths([]string{name}), err)
			continue
		}
		return nil
	}
	return opaque
}
