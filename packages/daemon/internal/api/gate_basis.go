package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/sjawhar/envoy/dispatchbody"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/blockref"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const reasonRunes = 1000

const servesAttribute = "serves"

func (req GateRegisterRequest) basisNamed() bool {
	return req.BasisArtifactID != "" || req.BasisVersion != 0 || req.Reason != ""
}

func (s *server) refuseBasisInput(w http.ResponseWriter, r *http.Request, req GateRegisterRequest) bool {
	if !req.basisNamed() {
		return false
	}
	var missing []string
	if req.BasisArtifactID == "" {
		missing = append(missing, "basisArtifactId")
	}
	if req.BasisVersion == 0 {
		missing = append(missing, "basisVersion")
	}
	if req.Reason == "" {
		missing = append(missing, "reason")
	}
	switch characters := utf8.RuneCountInString(req.Reason); {
	case len(missing) > 0:
		s.writeFailure(w, r, http.StatusBadRequest, "BASIS_INCOMPLETE", fmt.Sprintf(
			"basisArtifactId, basisVersion and reason come together or not at all, and this call leaves out %s; name all three to register on an ancestor's approval, or none to register the issue's own document",
			strings.Join(missing, " and ")))
		return true
	case !validUUID(req.BasisArtifactID):
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ARTIFACT_ID", "basisArtifactId must be a UUID")
		return true
	case req.BasisVersion < 1:
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_VERSION", "basisVersion must be positive")
		return true
	case characters > reasonRunes:
		s.writeFailure(w, r, http.StatusBadRequest, "REASON_INVALID", fmt.Sprintf(
			"the reason is %d characters, and a registration on a basis carries a reason of 1 to %d characters; shorten it", characters, reasonRunes))
		return true
	}
	if over := dispatchbody.Check(req.Reason); dispatchbody.IsDecisionBlock(over) {
		s.writeFailure(w, r, http.StatusBadRequest, "REASON_HOLDS_DECISION_BLOCK", fmt.Sprintf(
			"the reason holds a decision block, and the daemon posts the reason on the issue as a comment, where nobody can answer one: %s; nothing was recorded, so register again with a reason that states the decision rather than asking for it",
			over))
		return true
	}
	return false
}

type readFailure struct {
	what     string
	err      error
	artifact string
	version  int
}

func (f *readFailure) Error() string { return "read " + f.what + ": " + f.err.Error() }
func (f *readFailure) Unwrap() error { return f.err }

func (s *server) refuseFailedRead(w http.ResponseWriter, r *http.Request, err error) {
	what, cause := "Dispatch", err
	var fields []slog.Attr
	var failure *readFailure
	if errors.As(err, &failure) {
		what, cause = failure.what, failure.err
		if failure.artifact != "" {
			fields = artifactVersionFields(failure.artifact, failure.version)
		}
	}
	if errors.Is(cause, dispatch.ErrStoredFile) {
		s.writeFailure(w, r, http.StatusConflict, "VERSION_STORED_FILE", fmt.Sprintf(
			"Dispatch serves %s as a stored file's bytes, not as Markdown, so Legion cannot read the requirements and checks it holds. Nothing was recorded. No retry passes: that document needs a version written as Markdown, and the gate can be registered once it has one",
			what))
		return
	}
	if answer, without := dispatch.WithoutBlocks(cause); without {
		s.writeFailure(w, r, http.StatusBadGateway, "BLOCKS_UNREADABLE", fmt.Sprintf(
			"Dispatch gave %s without its blocks (%s), so Legion cannot read the requirements and checks it holds. Nothing was recorded. Register the gate again: it can pass once a roll of Dispatch ends. Otherwise Dispatch needs an upgrade that reads these blocks, or the version needs a fix that Dispatch's build can read",
			what, answer))
		return
	}
	s.refuseDispatchRead(w, r, what, "register_gate", cause, fields...)
}

func artifactVersionFields(artifact string, version int) []slog.Attr {
	return []slog.Attr{slog.String("artifact", artifact), slog.Int("version", version)}
}

func (s *server) refuseDispatchRead(w http.ResponseWriter, r *http.Request, what, operation string, err error, fields ...slog.Attr) {
	s.refuseDispatchReadDetail(w, r, what, operation, dispatch.ReadFailureDetail(err), fields...)
}

