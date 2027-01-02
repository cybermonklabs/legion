package issues

import (
	"cmp"
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func writtenAuthor(node graphstore.Node) *graphkit.ReasoningAuthor {
	kind, id, ok := graphstore.AuthorOf(node.MadeBy)
	if !ok || !graphstore.AddressFits(id) {
		return nil
	}
	return &graphkit.ReasoningAuthor{Kind: kind, ID: id}
}

func findEndUnderIssue(ctx context.Context, q store.Queryer, who model.Actor, key, address string) (model.GraphNode, graphkit.StoredEnd, error) {
	node, err := FindNodeUnderIssue(ctx, q, who, key, address)
	if err != nil {
		return model.GraphNode{}, graphkit.StoredEnd{}, err
	}
	return node, graphkit.FarEndOf(node, address), nil
}

type LensInvocationInput struct {
	Actor       *model.Actor `json:"actor"`
	On          string       `json:"on" required:"true"`
	Kind        string       `json:"kind" required:"true"`
	Verdict     *string      `json:"verdict,omitempty"`
	Findings    []string     `json:"findings,omitempty"`
	TriggeredBy *string      `json:"triggered_by,omitempty"`
	Visibility  string       `json:"visibility" enum:"project,author"`
}

type lensFinding struct {
	Address    string                    `json:"address"`
	ID         string                    `json:"id"`
	BlockID    string                    `json:"block_id"`
	Lens       string                    `json:"lens"`
	Text       string                    `json:"text"`
	TextTree   displaymodel.DisplayTree  `json:"text_tree,omitempty"`
	Author     *graphkit.ReasoningAuthor `json:"author"`
	CreatedAt  time.Time                 `json:"created_at"`
	State      string                    `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility string                    `json:"visibility" enum:"project,author"`
}

func (finding *lensFinding) texts(visit graphkit.TextVisit) {
	graphkit.VisitTreeText(visit, &finding.TextTree, finding.Text)
}

func (finding *lensFinding) shape(reader *texttrees.Reader) {
	finding.texts(reader.Text)
}

func (finding *lensFinding) nodes() (live, gone []string) {
	return []string{finding.Address, finding.Lens}, nil
}

var withholdsStoredFinding = graphkit.WithholdsStoredGraphNodes((*lensFinding).nodes)

type lensInvoked struct {
	Address     string                    `json:"address"`
	ID          string                    `json:"id"`
	Kind        string                    `json:"kind"`
	On          string                    `json:"on"`
	Verdict     *string                   `json:"verdict"`
	VerdictTree displaymodel.DisplayTree  `json:"verdict_tree,omitempty"`
	TriggeredBy *string                   `json:"triggered_by"`
	Author      *graphkit.ReasoningAuthor `json:"author"`
	CreatedAt   time.Time                 `json:"created_at"`
	State       string                    `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility  string                    `json:"visibility" enum:"project,author"`
	Findings    []lensFinding             `json:"findings"`
}

func (lens *lensInvoked) texts(visit graphkit.TextVisit) {
	graphkit.VisitTreeTextOf(visit, &lens.VerdictTree, lens.Verdict)
	for index := range lens.Findings {
		lens.Findings[index].texts(visit)
	}
}

func (lens *lensInvoked) shape(reader *texttrees.Reader) {
	lens.texts(reader.Text)
}

func (lens *lensInvoked) nodes() (live, gone []string) {
	nodes := make([]string, 0, 4+2*len(lens.Findings))
	nodes = append(nodes, lens.Address, lens.On, refs.StoreRef(graphstore.KindLensKind, lens.Kind))
	if lens.TriggeredBy != nil {
		nodes = append(nodes, *lens.TriggeredBy)
	}
	for index := range lens.Findings {
		nodes = append(nodes, lens.Findings[index].Address, lens.Findings[index].Lens)
	}
	return nodes, nil
}

var withholdsStoredLensInvocation = graphkit.WithholdsStoredGraphNodes((*lensInvoked).nodes)

func newFinding(lens, visibility, text string) issuekit.ReasoningNode {
	id := graphstore.FindingID(lens, uuid.NewString())
	return issuekit.ReasoningNode{
		Type: graphstore.TypeBlock, Id: id, Visibility: visibility,
		ParentKind: graphstore.KindLens, ParentID: lens,
		Tuples: []graphstore.Tuple{{
			FromKind: refs.BlockNodeKind, FromID: id, Attribute: graphstore.AttributeText,
			ToKind: graphstore.KindValue, ToID: text,
		}},
	}
}

func findingWritten(node graphstore.Node, text string) lensFinding {
	lens, blockID, _ := graphstore.ParseFindingID(node.ID)
	return lensFinding{
		Address: refs.StoreRef(graphstore.KindLensBlock, node.ID), ID: node.ID, BlockID: blockID,
		Lens: graphkit.LensAddress(lens), Text: text, Author: writtenAuthor(node),
		CreatedAt: node.MadeAt, State: node.State, Visibility: node.Visibility,
	}
}

func (s *Server) invokeLensV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	input := core.V2Body[LensInvocationInput](r)
	caller, ok := issuekit.Of(s.Server).ReasoningCallerOf(w, r, input.Actor)
	if !ok {
		return
	}
	answer, err := s.storeLens(r.Context(), caller, key, input, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusCreated, answer)
}

