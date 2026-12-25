package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const exactEditOfferKind = "exact_edit"
const exactEditConsumerVersion = 1

const exactEditOfferDescription = "With kind exact_edit, supply at least one option with exact_edit.replacements. " +
	"Each replacement names a spec block_id, exact before text and replacement after text. " +
	"The standing approver receives the offer, with the affected requirements, checks and document snapshots. " +
	"The ask may anchor to its approved spec, but cannot be reworded or handed to another person. "

const exactEditAnswerDescription = "An exact-edit ask requires exact_edit_version: 1 and one selected label, with no free text. " +
	"Only the standing approver or their personal token with approve scope may answer. " +
	"An ordinary choice writes no document or review. Only explicit retraction can close the offer without an answer. "

const exactEditCloseDescription = "Closing an issue with an open exact-edit offer returns 409 EXACT_OFFER_OPEN. Answer or explicitly retract the offer before closing the issue. "

var (
	exactEditModeRefusal     = apicode.Refusal{Condition: apicode.ExactEditUnavailable, Code: apicode.AskKindFixed}
	exactEditSnapshotRefusal = apicode.Refusal{Condition: apicode.ExactEditPackageMoved, Code: apicode.ReviewVersionMoved}
	exactEditCloseRefusal    = apicode.Refusal{Condition: apicode.IssueHasExactEditOffer, Code: apicode.ExactOfferOpen}
)

func withExactAnswerReceipt(answers []model.AskAnswer, current *model.AskAnswer) []model.AskAnswer {
	if current != nil && current.ExactEdit != nil {
		for index := range answers {
			if answers[index].User == current.User && answers[index].At.Equal(current.At) {
				answers[index].ExactEdit = current.ExactEdit
				break
			}
		}
	}
	return answers
}

func exactEditOf(options []model.AskOption) *model.AskExactEdit {
	for _, option := range options {
		if option.ExactEdit != nil {
			return option.ExactEdit
		}
	}
	return nil
}

func exactConsumerRequired() error {
	return errorf(apicode.AskKindFixed, "review the exact edit and answer with exact_edit_version: 1 in a compatible client")
}

func (s *server) validateExactOffer(owner owner, input createAskInput, exact, multiple bool) error {
	hasExact := exactEditOf(input.Options) != nil
	if !exact && !hasExact {
		return nil
	}
	if !exact || !hasExact {
		return errorf(apicode.InvalidAsk, "use kind exact_edit with at least one exact-edit option")
	}
	if owner.IssueKey == nil || multiple {
		return errorf(apicode.InvalidAsk, "exact edits require a single-select ask on the issue itself")
	}
	if !s.deps.ExactEditOffers {
		return errorf(apicode.AskKindFixed, "new exact-edit offers are disabled")
	}
	var units int
	for _, option := range input.Options {
		offer := option.ExactEdit
		if offer == nil {
			continue
		}
		if len(offer.Replacements) == 0 {
			return errorf(apicode.InvalidAsk, "an exact edit must name at least one replacement")
		}
		if offer.Base != nil || offer.Result != nil || offer.Approver != "" || offer.ApprovalReviews != nil || offer.AffectedRequirements != nil || offer.AffectedChecks != nil {
			return errorf(apicode.InvalidAsk, "send only replacements in an exact-edit offer; Dispatch records the preview and its approval")
		}
		for _, replacement := range offer.Replacements {
			if replacement.BlockID == "" || replacement.Before == "" || replacement.Before == replacement.After {
				return errorf(apicode.InvalidAsk, "each replacement needs a block_id and nonempty before text that is different from after")
			}
			units += text.Units16(replacement.BlockID) + text.Units16(replacement.Before) + text.Units16(replacement.After)
		}
	}
	if units > contracts.DispatchEventBodyMax {
		return capExceededError("exact edits", units, contracts.DispatchEventBodyMax)
	}
	return nil
}

func queueExactAskPermit(ledger *docs.Ledger, operation, id string) error {
	return queueExec(ledger, `select public.dispatch_permit_exact_ask($1, $2)`, operation, id)
}