func (s *server) refuseDispatchReadDetail(w http.ResponseWriter, r *http.Request, what, operation, detail string, fields ...slog.Attr) {
	s.log.LogAttrs(r.Context(), slog.LevelWarn, "api: Dispatch read failed",
		append([]slog.Attr{slog.String("operation", operation), slog.String("read", what), slog.String("cause", detail)}, fields...)...)
	s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_FAILED", fmt.Sprintf("Dispatch read of %s failed (%s); retry %s", what, detail, operation))
}

func (s *server) gateAncestors(ctx context.Context, root dispatch.Issue, visit func(above dispatch.Issue) (stop bool, err error)) error {
	seen := map[string]bool{root.Key: true}
	for parent := root.Parent; parent != nil && *parent != "" && !seen[*parent]; {
		key := *parent
		seen[key] = true
		above, path, err := dispatch.ReadIssueRowWithPath(ctx, s.dispatch, key)
		if err == nil {
			err = registrationIssueReadError(above, path)
			if err == nil && above.Key != key {
				err = dispatch.InvalidRead(path, "Dispatch answered a different issue than the requested ancestor")
			}
		}
		if err != nil {
			return &readFailure{what: key, err: err}
		}
		if stop, err := visit(above); stop || err != nil {
			return err
		}
		parent = above.Parent
	}
	return nil
}

func registrationIssueReadError(issue dispatch.Issue, path string) error {
	switch {
	case !claim.IsIssueKey(issue.Key):
		return dispatch.InvalidRead(path, "the issue row contains an invalid issue key")
	case issue.Parent != nil && *issue.Parent != "" && !claim.IsIssueKey(*issue.Parent):
		return dispatch.InvalidRead(path, "the issue row contains an invalid parent issue key")
	case issue.PrimaryArtifactID != "" && !validUUID(issue.PrimaryArtifactID):
		return dispatch.InvalidRead(path, "the issue row contains an invalid primary artifact ID")
	case issue.VerificationArtifactID != "" && !validUUID(issue.VerificationArtifactID):
		return dispatch.InvalidRead(path, "the issue row contains an invalid verification artifact ID")
	}
	return nil
}

func (s *server) registrationApproval(ctx context.Context, artifactID string) (dispatch.Approval, error) {
	approval, err := s.dispatch.Approval(ctx, artifactID)
	if err == nil && approval.IssueKey != "" && !claim.IsIssueKey(approval.IssueKey) {
		return dispatch.Approval{}, dispatch.InvalidRead(dispatch.ArtifactPath(artifactID), "the approval contains an invalid issue key")
	}
	return approval, err
}

func stepDocumentOf(step record.DesignStep, issue dispatch.Issue) string {
	if step == record.DesignStepCriteria && !issue.RequirementsAsNodes {
		return issue.VerificationArtifactID
	}
	return issue.PrimaryArtifactID
}

func reviewed(approval dispatch.Approval) bool {
	return approval.State != "draft"
}

func approvalShown(approval dispatch.Approval) string {
	version := 0
	if approval.Version != nil {
		version = *approval.Version
	}
	by := actorNamed(approval.By)
	switch approval.State {
	case "approved":
		switch {
		case approval.Stands() && version == approval.LatestVersion:
			return fmt.Sprintf("an approval of its latest version %d by %s", version, by)
		case approval.Stands():
			return fmt.Sprintf("an approval of version %d by %s, which Dispatch reports current for its latest version %d", version, by, approval.LatestVersion)
		case approval.OwesDigest():
			return fmt.Sprintf("an approval of version %d by %s, which Dispatch does not report current for its latest version %d while it owes that version's digest",
				version, by, approval.LatestVersion)
		}
		return fmt.Sprintf("an approval of version %d by %s, which Dispatch does not report current for its latest version %d", version, by, approval.LatestVersion)
	case "stale":
		return fmt.Sprintf("an approval of version %d by %s, older than its latest version %d, and no open approval request", version, by, approval.LatestVersion)
	case "changes_requested":
		return fmt.Sprintf("a changes request on version %d by %s", version, by)
	case "awaiting":
		turn := "the person"
		if approval.WaitingOn != "human" {
			turn = "the " + cmp.Or(approval.WaitingOn, "agent")
		}
		return fmt.Sprintf("an open approval request (ask %s) at its latest version %d, waiting on %s", cmp.Or(approval.AskID, "with no id"), approval.LatestVersion, turn)
	case "draft":
		return fmt.Sprintf("no review and no open approval request at its latest version %d", approval.LatestVersion)
	}
	return fmt.Sprintf("the approval state %q at its latest version %d", approval.State, approval.LatestVersion)
}

