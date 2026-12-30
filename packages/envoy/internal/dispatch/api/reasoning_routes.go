package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"

	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	codeLensKindRequired          = "LENS_KIND_REQUIRED"
	codeLensInput                 = "LENS_INPUT"
	codeFindingInput              = "FINDING_INPUT"
	codeRiskInput                 = "RISK_INPUT"
	codeConstraintInput           = "CONSTRAINT_INPUT"
	codePointerInput              = "POINTER_INPUT"
	codeInvalidPointer            = "INVALID_POINTER"
	codeVisibilityWiderThanParent = "VISIBILITY_WIDER_THAN_PARENT"
)

func writtenAuthor(node graphstore.Node) *core.ReasoningAuthor {
	kind, id, ok := graphstore.AuthorOf(node.MadeBy)
	if !ok || !graphstore.AddressFits(id) {
		return nil
	}
	return &core.ReasoningAuthor{Kind: kind, ID: id}
}

func findEndUnderIssue(ctx context.Context, q store.Queryer, who model.Actor, key, address string) (model.GraphNode, core.StoredEnd, error) {
	node, err := FindNodeUnderIssue(ctx, q, who, key, address)
	if err != nil {
		return model.GraphNode{}, core.StoredEnd{}, err
	}
	return node, core.FarEndOf(node, address), nil
}

type lensInvocationInput struct {
	Actor       *model.Actor `json:"actor"`
	On          string       `json:"on" required:"true"`
	Kind        string       `json:"kind" required:"true"`
	Verdict     *string      `json:"verdict,omitempty"`
	Findings    []string     `json:"findings,omitempty"`
	TriggeredBy *string      `json:"triggered_by,omitempty"`
	Visibility  string       `json:"visibility" enum:"project,author"`
}

type lensFinding struct {
	Address    string                   `json:"address"`
	ID         string                   `json:"id"`
	BlockID    string                   `json:"block_id"`
	Lens       string                   `json:"lens"`
	Text       string                   `json:"text"`
	TextTree   displaymodel.DisplayTree `json:"text_tree,omitempty"`
	Author     *core.ReasoningAuthor    `json:"author"`
	CreatedAt  time.Time                `json:"created_at"`
	State      string                   `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility string                   `json:"visibility" enum:"project,author"`
}

func (finding *lensFinding) texts(visit core.TextVisit) {
	core.VisitTreeText(visit, &finding.TextTree, finding.Text)
}

func (finding *lensFinding) shape(reader *core.DisplayTreeReader) {
	finding.texts(reader.Text)
}

type lensInvoked struct {
	Address     string                   `json:"address"`
	ID          string                   `json:"id"`
	Kind        string                   `json:"kind"`
	On          string                   `json:"on"`
	Verdict     *string                  `json:"verdict"`
	VerdictTree displaymodel.DisplayTree `json:"verdict_tree,omitempty"`
	TriggeredBy *string                  `json:"triggered_by"`
	Author      *core.ReasoningAuthor    `json:"author"`
	CreatedAt   time.Time                `json:"created_at"`
	State       string                   `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility  string                   `json:"visibility" enum:"project,author"`
	Findings    []lensFinding            `json:"findings"`
}

func (lens *lensInvoked) texts(visit core.TextVisit) {
	core.VisitTreeTextOf(visit, &lens.VerdictTree, lens.Verdict)
	for index := range lens.Findings {
		lens.Findings[index].texts(visit)
	}
}

func (lens *lensInvoked) shape(reader *core.DisplayTreeReader) {
	lens.texts(reader.Text)
}

func newFinding(lens, visibility, text string) core.ReasoningNode {
	id := graphstore.FindingID(lens, uuid.NewString())
	return core.ReasoningNode{
		Kind: refs.BlockNodeKind, Id: id, Visibility: visibility,
		ParentKind: graphstore.KindLens, ParentID: lens,
		Tuples: []graphstore.Tuple{{
			FromKind: refs.BlockNodeKind, FromID: id, Kind: graphstore.AttributeText,
			ToKind: graphstore.KindValue, ToID: text,
		}},
	}
}