type exactPackage struct {
	spec, verification model.Artifact
	documents          [2]docs.ExactApprovedDocument
	approver           string
}

func (p exactPackage) snapshot() []model.AskExactDocument {
	return []model.AskExactDocument{p.documents[0].Snapshot, p.documents[1].Snapshot}
}

func (p exactPackage) reviews() []string {
	return []string{p.documents[0].Review.ID, p.documents[1].Review.ID}
}

func (s *server) exactPackage(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, issue, specID string) (exactPackage, error) {
	_, marked, err := graphstore.CurrentValue(ctx, tx, graphstore.KindIssue, issue, "requirements_as_nodes")
	if err != nil {
		return exactPackage{}, err
	}
	if marked {
		return exactPackage{}, errorf(apicode.AskKindFixed, "exact edits on this issue require the graph approval writer and reader; document approval cannot be used")
	}
	if specID == "" {
		return exactPackage{}, errorf(apicode.ReviewVersionMoved, "the issue has no approved specification")
	}
	spec, err := artifactMetadata(ctx, tx, specID)
	if err != nil {
		return exactPackage{}, err
	}
	verification, held, err := s.verificationDocument(ctx, tx, issue, "")
	if err != nil {
		return exactPackage{}, err
	}
	if !held {
		return exactPackage{}, errorf(apicode.ReviewVersionMoved, "the issue has no approved verification document")
	}
	p := exactPackage{spec: spec, verification: verification}
	for index, doc := range [2]model.Artifact{spec, verification} {
		if doc.IssueKey == nil || *doc.IssueKey != issue || doc.Kind != "doc" || doc.DeletedAt != nil || doc.Retired {
			return exactPackage{}, exactApprovalMoved()
		}
		current, err := ledger.ReadExactApprovedDocument(ctx, doc.ID)
		if errors.Is(err, docs.ErrExactApprovalMoved) {
			return exactPackage{}, exactApprovalMoved()
		}
		if err != nil {
			return exactPackage{}, err
		}
		open, err := docs.OpenApprovalAsk(ctx, tx, doc.ID)
		if err != nil {
			return exactPackage{}, err
		}
		if open != nil {
			return exactPackage{}, exactApprovalMoved()
		}
		login := model.CanonicalLogin(current.Review.Actor.ID)
		if current.Review.Actor.Kind != "user" || login == "" || (index != 0 && p.approver != login) {
			return exactPackage{}, errorf(apicode.ReviewVersionMoved, "the spec and verification must share one standing person approver")
		}
		p.documents[index] = current
		p.approver = login
	}
	return p, nil
}

func exactApprovalMoved() error {
	return errorf(apicode.ReviewVersionMoved, "%s", docs.ErrExactApprovalMoved)
}

func (s *server) prepareExactOffer(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, issue, specID string, options []model.AskOption) (string, error) {
	live, err := processes.Live(ctx, tx)
	if err != nil {
		return "", err
	}
	if len(live) == 0 || slices.ContainsFunc(live, func(process processes.Process) bool {
		return process.Commit != s.deps.BuildCommit
	}) {
		return "", errorf(apicode.AskKindFixed, "new exact-edit offers wait until every serving process runs the same build")
	}
	p, err := s.exactPackage(ctx, tx, ledger, issue, specID)
	if err != nil {
		return "", err
	}
	var previewUnits int
	for _, option := range options {
		offer := option.ExactEdit
		if offer == nil {
			continue
		}
		after, requirements, checks, err := p.preview(offer.Replacements)
		if err != nil {
			return "", err
		}
		offer.Base, offer.Result = p.snapshot(), p.snapshot()
		offer.Result[0] = docs.ExactDocumentSnapshot(specID, offer.Base[0].Version+1, after)
		offer.Approver, offer.ApprovalReviews = p.approver, p.reviews()
		offer.AffectedRequirements, offer.AffectedChecks = requirements, checks
		for _, blocks := range [][]model.AskExactBlock{requirements, checks} {
			for _, block := range blocks {
				previewUnits += text.Units16(block.Text)
			}
		}
		if previewUnits > contracts.DispatchEventBodyMax {
			return "", capExceededError("exact-edit previews", previewUnits, contracts.DispatchEventBodyMax)
		}
	}
	return p.approver, nil
}