func (s *server) registrationBasis(w http.ResponseWriter, r *http.Request, grant credential.Grant, req GateRegisterRequest, step record.DesignStep,
	root dispatch.Issue, document string, own dispatch.Approval, reviews func() ([]dispatch.Review, error)) (*record.GateBasis, bool) {
	ctx := r.Context()
	refuse := func(code, format string, args ...any) (*record.GateBasis, bool) {
		s.writeFailure(w, r, http.StatusConflict, code, fmt.Sprintf(format, args...))
		return nil, false
	}
	failed := func(err error) (*record.GateBasis, bool) {
		s.refuseFailedRead(w, r, err)
		return nil, false
	}

	if req.Version < own.LatestVersion {
		return refuse("ROOT_VERSION_NOT_LATEST", "Dispatch shows %s's %s (%s) at version %d, and the call names version %d; a registration on a basis names the latest version of the issue's own document",
			root.Key, step.Document(), document, own.LatestVersion, req.Version)
	}
	if own.Stands() && own.ByPerson() {
		return nil, true
	}
	list, err := reviews()
	if err != nil {
		return failed(err)
	}
	if len(list) > 0 && list[0].State == "changes_requested" {
		return refuse("ROOT_CHANGES_REQUESTED", "the newest review of %s's %s (%s) is a changes request on version %d by %s, whatever its approval shows now; a root follows that request, so request a person's approval of the issue's own document rather than registering on a basis",
			root.Key, step.Document(), document, list[0].Version, actorNamed(list[0].Actor))
	}

	basisID := strings.ToLower(req.BasisArtifactID)
	shown, err := s.registrationApproval(ctx, basisID)
	switch {
	case dispatch.Missing(err):
		return refuse("BASIS_NOT_ON_CHAIN", "Dispatch has no document %s, so it belongs to no issue on %s's child_of chain", basisID, root.Key)
	case err != nil:
		return failed(&readFailure{what: fmt.Sprintf("the approval of %s for basis version %d", basisID, req.BasisVersion),
			err: err, artifact: basisID, version: req.BasisVersion})
	}
	intake.LogRefusedApproval(s.log, basisID, shown, "read", "ancestor")
	var chain []dispatch.Issue
	var ancestor *dispatch.Issue
	if shown.IssueKey != "" && shown.IssueKey != root.Key {
		if err := s.gateAncestors(ctx, root, func(above dispatch.Issue) (bool, error) {
			if above.Key == shown.IssueKey {
				ancestor = &above
				return true, nil
			}
			chain = append(chain, above)
			return false, nil
		}); err != nil {
			return failed(err)
		}
	}
	switch {
	case shown.IssueKey == "":
		return refuse("BASIS_NOT_ON_CHAIN", "Dispatch shows %s on no issue, as a project's document; a basis is the same step's document of an issue above %s on its child_of chain",
			basisID, root.Key)
	case shown.IssueKey == root.Key:
		return refuse("BASIS_NOT_ON_CHAIN", "Dispatch shows %s on %s itself; a basis is the same step's document of an issue above %s on its child_of chain",
			basisID, root.Key, root.Key)
	case ancestor == nil:
		return refuse("BASIS_NOT_ON_CHAIN", "Dispatch shows %s on %s, which is not on %s's child_of chain (%s); a basis is the same step's document of an issue above the root",
			basisID, shown.IssueKey, root.Key, chainNames(root, chain))
	}
	if !stepDocumentOnIssue(step, *ancestor, basisID, shown) {
		return refuse("GATE_STEP_DOCUMENT_MISMATCH", "%s is not the %s step's document of %s; that step records the issue's %s, and its basis is the ancestor's %s",
			basisID, step, ancestor.Key, step.Document(), step.Document())
	}
	for _, nearer := range chain {
		id := stepDocumentOf(step, nearer)
		if id == "" {
			continue
		}
		approval, err := s.registrationApproval(ctx, id)
		if err != nil {
			return failed(&readFailure{what: id, err: err})
		}
		intake.LogRefusedApproval(s.log, id, approval, "read", "nearer")
		if reviewed(approval) {
			return refuse("BASIS_NOT_NEAREST", "%s stands between %s and %s on the child_of chain, and Dispatch shows on its %s (%s) %s; the basis is the nearest ancestor whose %s has a review or an open approval request, so register on %s's document or request a person's approval of the issue's own",
				nearer.Key, root.Key, ancestor.Key, step.Document(), id, approvalShown(approval), step.Document(), nearer.Key)
		}
	}

	if !dispatch.CarriesLegionLabel(ancestor.Labels) {
		return refuse("BASIS_NOT_IN_LEGION", "%s carries no %q label in Dispatch (its labels: %s); a basis is an issue Legion works on",
			ancestor.Key, dispatch.LegionLabel, labelNames(ancestor.Labels))
	}
	if record.AcceptedStatus(ancestor.Status) {
		return refuse("BASIS_ACCEPTED", "Dispatch shows %s %s, so it has been accepted; %s", ancestor.Key, ancestor.Status, record.BasisNotYetAccepted)
	}
	recorded, err := s.recordedIssue(ctx, ancestor.Key)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the record of "+ancestor.Key)
		return nil, false
	}
	if recorded != nil && record.Accepted(*recorded) {
		return refuse("BASIS_ACCEPTED", "the daemon records %s in %s, so it has accepted the head the step before %s's retro passed; %s",
			ancestor.Key, record.StandsAt(*recorded), ancestor.Key, record.BasisNotYetAccepted)
	}

	session := ""
	if machine, holds := s.claimHolds(grant); holds {
		session = machine.Claim().Session
	}
	basis := &record.GateBasis{Issue: ancestor.Key, ArtifactID: basisID, Version: req.BasisVersion, Reason: req.Reason, Session: session}
	switch {
	case shown.Stands():
		approved := shown.LatestVersion
		if shown.Version != nil {
			approved = *shown.Version
		}
		approvedAt, givenAt := fmt.Sprintf("its latest version %d", approved), fmt.Sprintf("version %d", approved)
		if approved < shown.LatestVersion {
			current := fmt.Sprintf("version %d, which Dispatch reports current for its latest version %d", approved, shown.LatestVersion)
			approvedAt, givenAt = current, current+","
		}
		if req.BasisVersion != shown.LatestVersion {
			return refuse("BASIS_VERSION_MISMATCH", "Dispatch shows %s's %s (%s) approved at %s, and the call names version %d; name version %d",
				ancestor.Key, step.Document(), basisID, approvedAt, req.BasisVersion, shown.LatestVersion)
		}
		if !shown.ByPerson() {
			return refuse("BASIS_NOT_BY_PERSON", "the approval of %s's %s (%s) at %s was given by %s, not by a person; a basis is a person's approval, so request a person's approval of the issue's own document",
				ancestor.Key, step.Document(), basisID, givenAt, makerNamed(shown.By, shown.Kind))
		}
		basis.Approval, basis.Approver = record.EventMark{Seq: shown.Seq, At: shown.At}, shown.By.Name()
	case shown.State == "awaiting":
		if ancestor.RequirementsAsNodes {
			return refuse("BASIS_NOT_APPROVED", "%s's primary document needs a person's standing approval of a saved specification revision", ancestor.Key)
		}
		if req.BasisVersion != shown.LatestVersion {
			return refuse("BASIS_VERSION_MISMATCH", "Dispatch shows %s's %s (%s) at its latest version %d with an open approval request, and the call names version %d; a pending basis names version %d",
				ancestor.Key, step.Document(), basisID, shown.LatestVersion, req.BasisVersion, shown.LatestVersion)
		}
		if shown.AskID == "" || shown.WaitingOn != "human" {
			return refuse("BASIS_REQUEST_NOT_OPEN", "Dispatch shows %s's %s (%s) with %s; a pending basis waits on a request that waits on the person",
				ancestor.Key, step.Document(), basisID, approvalShown(shown))
		}
		basisReviews, err := s.dispatch.Reviews(ctx, basisID)
		if err != nil {
			return failed(&readFailure{what: fmt.Sprintf("the reviews of %s for basis version %d", basisID, req.BasisVersion),
				err: err, artifact: basisID, version: req.BasisVersion})
		}
		for _, review := range basisReviews {
			intake.LogRefusedReview(s.log, ancestor.Key, basisID, review, "read", "ancestor_reviews")
			if review.Version == shown.LatestVersion {
				if review.Kind != nil && *review.Kind == "parent_owner" {
					return refuse("BASIS_REQUEST_NOT_OPEN", "open approval request %s still waits on a person, but version %d of %s's %s (%s) was already %s by %s; a pending basis must name a version with no review",
						shown.AskID, shown.LatestVersion, ancestor.Key, step.Document(), basisID, review.State, actorNamed(review.Actor))
				}
				return refuse("BASIS_REQUEST_NOT_OPEN", "version %d of %s's %s (%s) already holds a review (%s by %s), so the request open on it no longer waits for the person's answer to that version",
					shown.LatestVersion, ancestor.Key, step.Document(), basisID, review.State, actorNamed(review.Actor))
			}
		}
		basis.Pending = &record.PendingBasis{Ask: shown.AskID}
	default:
		return refuse("BASIS_NOT_APPROVED", "Dispatch shows on %s's %s (%s) %s; a basis is a person's approval that Dispatch reports current for its latest version, or an open approval request of that version waiting on the person",
			ancestor.Key, step.Document(), basisID, approvalShown(shown))
	}

	if root.RequirementsAsNodes || ancestor.RequirementsAsNodes {
		if root.RequirementsAsNodes != ancestor.RequirementsAsNodes {
			return refuse("VIEW_SERVES_OUTSIDE_BASIS", "%s and %s use different requirements representations", root.Key, ancestor.Key)
		}
		serves, refusal, err := s.markedViewOf(ctx, root, *ancestor, shown, chain)
		if err != nil {
			return failed(err)
		}
		if refusal != nil {
			return refuse(refusal.code, "%s", refusal.message)
		}
		basis.Serves = serves
		return basis, true
	}

	primary, version := basisID, req.BasisVersion
	if step != record.DesignStepSpec {
		primary = ancestor.PrimaryArtifactID
		if primary == "" {
			return refuse("BASIS_NO_REQUIREMENTS", "Dispatch shows no primary document of %s, so it marks no requirement block and no root is a view on it; request a person's approval of the issue's own %s",
				ancestor.Key, step.Document())
		}
		latest, err := s.registrationApproval(ctx, primary)
		if err != nil {
			return failed(&readFailure{what: primary, err: err})
		}
		version = latest.LatestVersion
	}
	requirements, err := s.requirementsOf(ctx, ancestor.Key, primary, version)
	if err != nil {
		return failed(err)
	}
	if len(requirements) == 0 {
		return refuse("BASIS_NO_REQUIREMENTS", "%s's primary document (%s) at version %d marks no requirement block, so no root is a view on it; request a person's approval of the issue's own %s",
			ancestor.Key, primary, version, step.Document())
	}

	serves, refusal, err := s.viewOf(ctx, root.Key, viewBasis{issue: ancestor.Key, version: version, requirements: requirements})
	if err != nil {
		return failed(err)
	}
	if refusal != nil {
		return refuse(refusal.code, "%s", refusal.message)
	}
	basis.Serves = serves
	return basis, true
}