func (s *Server) storeLens(
	ctx context.Context, caller issuekit.ReasoningCaller, key string, input LensInvocationInput, trees bool,
) (lensInvoked, error) {
	if input.Verdict != nil {
		verdict := lineending.ToLF(*input.Verdict)
		input.Verdict = &verdict
	}
	for index, text := range input.Findings {
		input.Findings[index] = lineending.ToLF(text)
	}
	if err := LensInvocationRefusal(input.Kind, input.On, input.Findings); err != nil {
		return lensInvoked{}, err
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.Proving); err != nil {
		return lensInvoked{}, err
	}
	reader := caller.Reader
	pool, err := s.ReadyPool()
	if err != nil {
		return lensInvoked{}, err
	}
	invocation, err := ReadLensInvocation(ctx, pool, reader, key, input)
	if err != nil {
		return lensInvoked{}, err
	}
	tx, err := issuekit.Of(s.Server).BeginReasoningWrite(ctx, key)
	if err != nil {
		return lensInvoked{}, err
	}
	defer tx.Rollback(ctx)
	at, err := issuekit.TransactionNow(ctx, tx)
	if err != nil {
		return lensInvoked{}, err
	}
	written, err := issuekit.WriteReasoningNodes(ctx, tx, issuekit.ReasoningWrite{
		ReasoningCaller: caller, Issue: key, At: at, Nodes: invocation.Nodes, FarEnds: invocation.FarEnds,
	})
	if err != nil {
		refusal, _ := issuekit.RefusalNamed(err, issuekit.NamedEnd{StoredEnd: graphkit.StoredEnd{Kind: graphstore.KindLens, Id: invocation.id}, Address: invocation.address}, invocation.triggerNamed)
		return lensInvoked{}, refusal
	}
	if err := tx.Commit(ctx); err != nil {
		return lensInvoked{}, err
	}
	invoked := written[0]
	answer := lensInvoked{
		Address: invocation.address, ID: invocation.id, Kind: invocation.kindID, On: cmp.Or(invocation.On.Ref, input.On),
		Verdict: invocation.verdict, TriggeredBy: invocation.triggeredBy, Author: writtenAuthor(invoked),
		CreatedAt: invoked.MadeAt, State: invoked.State, Visibility: invoked.Visibility,
		Findings: make([]lensFinding, 0, len(input.Findings)),
	}
	for index, text := range input.Findings {
		answer.Findings = append(answer.Findings, findingWritten(written[index+1], text))
	}
	texttrees.ShapeBuilt(trees, answer.shape)
	graphkit.Of(s.Server).StoreDisplayTrees(ctx, invocation.id, graphkit.WalkedTexts(answer.texts)...)
	return answer, nil
}

func LensInvocationRefusal(kind, on string, findings []string) error {
	if issuekit.BlankText(kind) {
		return core.InputErrorf("kind", apicode.LensKindRequired,
			"a lens carries exactly one kind: name the id of a lens_kind node in kind; %s", issuekit.LensCatalogueRead)
	}
	if issuekit.BlankText(on) {
		return core.InputErrorf("on", apicode.LensInput,
			"on is required: the dispatch:// address of the node under the issue the lens is invoked on")
	}
	for index, text := range findings {
		if issuekit.BlankText(text) {
			return core.Errorf(apicode.LensInput, "finding %d holds no text", index+1)
		}
	}
	return nil
}

type lensInvocation struct {
	On           model.GraphNode `json:"-" dispatch:"private"`
	kindID       string
	id, address  string
	Visibility   string `json:"-" dispatch:"private"`
	verdict      *string
	triggeredBy  *string
	triggerNamed issuekit.NamedEnd
	Nodes        []issuekit.ReasoningNode `json:"-" dispatch:"private"`
	FarEnds      []issuekit.NamedEnd      `json:"-" dispatch:"private"`
}