func (s *server) answerExactOffer(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask, actor model.Actor, input answerAskInput) (*model.AskExactDecision, []*model.Event, error) {
	if *input.ExactEditVersion != exactEditConsumerVersion {
		return nil, nil, exactConsumerRequired()
	}
	if ask.State != "open" {
		return nil, nil, errorf(apicode.AskClosed, "an exact-edit answer cannot be changed")
	}
	if len(input.Selected) != 1 || (input.Text != nil && *input.Text != "") {
		return nil, nil, errorf(apicode.InvalidAnswer, "choose exactly one offered option without free text")
	}
	selected := slices.IndexFunc(ask.Options, func(option model.AskOption) bool { return option.Label == input.Selected[0] })
	if selected < 0 {
		return nil, nil, errorf(apicode.InvalidAnswer, "choose exactly one offered option without free text")
	}
	if !actor.Act.Holds(model.ScopeApprove) {
		return nil, nil, missingScopeError(model.ScopeApprove, "an exact-edit choice requires the approve scope")
	}
	held := exactEditOf(ask.Options)
	if !actor.Proven || actor.Kind != "user" || actor.ID != held.Approver || (actor.Act != nil && actor.Act.TokenID == "") {
		return nil, nil, errorf(apicode.NotAnswerer, "only the standing approver or their personal token with approve scope may answer this exact-edit ask")
	}
	if ask.IssueKey == nil || ask.BlockID != nil {
		return nil, nil, exactApprovalMoved()
	}
	var specID *string
	if err := tx.QueryRow(ctx, `select `+refs.IssueSpec(`$1::text`), *ask.IssueKey).Scan(&specID); err != nil {
		return nil, nil, err
	}
	p, err := s.exactPackage(ctx, tx, ledger, *ask.IssueKey, deref(specID))
	if err != nil {
		return nil, nil, err
	}
	if !slices.Equal(held.Base, p.snapshot()) || !slices.Equal(held.ApprovalReviews, p.reviews()) || p.approver != held.Approver {
		return nil, nil, exactApprovalMoved()
	}
	if actor.Act != nil {
		if err := lockExactAnswerToken(ctx, tx, actor, p.spec.Project); err != nil {
			return nil, nil, err
		}
	}
	option := ask.Options[selected]
	decision := &model.AskExactDecision{
		Option: option.Label, Base: held.Base, Result: held.Base,
		Approver: held.Approver, ApprovalReviews: held.ApprovalReviews,
		Reason: "Selected " + strconv.Quote(option.Label) + " from the approved specification and verification.",
	}
	if err := queueExactAskPermit(ledger, "answer", ask.ID); err != nil {
		return nil, nil, err
	}
	if option.ExactEdit == nil {
		return decision, nil, nil
	}
	offer := option.ExactEdit
	after, requirements, checks, err := p.preview(offer.Replacements)
	if err != nil {
		return nil, nil, err
	}
	result := p.snapshot()
	result[0] = docs.ExactDocumentSnapshot(p.spec.ID, result[0].Version+1, after)
	if !slices.Equal(offer.Base, held.Base) || !slices.Equal(offer.ApprovalReviews, held.ApprovalReviews) || offer.Approver != held.Approver || !slices.Equal(offer.Result, result) || !slices.Equal(offer.AffectedRequirements, requirements) || !slices.Equal(offer.AffectedChecks, checks) {
		return nil, nil, exactApprovalMoved()
	}
	decision.Result = result
	written, err := s.writeExactAnswer(ctx, tx, ledger, ask.ID, ask.Anchor, actor, p, result, after, decision.Reason)
	return decision, written, err
}