func makerNamed(by dispatch.Actor, kind *string) string {
	if dispatch.ByPerson(by, nil) && !dispatch.ByPerson(by, kind) {
		return fmt.Sprintf("%s in a review of kind %s", actorNamed(by), dispatch.ReviewKindNamed(kind))
	}
	return actorNamed(by)
}

func (s *server) viewFact(w http.ResponseWriter, r *http.Request, root dispatch.Issue) (string, bool) {
	ctx := r.Context()
	var nearest dispatch.Issue
	var shown dispatch.Approval
	var chain []dispatch.Issue
	if err := s.gateAncestors(ctx, root, func(above dispatch.Issue) (bool, error) {
		if above.PrimaryArtifactID == "" {
			chain = append(chain, above)
			return false, nil
		}
		approval, err := s.registrationApproval(ctx, above.PrimaryArtifactID)
		if err != nil {
			return false, &readFailure{what: above.PrimaryArtifactID, err: err}
		}
		if !reviewed(approval) {
			chain = append(chain, above)
			return false, nil
		}
		nearest, shown = above, approval
		return true, nil
	}); err != nil {
		s.refuseFailedRead(w, r, err)
		return "", false
	}
	if nearest.Key == "" {
		return "", true
	}
	if root.RequirementsAsNodes || nearest.RequirementsAsNodes {
		if root.RequirementsAsNodes != nearest.RequirementsAsNodes || !shown.ByPerson() || !shown.Stands() {
			return "", true
		}
		_, refusal, err := s.markedViewOf(ctx, root, nearest, shown, chain)
		if err != nil {
			s.refuseFailedRead(w, r, err)
			return "", false
		}
		if refusal != nil {
			return "", true
		}
		return nearest.Key, true
	}
	requirements, err := s.requirementsOf(ctx, nearest.Key, nearest.PrimaryArtifactID, shown.LatestVersion)
	if err != nil {
		s.refuseFailedRead(w, r, err)
		return "", false
	}
	if len(requirements) == 0 {
		return "", true
	}
	_, refusal, err := s.viewOf(ctx, root.Key, viewBasis{issue: nearest.Key, version: shown.LatestVersion, requirements: requirements})
	if err != nil {
		s.refuseFailedRead(w, r, err)
		return "", false
	}
	if refusal != nil {
		return "", true
	}
	return nearest.Key, true
}