func ReadLensInvocation(ctx context.Context, q store.Queryer, reader model.Actor, key string, input LensInvocationInput) (lensInvocation, error) {
	on, onEnd, err := findWrittenNode(ctx, q, reader, key, input.On)
	if err != nil {
		return lensInvocation{}, err
	}
	kind, err := issuekit.LensKindNamed(ctx, q, reader, input.Kind)
	if err != nil {
		return lensInvocation{}, err
	}
	id := uuid.NewString()
	invocation := lensInvocation{On: on, kindID: kind.ID, id: id, address: graphkit.LensAddress(id), Visibility: cmp.Or(input.Visibility, on.Visibility)}
	if input.Verdict != nil && !issuekit.BlankText(*input.Verdict) {
		invocation.verdict = input.Verdict
	}
	lens := issuekit.NewLens(id, kind.ID, onEnd, invocation.Visibility, invocation.verdict)
	if input.TriggeredBy != nil {
		trigger, triggerEnd, err := findEndUnderIssue(ctx, q, reader, key, *input.TriggeredBy)
		if err != nil {
			return lensInvocation{}, err
		}
		lens.Tuples = append(lens.Tuples, graphstore.Tuple{
			FromKind: graphstore.KindLens, FromID: id, Kind: graphstore.LinkTriggeredBy,
			ToKind: triggerEnd.Kind, ToID: triggerEnd.Id,
		})
		invocation.triggeredBy = &trigger.Ref
		invocation.triggerNamed = issuekit.NamedEnd{StoredEnd: triggerEnd, Address: trigger.Ref}
		// The write reads the trigger again under the issue's owner lock (refuseGoneFarEnds).
		invocation.FarEnds = []issuekit.NamedEnd{{StoredEnd: triggerEnd, Address: *input.TriggeredBy}}
	}
	invocation.Nodes = []issuekit.ReasoningNode{lens}
	for _, text := range input.Findings {
		invocation.Nodes = append(invocation.Nodes, newFinding(id, invocation.Visibility, text))
	}
	return invocation, nil
}

type lensFindingInput struct {
	Actor      *model.Actor `json:"actor"`
	Text       string       `json:"text" required:"true"`
	Visibility string       `json:"visibility" enum:"project,author"`
}

func (s *Server) addLensFinding(w http.ResponseWriter, r *http.Request) {
	var input lensFindingInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.addLensFindingFrom(w, r, input)
}

func (s *Server) addLensFindingFrom(w http.ResponseWriter, r *http.Request, input lensFindingInput) {
	caller, ok := issuekit.Of(s.Server).ReasoningCallerOf(w, r, input.Actor)
	if !ok {
		return
	}
	answer, err := s.storeFinding(r.Context(), caller, r.PathValue("key"), r.PathValue("id"), input, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusCreated, answer)
}

