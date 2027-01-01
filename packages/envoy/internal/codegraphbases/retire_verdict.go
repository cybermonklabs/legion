package codegraphbases

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type retirementStatus struct {
	IndexPath              string                 `json:"indexPath"`
	Mode                   string                 `json:"mode"`
	State                  string                 `json:"state"`
	ContentCheck           string                 `json:"contentCheck"`
	Unreadable             []string               `json:"unreadable"`
	SandboxOnly            []string               `json:"sandboxOnly"`
	Records                []json.RawMessage      `json:"records"`
	Publication            *retirementPublication `json:"publication"`
	Census                 *retirementCensus      `json:"census,omitempty"`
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

type retirementFirstPass struct {
	IndexPath   string                 `json:"indexPath"`
	Mode        string                 `json:"mode"`
	State       string                 `json:"state"`
	SandboxOnly []string               `json:"sandboxOnly"`
	Records     []json.RawMessage      `json:"records"`
	Publication *retirementPublication `json:"publication"`
	Census      *retirementCensus      `json:"census,omitempty"`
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
	return checkpoint.Reason == "time-cap" && (checkpoint.CheckedFiles > 0 || checkpoint.CheckedFiles == 0 && checkpoint.First != nil) &&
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

func retirementTimeCapWithoutProgress(status retirementStatus) bool {
	checkpoint := status.VerificationCheckpoint
	return status.Mode == "shared" && status.State == "ready" &&
		(status.ContentCheck == "pending" || status.ContentCheck == "unknown") && len(status.Unreadable) == 0 &&
		len(status.SandboxOnly) == 0 && !readerCheckpointFault(status) &&
		checkpoint != nil && checkpoint.Reason == "time-cap" && checkpoint.CheckedFiles == 0
}

func retirementKeepCheckpoint(resume *retirementCheckpoint, reply retirementStatus) retirementVerdict {
	checkpoint := *resume
	return retirementVerdict{action: retirementYield, indexPath: reply.IndexPath, checkpoint: &checkpoint}
}

func retirementTimeCapAt(reply retirementStatus) retirementVerdict {
	checkpoint := *reply.VerificationCheckpoint
	return retirementVerdict{action: retirementYield, indexPath: reply.IndexPath, checkpoint: &checkpoint}
}

type retirementVerificationYield struct {
	checkpoint retirementCheckpoint
}

func (*retirementVerificationYield) Error() string {
	return "legacy index content verification reached its time cap"
}

var retirementStatusArgs = []string{"status", "--json"}

func (c Consumer) retirementStatus(ctx context.Context, checkout string) (retirementStatus, error) {
	args := retirementStatusArgs
	cmd := c.command(ctx, args...)
	cmd.Dir = checkout
	cmd.WaitDelay = c.retirementWait()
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
		if phase == "" && resume != nil && retirementTimeCapWithoutProgress(*local) {
			return retirementKeepCheckpoint(resume, *local)
		}
		return singleRetirementVerdict(request, *local)
	}

	readingSavedFirst := phase == retirementPhaseSandbox || phase == retirementPhaseNativeFinal
	if readingSavedFirst {
		saved := resume.First
		first = &retirementStatus{IndexPath: saved.IndexPath, Mode: saved.Mode, State: saved.State,
			ContentCheck: "sandbox-required", SandboxOnly: saved.SandboxOnly, Records: saved.Records, Publication: saved.Publication, Census: saved.Census}
	}
	if first == nil {
		request.Cursor = cursor
		return retirementVerdict{next: request}
	}
	if first.ContentCheck != "sandbox-required" {
		if len(first.SandboxOnly) != 0 {
			return retirementPending("the native reader gave a final pass before the in-sandbox reader read its paths", retirementPrivatePaths(first.SandboxOnly))
		}
		if resume != nil && retirementTimeCapWithoutProgress(*first) {
			return retirementKeepCheckpoint(resume, *first)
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
	if !first.Census.valid() {
		if readingSavedFirst {
			return retirementVerdict{next: request, restart: true}
		}
		return retirementPending("the native first pass named no valid census", retirementPrivateBytes(fmt.Appendf(nil, "%+v", first.Census)))
	}

	stopAt := func(verdict retirementVerdict, phase, sandboxVerdict string) retirementVerdict {
		verdict.checkpoint.Phase = phase
		verdict.checkpoint.SandboxVerdict = sandboxVerdict
		verdict.checkpoint.First = &retirementFirstPass{IndexPath: first.IndexPath, Mode: first.Mode, State: first.State,
			SandboxOnly: first.SandboxOnly, Records: first.Records, Publication: first.Publication, Census: first.Census}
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
		if retirementTimeCapWithoutProgress(*local) {
			if phase == retirementPhaseSandbox {
				return retirementKeepCheckpoint(resume, *local)
			}
			if verdict := stopAt(retirementTimeCapAt(*local), retirementPhaseSandbox, ""); verdict.checkpoint.valid() {
				return verdict
			}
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
		next.Census = first.Census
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
	if retirementTimeCapWithoutProgress(*final) {
		if phase == retirementPhaseNativeFinal {
			return retirementKeepCheckpoint(resume, *final)
		}
		if verdict := stopAt(retirementTimeCapAt(*final), retirementPhaseNativeFinal, sandboxVerdict); verdict.checkpoint.valid() {
			return verdict
		}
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