func (s *server) requirementsOf(ctx context.Context, issue, document string, version int) ([]string, error) {
	blocks, err := s.dispatch.VersionBlocks(ctx, document, version)
	if err != nil {
		return nil, &readFailure{what: versionNamed(issue, document, version), err: err, artifact: document, version: version}
	}
	return dispatch.RequirementIDs(blocks), nil
}

func versionNamed(issue, document string, version int) string {
	return fmt.Sprintf("version %d of %s's document %s", version, issue, document)
}

type viewBasis struct {
	issue        string
	version      int
	requirements []string
}

type viewRefusal struct{ code, message string }

type viewDocument struct {
	artifact dispatch.Artifact
	blocks   []dispatch.DocumentBlock
}

func (s *server) viewOf(ctx context.Context, root string, basis viewBasis) ([]string, *viewRefusal, error) {
	artifacts, err := s.dispatch.Artifacts(ctx, root)
	if err != nil {
		return nil, nil, &readFailure{what: "the documents of " + root, err: err}
	}
	var documents []viewDocument
	for _, artifact := range artifacts {
		if !artifact.Document() || artifact.LatestVersion < 1 {
			continue
		}
		if !validUUID(artifact.ID) {
			return nil, nil, &readFailure{what: "the documents of " + root,
				err: dispatch.InvalidRead(dispatch.IssueArtifactsPath(root), "the artifact listing contains an invalid document ID")}
		}
		blocks, err := s.dispatch.VersionBlocks(ctx, artifact.ID, artifact.LatestVersion)
		if err != nil {
			return nil, nil, &readFailure{what: versionNamed(root, artifact.ID, artifact.LatestVersion),
				err: err, artifact: artifact.ID, version: artifact.LatestVersion}
		}
		documents = append(documents, viewDocument{artifact: artifact, blocks: blocks})
	}
	refuse := func(code, format string, args ...any) ([]string, *viewRefusal, error) {
		return nil, &viewRefusal{code: code, message: fmt.Sprintf(format, args...)}, nil
	}

	verification := -1
	for index, document := range documents {
		part := documentPart(document.artifact)
		if part == record.DesignStepCriteria && verification < 0 {
			verification = index
		}
		if part == "" {
			continue
		}
		for _, block := range document.blocks {
			if block.Type == dispatch.RequirementBlockType {
				return refuse("VIEW_HOLDS_REQUIREMENT", "%s holds requirement block %s; a view on %s holds no requirement of its own, so serve %s's requirements from the Verification document's checks and send a requirement %s does not state to the architect that owns %s",
					documentNamed(root, document.artifact), block.ID, basis.issue, basis.issue, basis.issue, basis.issue)
			}
		}
	}
	if verification < 0 {
		return refuse("VIEW_NO_VERIFICATION", "Dispatch lists no Verification document of %s at a version; a view's checks, each serving a requirement block of %s's primary document, stand in its Verification document",
			root, basis.issue)
	}
	var checks []dispatch.DocumentBlock
	for _, block := range documents[verification].blocks {
		if block.Type == record.CheckBlockType {
			checks = append(checks, block)
		}
	}
	if len(checks) == 0 {
		return refuse("VIEW_NO_CHECK", "%s holds no check block; a view holds at least one check, each serving a requirement block of %s's primary document",
			documentNamed(root, documents[verification].artifact), basis.issue)
	}
	for index, document := range documents {
		if index == verification {
			continue
		}
		for _, block := range document.blocks {
			if block.Type == record.CheckBlockType {
				return refuse("VIEW_CHECK_OUTSIDE_VERIFICATION", "%s holds check block %s; a result is recorded only against a check of the Verification document, so a view keeps every check there",
					documentNamed(root, document.artifact), block.ID)
			}
		}
	}
	primary := dispatch.DocumentRef(basis.issue, true, "") + "#b-"
	var serves []string
	for _, check := range checks {
		refs := strings.Fields(check.Attributes[servesAttribute])
		if len(refs) == 0 {
			return refuse("VIEW_CHECK_SERVES_NOTHING", "check %s of %s serves no block; each check of a view serves a requirement block of %s's primary document at version %d",
				check.ID, documentNamed(root, documents[verification].artifact), basis.issue, basis.version)
		}
		for _, ref := range refs {
			unpinned := blockref.Unpinned(ref)
			if !strings.HasPrefix(unpinned, primary) || !slices.Contains(basis.requirements, blockref.ID(ref)) {
				return refuse("VIEW_SERVES_OUTSIDE_BASIS", "check %s of %s serves %s, which is no requirement block of %s's primary document at version %d (it marks %s); each block a view's check serves is one of those",
					check.ID, documentNamed(root, documents[verification].artifact), ref, basis.issue, basis.version, strings.Join(basis.requirements, ", "))
			}
			if pinned := unpinned + "@v" + strconv.Itoa(basis.version); !slices.Contains(serves, pinned) {
				serves = append(serves, pinned)
			}
		}
	}
	return serves, nil, nil
}