func lockExactAnswerToken(ctx context.Context, tx pgx.Tx, actor model.Actor, project string) error {
	var scopes, projects []string
	var revoked, expired bool
	var owner string
	var expiresAt time.Time
	batch := &pgx.Batch{}
	restore := store.QueueLiftDefaultStatementTimeout(batch)
	batch.Queue(`
		with token as materialized (
			select owner, scopes, projects, revoked_at, expires_at
			from agent_tokens where id = $1
			for share
		)
		select owner, scopes, projects, revoked_at is not null, expires_at, expires_at <= clock_timestamp()
		from token`, actor.Act.TokenID).QueryRow(func(row pgx.Row) error {
		return row.Scan(&owner, &scopes, &projects, &revoked, &expiresAt, &expired)
	})
	restore()
	err := tx.SendBatch(ctx, batch).Close()
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return errorf(apicode.NotAnswerer, "the personal token does not belong to the standing approver")
	case err != nil:
		return fmt.Errorf("read the exact answer's personal token: %w", err)
	case model.CanonicalLogin(owner) != model.CanonicalLogin(actor.ID):
		return errorf(apicode.NotAnswerer, "the personal token does not belong to the standing approver")
	case revoked:
		return errorf(apicode.TokenRevoked, "agent token has been revoked")
	case expired:
		return errorf(apicode.TokenExpired, "agent token expired at %s; its owner mints a new one in Settings", expiresAt.Format(time.RFC3339Nano))
	}
	for _, scope := range [...]string{model.ScopePerson, model.ScopeApprove} {
		if !slices.Contains(scopes, scope) {
			return missingScopeError(scope, "the personal token must still hold the "+scope+" scope to answer an exact-edit ask")
		}
	}
	actor.Credential = &model.Credential{Projects: projects}
	viewer, err := access.Resolve(ctx, tx, actor)
	if err != nil {
		return err
	}
	if !viewerReads(viewer, project) {
		return errorf(apicode.ProjectScope, "the personal token no longer covers this ask's project")
	}
	actor.Act.Scopes = scopes
	return nil
}

func (s *server) writeExactAnswer(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, askID string, anchor *model.Anchor, actor model.Actor, p exactPackage, result []model.AskExactDocument, after, reason string) ([]*model.Event, error) {
	written, err := ledger.WriteExactDocument(ctx, p.documents[0], result[0], after, actor, askID, anchor)
	if errors.Is(err, docs.ErrExactApprovalMoved) {
		return nil, exactApprovalMoved()
	}
	if err != nil {
		return nil, err
	}
	lead := model.AskApprovalDocument{ArtifactID: p.spec.ID, Name: p.spec.Name, Version: written.Version.Number}
	verification := model.AskApprovalDocument{ArtifactID: p.verification.ID, Name: p.verification.Name, Version: result[1].Version}
	if _, err := s.deps.SpecForm.approvalDocuments(ctx, tx, &model.AskApproval{Documents: []model.AskApprovalDocument{lead, verification}}, lead, "approved"); err != nil {
		return nil, err
	}
	versionEvent, err := s.commitArtifactVersionEvent(ledger, ownerForArtifact(p.spec), actor, p.spec.ID, p.spec.Name, written, nil)
	if err != nil {
		return nil, err
	}
	reviewEvent := new(model.Event)
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		return ledger.QueueReview(b, s.deps.Events, p.spec, written.Version.Number, "approved", docs.ReviewKindPerson, actor, &reason, &askID, func(_ model.ArtifactReview, event model.Event) {
			*reviewEvent = event
		})
	}); err != nil {
		return nil, err
	}
	return []*model.Event{versionEvent, reviewEvent}, nil
}

type exactSpan struct {
	from, to int
	with     string
}