func (s *Server) storeFinding(
	ctx context.Context, caller issuekit.ReasoningCaller, key, under string, input lensFindingInput, trees bool,
) (lensFinding, error) {
	input.Text = lineending.ToLF(input.Text)
	if issuekit.BlankText(input.Text) {
		return lensFinding{}, core.Errorf(apicode.FindingInput, "text is required: the finding's text")
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.Proving); err != nil {
		return lensFinding{}, err
	}
	tx, err := issuekit.Of(s.Server).BeginReasoningWrite(ctx, key)
	if err != nil {
		return lensFinding{}, err
	}
	defer tx.Rollback(ctx)
	at, err := issuekit.TransactionNow(ctx, tx)
	if err != nil {
		return lensFinding{}, err
	}
	lens, _, err := findWrittenNode(ctx, tx, caller.Reader, key, under)
	if err != nil {
		return lensFinding{}, err
	}
	if lens.Kind != graphstore.KindLens {
		return lensFinding{}, core.Errorf(apicode.InvalidPointer,
			"a finding stands under a lens, and %s is %s", cmp.Or(lens.Ref, under), graphstore.WithArticle(lens.Kind))
	}
	visibility := cmp.Or(input.Visibility, lens.Visibility)
	written, err := issuekit.WriteReasoningNodes(ctx, tx, issuekit.ReasoningWrite{
		ReasoningCaller: caller, Issue: key, At: at,
		Nodes: []issuekit.ReasoningNode{newFinding(lens.ID, visibility, input.Text)},
	})
	if err != nil {
		return lensFinding{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return lensFinding{}, err
	}
	answer := findingWritten(written[0], input.Text)
	texttrees.ShapeBuilt(trees, answer.shape)
	graphkit.Of(s.Server).StoreDisplayTrees(ctx, answer.ID, graphkit.WalkedTexts(answer.texts)...)
	return answer, nil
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
	Address            string `json:"address"`
	ID                 string `json:"id"`
	Lens               string `json:"lens"`
	graphkit.RiskTexts `dispatch:"private"`
	PreventedBy        []string                  `json:"prevented_by"`
	Author             *graphkit.ReasoningAuthor `json:"author"`
	CreatedAt          time.Time                 `json:"created_at"`
	State              string                    `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility         string                    `json:"visibility" enum:"project,author"`
}

func (risk *riskWritten) nodes() (live, gone []string) {
	nodes := make([]string, 0, 2+len(risk.PreventedBy))
	return append(append(nodes, risk.Address, risk.Lens), risk.PreventedBy...), nil
}

var withholdsStoredRisk = graphkit.WithholdsStoredGraphNodes((*riskWritten).nodes)

func (s *Server) writeRisk(w http.ResponseWriter, r *http.Request) {
	var input riskInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.writeRiskFrom(w, r, input)
}

func (s *Server) writeRiskFrom(w http.ResponseWriter, r *http.Request, input riskInput) {
	caller, ok := issuekit.Of(s.Server).ReasoningCallerOf(w, r, input.Actor)
	if !ok {
		return
	}
	answer, err := s.storeRisk(r.Context(), caller, r.PathValue("key"), input, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusCreated, answer)
}

func (s *Server) storeRisk(
	ctx context.Context, caller issuekit.ReasoningCaller, key string, input riskInput, trees bool,
) (riskWritten, error) {
	input.Heading = lineending.ToLF(input.Heading)
	input.EarlyWarning = lineending.ToLF(input.EarlyWarning)
	input.Prevention = lineending.ToLF(input.Prevention)
	for _, required := range []struct{ name, value string }{
		{"lens", input.Lens}, {"heading", input.Heading},
		{"early_warning", input.EarlyWarning}, {"prevention", input.Prevention},
	} {
		if issuekit.BlankText(required.value) {
			return riskWritten{}, core.Errorf(apicode.RiskInput, "%s is required: a risk names the pre-mortem lens it stands under (lens), the failure (heading), the sign it is seen coming by (early_warning) and what keeps it from happening (prevention)", required.name)
		}
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.Proving); err != nil {
		return riskWritten{}, err
	}
	reader := caller.Reader
	var named []string
	if input.PreventedBy != nil {
		named = append(named, *input.PreventedBy)
	}
	tx, unlocked, err := issuekit.Of(s.Server).BeginCheckedWrite(ctx, reader, key, named)
	if err != nil {
		return riskWritten{}, err
	}
	defer tx.Rollback(ctx)
	at, err := issuekit.TransactionNow(ctx, tx)
	if err != nil {
		return riskWritten{}, err
	}
	lens, lensEnd, err := findWrittenNode(ctx, tx, reader, key, input.Lens)
	if err != nil {
		return riskWritten{}, err
	}
	id := uuid.NewString()
	preventedBy := []string{}
	var check model.GraphNode
	var checkEnd graphkit.StoredEnd
	var checks []graphkit.StoredEnd
	if input.PreventedBy != nil {
		if unlocked.Hold(*input.PreventedBy) {
			return riskWritten{}, graphkit.NodeNotFound(key, *input.PreventedBy)
		}
		check, checkEnd, err = pointerEnd(ctx, tx, reader, key, graphstore.TuplePreventedBy, *input.PreventedBy)
		if err != nil {
			return riskWritten{}, err
		}
		checks = []graphkit.StoredEnd{checkEnd}
		preventedBy = append(preventedBy, check.Ref)
	}
	risk := issuekit.NewRisk(id, lensEnd, cmp.Or(input.Visibility, lens.Visibility), input.Heading, input.EarlyWarning, input.Prevention, checks...)
	written, err := issuekit.WriteReasoningNodes(ctx, tx, issuekit.ReasoningWrite{
		ReasoningCaller: caller, Issue: key, At: at, Nodes: []issuekit.ReasoningNode{risk},
	})
	if err != nil {
		refusal, _ := issuekit.RefusalNamed(err, issuekit.NamedEnd{StoredEnd: checkEnd, Address: check.Ref})
		return riskWritten{}, refusal
	}
	if err := tx.Commit(ctx); err != nil {
		return riskWritten{}, err
	}
	node := written[0]
	answer := riskWritten{
		Address: refs.StoreRef(graphstore.KindRisk, id), ID: id, Lens: cmp.Or(lens.Ref, input.Lens),
		RiskTexts:   graphkit.RiskTexts{Heading: input.Heading, EarlyWarning: input.EarlyWarning, Prevention: input.Prevention},
		PreventedBy: preventedBy, Author: writtenAuthor(node),
		CreatedAt: node.MadeAt, State: node.State, Visibility: node.Visibility,
	}
	texttrees.ShapeBuilt(trees, answer.Shape)
	graphkit.Of(s.Server).StoreDisplayTrees(ctx, id, graphkit.WalkedTexts(answer.Texts)...)
	return answer, nil
}