func (s *server) markedViewOf(ctx context.Context, root, ancestor dispatch.Issue, approval dispatch.Approval, chain []dispatch.Issue) ([]string, *viewRefusal, error) {
	refuse := func(code, format string, args ...any) ([]string, *viewRefusal, error) {
		return nil, &viewRefusal{code: code, message: fmt.Sprintf(format, args...)}, nil
	}
	snapshot, err := dispatch.ReadApprovedSpecification(ctx, s.dispatch, ancestor, approval)
	if err != nil {
		return nil, nil, &readFailure{what: "the approved requirements of " + ancestor.Key, err: err}
	}
	approved := make(map[string]bool)
	eligible := make(map[string][]string)
	for _, req := range snapshot.Requirements {
		if req.State == "settled" {
			approved[req.Ref] = true
			eligible[req.Ref] = []string{req.Ref}
		}
	}
	if len(approved) == 0 {
		return refuse("BASIS_NO_REQUIREMENTS", "%s has no settled requirement in its approved specification revision", ancestor.Key)
	}

	artifacts := sync.OnceValues(func() ([]dispatch.Artifact, error) { return s.dispatch.Artifacts(ctx, ancestor.Key) })
	tasks := make(map[dispatch.SpecSource][]string)
	resolve := func(source dispatch.SpecSource) ([]string, error) {
		if source.Removed || source.ID == "" {
			return nil, nil
		}
		switch source.Kind {
		case "requirement":
			if source.Ref == "dispatch://requirement/"+source.ID {
				return eligible[source.Ref], nil
			}
		case "block":
			if refs, read := tasks[source]; read {
				return refs, nil
			}
			refs, err := s.markedPlanTaskRequirements(ctx, ancestor.Key, source, approved, artifacts)
			if err != nil {
				return nil, err
			}
			tasks[source] = refs
			return refs, nil
		}
		return nil, nil
	}
	addIssue := func(issue string, completeTargets bool) (dispatch.SpecBasis, error) {
		spec, err := s.dispatch.SpecificationBasis(ctx, issue, nil, completeTargets)
		if err != nil {
			return dispatch.SpecBasis{}, &readFailure{what: "the requirements and checks of " + issue, err: err}
		}
		owned := make(map[string][]string)
		for _, req := range spec.Requirements {
			if req.ParentKind != req.Parent.Kind || req.ParentID != req.Parent.ID {
				continue
			}
			refs, err := resolve(req.Parent)
			if err != nil {
				return dispatch.SpecBasis{}, err
			}
			if len(refs) != 0 {
				owned[req.Ref] = refs
			}
		}
		for ref, refs := range owned {
			eligible[ref] = refs
		}
		return spec, nil
	}

	for i := len(chain) - 1; i >= 0; i-- {
		if _, err := addIssue(chain[i].Key, false); err != nil {
			return nil, nil, err
		}
	}
	child, err := addIssue(root.Key, true)
	if err != nil {
		return nil, nil, err
	}
	var serves []string
	for _, check := range child.Checks {
		if check.State != "settled" {
			continue
		}
		if len(check.Targets) == 0 && len(check.Serves) == 0 {
			return refuse("VIEW_CHECK_SERVES_NOTHING", "check %s of %s serves no requirement", check.ID, root.Key)
		}
		if len(check.Targets) != len(check.Serves) {
			return refuse("VIEW_SERVES_OUTSIDE_BASIS", "Dispatch did not identify every requirement that check %s of %s serves", check.ID, root.Key)
		}
		for i, target := range check.Targets {
			refs, err := resolve(target)
			if err != nil {
				return nil, nil, err
			}
			if target.Ref != check.Serves[i] || len(refs) == 0 {
				return refuse("VIEW_SERVES_OUTSIDE_BASIS", "check %s of %s serves %s, which does not reach the approved requirements of %s", check.ID, root.Key, target.Ref, ancestor.Key)
			}
			for _, ref := range refs {
				if !slices.Contains(serves, ref) {
					serves = append(serves, ref)
				}
			}
		}
	}
	if len(serves) == 0 {
		return refuse("VIEW_NO_CHECK", "%s has no settled check serving the approved requirements of %s", root.Key, ancestor.Key)
	}
	return serves, nil, nil
}