func findingWritten(node graphstore.Node, text string) lensFinding {
	lens, blockID, _ := graphstore.ParseFindingID(node.ID)
	return lensFinding{
		Address: refs.StoreRef(graphstore.KindLensBlock, node.ID), ID: node.ID, BlockID: blockID,
		Lens: core.LensAddress(lens), Text: text, Author: writtenAuthor(node),
		CreatedAt: node.MadeAt, State: node.State, Visibility: node.Visibility,
	}
}

func (s *server) invokeLens(w http.ResponseWriter, r *http.Request) {
	var input lensInvocationInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.invokeLensFrom(w, r, input)
}

func (s *server) invokeLensFrom(w http.ResponseWriter, r *http.Request, input lensInvocationInput) {
	caller, ok := s.ReasoningCallerOf(w, r, input.Actor)
	if !ok {
		return
	}
	if input.Verdict != nil {
		verdict := lineending.ToLF(*input.Verdict)
		input.Verdict = &verdict
	}
	for index, text := range input.Findings {
		input.Findings[index] = lineending.ToLF(text)
	}
	if err := lensInvocationRefusal(input.Kind, input.On, input.Findings, core.RequestAPIVersion(r)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.Proving); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx, key, reader := r.Context(), r.PathValue("key"), caller.Reader
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	at, err := core.TransactionNow(ctx, tx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	invocation, err := readLensInvocation(ctx, tx, reader, key, input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	written, err := core.WriteReasoningNodes(ctx, tx, core.ReasoningWrite{
		ReasoningCaller: caller, Issue: key, At: at, Nodes: invocation.nodes, FarEnds: invocation.farEnds,
	})
	if err != nil {
		refusal, _ := core.RefusalNamed(err, core.NamedEnd{StoredEnd: core.StoredEnd{Kind: graphstore.KindLens, Id: invocation.id}, Address: invocation.address}, invocation.triggerNamed)
		s.WriteHandlerError(w, r, refusal)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	invoked := written[0]
	answer := lensInvoked{
		Address: invocation.address, ID: invocation.id, Kind: invocation.kindID, On: cmp.Or(invocation.on.Ref, input.On),
		Verdict: invocation.verdict, TriggeredBy: invocation.triggeredBy, Author: writtenAuthor(invoked),
		CreatedAt: invoked.MadeAt, State: invoked.State, Visibility: invoked.Visibility,
		Findings: make([]lensFinding, 0, len(input.Findings)),
	}
	for index, text := range input.Findings {
		answer.Findings = append(answer.Findings, findingWritten(written[index+1], text))
	}
	core.ShapeBuilt(core.WantsDisplayTrees(r), answer.shape)
	s.StoreDisplayTrees(ctx, invocation.id, core.WalkedTexts(answer.texts)...)
	core.WriteJSON(w, http.StatusCreated, answer)
}

func lensInvocationRefusal(kind, on string, findings []string, version core.ApiVersion) error {
	if core.BlankText(kind) {
		return core.InputErrorf("kind", apicode.LensKindRequired,
			"a lens carries exactly one kind: name the id of a lens_kind node in kind; %s", core.LensCatalogueRead(version))
	}
	if core.BlankText(on) {
		return core.InputErrorf("on", apicode.LensInput,
			"on is required: the dispatch:// address of the node under the issue the lens is invoked on")
	}
	for index, text := range findings {
		if core.BlankText(text) {
			return core.Errorf(apicode.LensInput, "finding %d holds no text", index+1)
		}
	}
	return nil
}

type lensInvocation struct {
	on           model.GraphNode
	kindID       string
	id, address  string
	visibility   string
	verdict      *string
	triggeredBy  *string
	triggerNamed core.NamedEnd
	nodes        []core.ReasoningNode
	farEnds      []core.NamedEnd
}

func readLensInvocation(ctx context.Context, q store.Queryer, reader model.Actor, key string, input lensInvocationInput) (lensInvocation, error) {
	on, onEnd, err := findWrittenNode(ctx, q, reader, key, input.On)
	if err != nil {
		return lensInvocation{}, err
	}
	kind, err := core.LensKindNamed(ctx, q, reader, input.Kind)
	if err != nil {
		return lensInvocation{}, err
	}
	id := uuid.NewString()
	invocation := lensInvocation{on: on, kindID: kind.ID, id: id, address: core.LensAddress(id), visibility: cmp.Or(input.Visibility, on.Visibility)}
	if input.Verdict != nil && !core.BlankText(*input.Verdict) {
		invocation.verdict = input.Verdict
	}
	lens := core.NewLens(id, kind.ID, onEnd, invocation.visibility, invocation.verdict)
	if input.TriggeredBy != nil {
		trigger, triggerEnd, err := findEndUnderIssue(ctx, q, reader, key, *input.TriggeredBy)
		if err != nil {
			return lensInvocation{}, err
		}
		lens.Tuples = append(lens.Tuples, graphstore.Tuple{
			FromKind: graphstore.KindLens, FromID: id, Kind: graphstore.TupleTriggeredBy,
			ToKind: triggerEnd.Kind, ToID: triggerEnd.Id,
		})
		invocation.triggeredBy = &trigger.Ref
		invocation.triggerNamed = core.NamedEnd{StoredEnd: triggerEnd, Address: trigger.Ref}
		// The write reads the trigger again under the issue's owner lock (refuseGoneFarEnds).
		invocation.farEnds = []core.NamedEnd{{StoredEnd: triggerEnd, Address: *input.TriggeredBy}}
	}
	invocation.nodes = []core.ReasoningNode{lens}
	for _, text := range input.Findings {
		invocation.nodes = append(invocation.nodes, newFinding(id, invocation.visibility, text))
	}
	return invocation, nil
}

type lensFindingInput struct {
	Actor      *model.Actor `json:"actor"`
	Text       string       `json:"text" required:"true"`
	Visibility string       `json:"visibility" enum:"project,author"`
}

func (s *server) addLensFinding(w http.ResponseWriter, r *http.Request) {
	var input lensFindingInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	caller, ok := s.ReasoningCallerOf(w, r, input.Actor)
	if !ok {
		return
	}
	input.Text = lineending.ToLF(input.Text)
	if core.BlankText(input.Text) {
		core.WriteError(w, r, apicode.FindingInput, "text is required: the finding's text")
		return
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.Proving); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	at, err := core.TransactionNow(ctx, tx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	lens, _, err := findWrittenNode(ctx, tx, caller.Reader, key, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if lens.Kind != graphstore.KindLens {
		core.WriteError(w, r, apicode.InvalidPointer, fmt.Sprintf(
			"a finding stands under a lens, and %s is %s", cmp.Or(lens.Ref, r.PathValue("id")), graphstore.WithArticle(lens.Kind)))
		return
	}
	visibility := cmp.Or(input.Visibility, lens.Visibility)
	written, err := core.WriteReasoningNodes(ctx, tx, core.ReasoningWrite{
		ReasoningCaller: caller, Issue: key, At: at,
		Nodes: []core.ReasoningNode{newFinding(lens.ID, visibility, input.Text)},
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := findingWritten(written[0], input.Text)
	core.ShapeBuilt(core.WantsDisplayTrees(r), answer.shape)
	s.StoreDisplayTrees(ctx, answer.ID, core.WalkedTexts(answer.texts)...)
	core.WriteJSON(w, http.StatusCreated, answer)
}

type riskInput struct {
	Actor        *model.Actor `json:"actor"`
	Lens         string       `json:"lens" required:"true"`
	Heading      string       `json:"heading" required:"true"`
	EarlyWarning string       `json:"early_warning" required:"true"`
	Prevention   string       `json:"prevention" required:"true"`
	PreventedBy  *string      `json:"prevented_by,omitempty"`
	Visibility   string       `json:"visibility" enum:"project,author"`
}

type riskWritten struct {
	Address        string `json:"address"`
	ID             string `json:"id"`
	Lens           string `json:"lens"`
	core.RiskTexts `dispatch:"private"`
	PreventedBy    []string              `json:"prevented_by"`
	Author         *core.ReasoningAuthor `json:"author"`
	CreatedAt      time.Time             `json:"created_at"`
	State          string                `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility     string                `json:"visibility" enum:"project,author"`
}

func (s *server) writeRisk(w http.ResponseWriter, r *http.Request) {
	var input riskInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	caller, ok := s.ReasoningCallerOf(w, r, input.Actor)
	if !ok {
		return
	}
	input.Heading = lineending.ToLF(input.Heading)
	input.EarlyWarning = lineending.ToLF(input.EarlyWarning)
	input.Prevention = lineending.ToLF(input.Prevention)
	for _, required := range []struct{ name, value string }{
		{"lens", input.Lens}, {"heading", input.Heading},
		{"early_warning", input.EarlyWarning}, {"prevention", input.Prevention},
	} {
		if core.BlankText(required.value) {
			core.WriteError(w, r, apicode.RiskInput, required.name+" is required: a risk names the pre-mortem lens it stands under (lens), the failure (heading), the sign it is seen coming by (early_warning) and what keeps it from happening (prevention)")
			return
		}
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.Proving); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	var ends []string
	if input.PreventedBy != nil {
		ends = []string{*input.PreventedBy}
	}
	answer, err := core.ResolveThenLock(ctx,
		func(ctx context.Context) (map[string]bool, error) {
			return s.preparePreventedByEnds(ctx, caller.Reader, key, input.Lens, ends)
		},
		func(ctx context.Context, admitted map[string]bool) (riskWritten, error) {
			return s.applyRisk(ctx, caller, key, input, admitted)
		},
		preventedByRecipientChanged(),
	)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.ShapeBuilt(core.WantsDisplayTrees(r), answer.Shape)
	s.StoreDisplayTrees(ctx, answer.ID, core.WalkedTexts(answer.Texts)...)
	core.WriteJSON(w, http.StatusCreated, answer)
}

func (s *server) applyRisk(ctx context.Context, caller core.ReasoningCaller, key string, input riskInput, admitted map[string]bool) (riskWritten, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return riskWritten{}, err
	}
	defer tx.Rollback(ctx)
	if input.PreventedBy != nil {
		if err := core.LockReasoningOwners(ctx, tx, key, []string{*input.PreventedBy}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				err = core.NodeNotFound(key, input.Lens)
			}
			return riskWritten{}, err
		}
	}
	at, err := core.TransactionNow(ctx, tx)
	if err != nil {
		return riskWritten{}, err
	}
	lens, lensEnd, err := findWrittenNode(ctx, tx, caller.Reader, key, input.Lens)
	if err != nil {
		return riskWritten{}, err
	}
	id := uuid.NewString()
	preventedBy := []string{}
	var check model.GraphNode
	var checkEnd core.StoredEnd
	var checks []core.StoredEnd
	if input.PreventedBy != nil {
		check, checkEnd, err = pointerEndWithAdmission(ctx, tx, caller.Reader, key, graphstore.TuplePreventedBy, *input.PreventedBy, admitted)
		if err != nil {
			return riskWritten{}, err
		}
		checks = []core.StoredEnd{checkEnd}
		preventedBy = append(preventedBy, check.Ref)
	}
	risk := core.NewRisk(id, lensEnd, cmp.Or(input.Visibility, lens.Visibility), input.Heading, input.EarlyWarning, input.Prevention, checks...)
	written, err := core.WriteReasoningNodes(ctx, tx, core.ReasoningWrite{
		ReasoningCaller: caller, Issue: key, At: at, Nodes: []core.ReasoningNode{risk},
	})
	if err != nil {
		refusal, _ := core.RefusalNamed(err, core.NamedEnd{StoredEnd: checkEnd, Address: check.Ref})
		return riskWritten{}, refusal
	}
	if err := tx.Commit(ctx); err != nil {
		return riskWritten{}, err
	}
	node := written[0]
	return riskWritten{
		Address: refs.StoreRef(graphstore.KindRisk, id), ID: id, Lens: cmp.Or(lens.Ref, input.Lens),
		RiskTexts:   core.RiskTexts{Heading: input.Heading, EarlyWarning: input.EarlyWarning, Prevention: input.Prevention},
		PreventedBy: preventedBy, Author: writtenAuthor(node),
		CreatedAt: node.MadeAt, State: node.State, Visibility: node.Visibility,
	}, nil
}