func (p exactPackage) preview(replacements []model.AskExactReplacement) (string, []model.AskExactBlock, []model.AskExactBlock, error) {
	spec := p.documents[0]
	spans := make([]exactSpan, 0, len(replacements))
	for _, replacement := range replacements {
		matches := 0
		for _, block := range spec.Blocks {
			if block.ID != replacement.BlockID || block.From < 0 || block.From >= block.To || block.To > len(spec.Markdown) {
				continue
			}
			if pmdoc.TypeWaitsOnPerson(block.Type) {
				return "", nil, nil, errorf(apicode.InvalidAsk, "an exact edit cannot replace an ask")
			}
			body := spec.Markdown[block.From:block.To]
			relative := strings.Index(body, replacement.Before)
			if relative < 0 || strings.Contains(body[relative+1:], replacement.Before) {
				break
			}
			from := block.From + relative
			spans = append(spans, exactSpan{from, from + len(replacement.Before), replacement.After})
			matches++
		}
		if matches != 1 {
			return "", nil, nil, errorf(apicode.InvalidAsk, "the before text must occur exactly once in spec block %q", replacement.BlockID)
		}
	}
	slices.SortFunc(spans, func(a, b exactSpan) int { return a.from - b.from })
	var result strings.Builder
	cursor := 0
	for _, span := range spans {
		if span.from < cursor {
			return "", nil, nil, errorf(apicode.InvalidAsk, "exact replacements must not overlap")
		}
		result.WriteString(spec.Markdown[cursor:span.from])
		result.WriteString(span.with)
		cursor = span.to
	}
	result.WriteString(spec.Markdown[cursor:])
	after := result.String()
	if after == spec.Markdown {
		return "", nil, nil, errorf(apicode.InvalidAsk, "an exact-edit option must change the specification")
	}
	if err := docs.CheckExactRendering(spec.Markdown, after); err != nil {
		return "", nil, nil, errorf(apicode.InvalidAsk, "invalid exact replacement: %s", err)
	}
	requirements := make([]model.AskExactBlock, 0)
	changed := func(block model.ArtifactBlock) bool {
		return slices.ContainsFunc(spans, func(span exactSpan) bool { return span.from < block.To && block.From < span.to })
	}
	seenSpecBlocks := make(map[string]bool)
	wanted := make(map[string]bool)
	for _, block := range spec.Blocks {
		first := !seenSpecBlocks[block.ID]
		seenSpecBlocks[block.ID] = true
		if (block.Type == "requirement" || block.Type == "criterion") && changed(block) {
			requirements = append(requirements, exactAffectedBlock(spec, block))
			if first && block.Type == "requirement" {
				wanted[p.spec.RefKey+"#"+block.ID] = true
			}
		}
	}
	checks, err := p.affectedChecks(wanted, changed)
	if err != nil {
		return "", nil, nil, err
	}
	return after, requirements, checks, nil
}

func (p exactPackage) affectedChecks(wanted map[string]bool, changed func(model.ArtifactBlock) bool) ([]model.AskExactBlock, error) {
	var checks []model.AskExactBlock
	shown := make(map[[2]string]bool)
	for index, doc := range p.documents {
		linked := make(map[string]bool)
		if len(wanted) != 0 && len(doc.Blocks) != 0 {
			tree, err := pmdoc.ParseRendering(doc.Markdown)
			if err != nil {
				return nil, fmt.Errorf("read the checks in approved document %s: %w", doc.Snapshot.ArtifactID, err)
			}
			for _, pointer := range pmdoc.BlockPointers(tree) {
				if pointer.BlockType == "check" && pointer.Attribute == "serves" &&
					pointer.Block != "" && len(pointer.Block) <= text.MaxBlockIDBytes && wanted[text.TargetID(pointer.Target)] {
					linked[pointer.Block] = true
				}
			}
		}
		for _, block := range doc.Blocks {
			serves := linked[block.ID]
			delete(linked, block.ID)
			key := [2]string{doc.Snapshot.ArtifactID, block.ID}
			if block.Type == "check" && !shown[key] && (serves || (index == 0 && changed(block))) {
				checks = append(checks, exactAffectedBlock(doc, block))
				shown[key] = true
			}
		}
	}
	return checks, nil
}

func exactAffectedBlock(doc docs.ExactApprovedDocument, block model.ArtifactBlock) model.AskExactBlock {
	return model.AskExactBlock{ArtifactID: doc.Snapshot.ArtifactID, BlockID: block.ID, Text: doc.Markdown[block.From:block.To]}
}