func (s *server) markedPlanTaskRequirements(ctx context.Context, issue string, source dispatch.SpecSource, approved map[string]bool,
	list func() ([]dispatch.Artifact, error)) ([]string, error) {
	document, blockID, ok := strings.Cut(source.ID, "#")
	slug, onIssue := strings.CutPrefix(document, issue+"/")
	refDocument, _, containsBlock := strings.Cut(source.Ref, "#b-")
	if !ok || !onIssue || slug == "" || blockID == "" || !containsBlock ||
		refDocument != "dispatch://"+issue+"/artifact/"+slug || blockref.ID(source.Ref) != blockID {
		return nil, nil
	}
	artifacts, err := list()
	if err != nil {
		return nil, &readFailure{what: "the documents of " + issue, err: err}
	}
	for _, artifact := range artifacts {
		artifactSlug := artifact.Slug
		if artifact.Primary {
			artifactSlug = "spec"
		}
		if artifactSlug != slug || !artifact.Document() || artifact.LatestVersion < 1 {
			continue
		}
		if !validUUID(artifact.ID) {
			return nil, &readFailure{what: "the documents of " + issue,
				err: dispatch.InvalidRead(dispatch.IssueArtifactsPath(issue), "the plan task's document has an invalid artifact ID")}
		}
		blocks, err := s.dispatch.VersionBlocks(ctx, artifact.ID, artifact.LatestVersion)
		if err != nil {
			return nil, &readFailure{what: versionNamed(issue, artifact.ID, artifact.LatestVersion), err: err,
				artifact: artifact.ID, version: artifact.LatestVersion}
		}
		for _, block := range blocks {
			if block.ID == blockID && block.Type == "plan_task" {
				var refs []string
				for _, ref := range strings.Fields(block.Attributes[servesAttribute]) {
					if approved[ref] {
						refs = append(refs, ref)
					}
				}
				return refs, nil
			}
		}
		return nil, nil
	}
	return nil, nil
}

func documentPart(artifact dispatch.Artifact) record.DesignStep {
	for _, step := range []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria} {
		if stepRecords(step, artifact.Primary, artifact.Role) {
			return step
		}
	}
	return ""
}

func documentNamed(issue string, artifact dispatch.Artifact) string {
	part := "document"
	if step := documentPart(artifact); step != "" {
		part = step.Document()
	}
	return fmt.Sprintf("%s's %s %s at version %d", issue, part, artifact.Slug, artifact.LatestVersion)
}

func chainNames(root dispatch.Issue, chain []dispatch.Issue) string {
	names := []string{root.Key}
	for _, above := range chain {
		names = append(names, above.Key)
	}
	if len(names) == 1 {
		return root.Key + " has no parent"
	}
	return strings.Join(names, " under ")
}

func labelNames(labels []string) string {
	if len(labels) == 0 {
		return "none"
	}
	return strings.Join(labels, ", ")
}

func actorNamed(actor dispatch.Actor) string {
	return cmp.Or(actor.Name(), "nobody Dispatch names")
}
