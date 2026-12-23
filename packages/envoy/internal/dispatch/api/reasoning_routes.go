package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func lensCatalogueRead(version apiVersion) string {
	if version == apiV2 {
		return "GET /api/v2/lens-kinds lists the catalogue's kinds"
	}
	return "GET /api/v1/schema/blocks lists the catalogue's kinds under lens_kinds"
}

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

type reasoningAuthor struct {
	Kind string `json:"kind" enum:"person,session"`
	ID   string `json:"id"`
}

func writtenAuthor(node graphstore.Node) *reasoningAuthor {
	kind, id, ok := graphstore.AuthorOf(node.MadeBy)
	if !ok || !graphstore.AddressFits(id) {
		return nil
	}
	return &reasoningAuthor{Kind: kind, ID: id}
}

type reasoningCaller struct {
	proving, recorded model.Actor
}

func (c reasoningCaller) reader() model.Actor { return c.proving.Recorded() }

func (s *server) reasoningCallerOf(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (reasoningCaller, bool) {
	proving, resolved, ok := s.resolveCaller(w, r)
	if !ok {
		return reasoningCaller{}, false
	}
	recorded, ok := s.requireActor(w, resolved, supplied)
	if !ok {
		return reasoningCaller{}, false
	}
	return reasoningCaller{proving: proving, recorded: recorded}, true
}

func (s *server) resolveCaller(w http.ResponseWriter, r *http.Request) (model.Actor, *http.Request, bool) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, nil, false
	}
	return actor, r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: human})), true
}

type storedEnd struct{ kind, id string }

func (e storedEnd) stored() storedEnd {
	e.kind = refs.StoredKindOf(e.kind)
	return e
}

func findEndUnderIssue(ctx context.Context, q store.Queryer, who model.Actor, key, address string) (model.GraphNode, storedEnd, error) {
	node, err := FindNodeUnderIssue(ctx, q, who, key, address)
	if err != nil {
		return model.GraphNode{}, storedEnd{}, err
	}
	return node, farEndOf(node, address), nil
}

type namedEnd struct {
	storedEnd
	address string
}

func refusalNamed(err error, ends ...namedEnd) (refusal error, named bool) {
	var invalid *graphstore.InvalidPointerError
	if !errors.As(err, &invalid) {
		return err, false
	}
	for _, end := range ends {
		if at, ok := invalid.NamedAt(end.kind, end.id, end.address); ok {
			invalid, named = at, true
		}
	}
	if !named {
		return err, false
	}
	return invalid, true
}

func widerThanParentWords(err error) (words string, ok bool) {
	var wider *graphstore.VisibilityWiderThanParentError
	if !errors.As(err, &wider) {
		return "", false
	}
	return wider.Named(refs.StoreRef(wider.ChildKind, wider.ChildID), refs.StoreRef(wider.ParentKind, wider.ParentID)), true
}

func farEndOf(node model.GraphNode, address string) storedEnd {
	end := storedEnd{kind: node.Kind, id: node.ID}
	switch node.Kind {
	case graphstore.KindArtifact:
		_, end.id, _ = decodeNodeAddress(address)
	case refs.BlockNodeKind:
		end.kind, _, _ = decodeNodeAddress(address)
	}
	return end
}

func lensKindNamed(ctx context.Context, q store.Queryer, who model.Actor, id string) (model.GraphNode, error) {
	slug := strings.TrimPrefix(strings.TrimPrefix(id, "dispatch://"), graphstore.KindLensKind+"/")
	node, found, err := refs.Node(ctx, q, who, graphstore.KindLensKind, slug, false)
	if err != nil {
		return model.GraphNode{}, err
	}
	if !found {
		return model.GraphNode{}, errorf(apicode.InvalidPointer,
			"no lens_kind node holds the id %q: a lens's kind is one of the catalogue's, and %s", id, lensCatalogueRead(contextAPIVersion(ctx)))
	}
	return node, nil
}

func transactionNow(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var at time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&at); err != nil {
		return time.Time{}, err
	}
	return at.UTC(), nil
}

func blankText(text string) bool { return strings.TrimSpace(text) == "" }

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
	Author     *reasoningAuthor         `json:"author"`
	CreatedAt  time.Time                `json:"created_at"`
	State      string                   `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility string                   `json:"visibility" enum:"project,author"`
}

func (finding *lensFinding) texts(visit textVisit) {
	visitTreeText(visit, &finding.TextTree, finding.Text)
}

func (finding *lensFinding) shape(reader *displayTreeReader) {
	finding.texts(reader.text)
}

type lensInvoked struct {
	Address     string                   `json:"address"`
	ID          string                   `json:"id"`
	Kind        string                   `json:"kind"`
	On          string                   `json:"on"`
	Verdict     *string                  `json:"verdict"`
	VerdictTree displaymodel.DisplayTree `json:"verdict_tree,omitempty"`
	TriggeredBy *string                  `json:"triggered_by"`
	Author      *reasoningAuthor         `json:"author"`
	CreatedAt   time.Time                `json:"created_at"`
	State       string                   `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility  string                   `json:"visibility" enum:"project,author"`
	Findings    []lensFinding            `json:"findings"`
}

func (lens *lensInvoked) texts(visit textVisit) {
	visitTreeTextOf(visit, &lens.VerdictTree, lens.Verdict)
	for index := range lens.Findings {
		lens.Findings[index].texts(visit)
	}
}

func (lens *lensInvoked) shape(reader *displayTreeReader) {
	lens.texts(reader.text)
}

func newLens(id, kind string, on storedEnd, visibility string, verdict *string) reasoningNode {
	lens := reasoningNode{
		kind: graphstore.KindLens, id: id, visibility: visibility,
		parentKind: on.kind, parentID: on.id,
		tuples: []graphstore.Tuple{{
			FromKind: graphstore.KindLens, FromID: id, Kind: graphstore.TupleHasKind,
			ToKind: graphstore.KindLensKind, ToID: kind,
		}},
	}
	attributes := graphstore.LensAttributes{}
	if verdict != nil {
		attributes.Verdict = *verdict
	}
	lens.attributes = attributes
	return lens
}

func newRisk(id string, lens storedEnd, visibility, heading, earlyWarning, prevention string, checks ...storedEnd) reasoningNode {
	risk := reasoningNode{
		kind: graphstore.KindRisk, id: id, visibility: visibility,
		parentKind: lens.kind, parentID: lens.id,
		attributes: graphstore.RiskAttributes{Heading: heading, EarlyWarning: earlyWarning, Prevention: prevention},
	}
	if len(checks) > 0 {
		risk.tuples = make([]graphstore.Tuple, 0, len(checks))
	}
	for _, check := range checks {
		risk.tuples = append(risk.tuples, graphstore.Tuple{
			FromKind: graphstore.KindRisk, FromID: id, Kind: graphstore.TuplePreventedBy,
			ToKind: check.kind, ToID: check.id,
		})
	}
	return risk
}

func lensAddress(id string) string { return refs.StoreRef(graphstore.KindLens, id) }

func newFinding(lens, visibility, text string) reasoningNode {
	id := graphstore.FindingID(lens, uuid.NewString())
	return reasoningNode{
		kind: refs.BlockNodeKind, id: id, visibility: visibility,
		parentKind: graphstore.KindLens, parentID: lens,
		tuples: []graphstore.Tuple{{
			FromKind: refs.BlockNodeKind, FromID: id, Kind: graphstore.AttributeText,
			ToKind: graphstore.KindValue, ToID: text,
		}},
	}
}

func findingWritten(node graphstore.Node, text string) lensFinding {
	lens, blockID, _ := graphstore.ParseFindingID(node.ID)
	return lensFinding{
		Address: refs.StoreRef(graphstore.KindLensBlock, node.ID), ID: node.ID, BlockID: blockID,
		Lens: lensAddress(lens), Text: text, Author: writtenAuthor(node),
		CreatedAt: node.MadeAt, State: node.State, Visibility: node.Visibility,
	}
}

func (s *server) invokeLens(w http.ResponseWriter, r *http.Request) {
	var input lensInvocationInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.invokeLensFrom(w, r, input)
}

func (s *server) invokeLensFrom(w http.ResponseWriter, r *http.Request, input lensInvocationInput) {
	caller, ok := s.reasoningCallerOf(w, r, input.Actor)
	if !ok {
		return
	}
	if input.Verdict != nil {
		verdict := pmdoc.LineFeeds(*input.Verdict)
		input.Verdict = &verdict
	}
	for index, text := range input.Findings {
		input.Findings[index] = pmdoc.LineFeeds(text)
	}
	if err := lensInvocationRefusal(&input.Kind, &input.On, input.Findings, requestAPIVersion(r)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.proving); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx, key, reader := r.Context(), r.PathValue("key"), caller.reader()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	at, err := transactionNow(ctx, tx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	invocation, err := readLensInvocation(ctx, tx, reader, key, input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	written, err := writeReasoningNodes(ctx, tx, reasoningWrite{
		reasoningCaller: caller, issue: key, at: at, nodes: invocation.nodes, farEnds: invocation.farEnds,
	})
	if err != nil {
		refusal, _ := refusalNamed(err, namedEnd{storedEnd: storedEnd{kind: graphstore.KindLens, id: invocation.id}, address: invocation.address}, invocation.triggerNamed)
		s.writeHandlerError(w, r, refusal)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	invoked := written[0]
	answer := lensInvoked{
		Address: invocation.address, ID: invocation.id, Kind: invocation.kind.ID, On: cmp.Or(invocation.on.Ref, input.On),
		Verdict: invocation.verdict, TriggeredBy: invocation.triggeredBy, Author: writtenAuthor(invoked),
		CreatedAt: invoked.MadeAt, State: invoked.State, Visibility: invoked.Visibility,
		Findings: make([]lensFinding, 0, len(input.Findings)),
	}
	for index, text := range input.Findings {
		answer.Findings = append(answer.Findings, findingWritten(written[index+1], text))
	}
	shapeBuilt(wantsDisplayTrees(r), answer.shape)
	s.storeDisplayTrees(ctx, invocation.id, walkedTexts(answer.texts)...)
	WriteJSON(w, http.StatusCreated, answer)
}

// lensInvocationRefusal is every refusal a lens invocation's own fields earn, before anything is
// read: no kind, no on, a finding with no text. A nil kind or on is one the request leaves out,
// which a capability check passes; the call itself always names both, the empty string where its
// body holds neither.
func lensInvocationRefusal(kind, on *string, findings []string, version apiVersion) error {
	if kind != nil && blankText(*kind) {
		return errorf(apicode.LensKindRequired,
			"a lens carries exactly one kind: name the id of a lens_kind node in kind; %s", lensCatalogueRead(version))
	}
	if on != nil && blankText(*on) {
		return errorf(apicode.LensInput,
			"on is required: the dispatch:// address of the node under the issue the lens is invoked on")
	}
	for index, text := range findings {
		if blankText(text) {
			return errorf(apicode.LensInput, "finding %d holds no text", index+1)
		}
	}
	return nil
}

// lensInvocation is what a lens's write reads before it writes: the node it is invoked on, its
// kind, the id and the address the lens takes, its visibility and its verdict, the trigger it
// names, and the lens and its findings as the write states them, with the far end it reads again
// under the issue's lock.
type lensInvocation struct {
	on           model.GraphNode
	kind         model.GraphNode
	id, address  string
	visibility   string
	verdict      *string
	triggeredBy  *string
	triggerNamed namedEnd
	nodes        []reasoningNode
	farEnds      []namedEnd
}

// readLensInvocation reads, on q for reader, the node input invokes a lens on under the issue key,
// its kind and its trigger, and states the lens and its findings under a new id: the reads
// invokeLensFrom makes in its transaction before it writes, which a capability check makes on its
// own.
func readLensInvocation(ctx context.Context, q store.Queryer, reader model.Actor, key string, input lensInvocationInput) (lensInvocation, error) {
	on, onEnd, err := findWrittenNode(ctx, q, reader, key, input.On)
	if err != nil {
		return lensInvocation{}, err
	}
	kind, err := lensKindNamed(ctx, q, reader, input.Kind)
	if err != nil {
		return lensInvocation{}, err
	}
	id := uuid.NewString()
	invocation := lensInvocation{on: on, kind: kind, id: id, address: lensAddress(id), visibility: cmp.Or(input.Visibility, on.Visibility)}
	if input.Verdict != nil && !blankText(*input.Verdict) {
		invocation.verdict = input.Verdict
	}
	lens := newLens(id, kind.ID, onEnd, invocation.visibility, invocation.verdict)
	if input.TriggeredBy != nil {
		trigger, triggerEnd, err := findEndUnderIssue(ctx, q, reader, key, *input.TriggeredBy)
		if err != nil {
			return lensInvocation{}, err
		}
		lens.tuples = append(lens.tuples, graphstore.Tuple{
			FromKind: graphstore.KindLens, FromID: id, Kind: graphstore.TupleTriggeredBy,
			ToKind: triggerEnd.kind, ToID: triggerEnd.id,
		})
		invocation.triggeredBy = &trigger.Ref
		invocation.triggerNamed = namedEnd{storedEnd: triggerEnd, address: trigger.Ref}
		invocation.farEnds = []namedEnd{{storedEnd: triggerEnd, address: *input.TriggeredBy}}
	}
	invocation.nodes = []reasoningNode{lens}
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
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	caller, ok := s.reasoningCallerOf(w, r, input.Actor)
	if !ok {
		return
	}
	input.Text = pmdoc.LineFeeds(input.Text)
	if blankText(input.Text) {
		writeError(w, r, apicode.FindingInput, "text is required: the finding's text")
		return
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.proving); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	at, err := transactionNow(ctx, tx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	lens, _, err := findWrittenNode(ctx, tx, caller.reader(), key, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if lens.Kind != graphstore.KindLens {
		writeError(w, r, apicode.InvalidPointer, fmt.Sprintf(
			"a finding stands under a lens, and %s is %s", cmp.Or(lens.Ref, r.PathValue("id")), graphstore.WithArticle(lens.Kind)))
		return
	}
	visibility := cmp.Or(input.Visibility, lens.Visibility)
	written, err := writeReasoningNodes(ctx, tx, reasoningWrite{
		reasoningCaller: caller, issue: key, at: at,
		nodes: []reasoningNode{newFinding(lens.ID, visibility, input.Text)},
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := findingWritten(written[0], input.Text)
	shapeBuilt(wantsDisplayTrees(r), answer.shape)
	s.storeDisplayTrees(ctx, answer.ID, walkedTexts(answer.texts)...)
	WriteJSON(w, http.StatusCreated, answer)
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
	Address string `json:"address"`
	ID      string `json:"id"`
	Lens    string `json:"lens"`
	riskTexts
	PreventedBy []string         `json:"prevented_by"`
	Author      *reasoningAuthor `json:"author"`
	CreatedAt   time.Time        `json:"created_at"`
	State       string           `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility  string           `json:"visibility" enum:"project,author"`
}

func (s *server) writeRisk(w http.ResponseWriter, r *http.Request) {
	var input riskInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	caller, ok := s.reasoningCallerOf(w, r, input.Actor)
	if !ok {
		return
	}
	input.Heading = pmdoc.LineFeeds(input.Heading)
	input.EarlyWarning = pmdoc.LineFeeds(input.EarlyWarning)
	input.Prevention = pmdoc.LineFeeds(input.Prevention)
	for _, required := range []struct{ name, value string }{
		{"lens", input.Lens}, {"heading", input.Heading},
		{"early_warning", input.EarlyWarning}, {"prevention", input.Prevention},
	} {
		if blankText(required.value) {
			writeError(w, r, apicode.RiskInput, required.name+" is required: a risk names the pre-mortem lens it stands under (lens), the failure (heading), the sign it is seen coming by (early_warning) and what keeps it from happening (prevention)")
			return
		}
	}
	if _, err := graphstore.VisibilityFor(input.Visibility, caller.proving); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx, key, reader := r.Context(), r.PathValue("key"), caller.reader()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if input.PreventedBy != nil {
		if err := lockReasoningOwners(ctx, tx, key, []string{*input.PreventedBy}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	at, err := transactionNow(ctx, tx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	lens, lensEnd, err := findWrittenNode(ctx, tx, reader, key, input.Lens)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	id := uuid.NewString()
	preventedBy := []string{}
	var check model.GraphNode
	var checkEnd storedEnd
	var checks []storedEnd
	if input.PreventedBy != nil {
		check, checkEnd, err = pointerEnd(ctx, tx, reader, key, graphstore.TuplePreventedBy, *input.PreventedBy)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		checks = []storedEnd{checkEnd}
		preventedBy = append(preventedBy, check.Ref)
	}
	risk := newRisk(id, lensEnd, cmp.Or(input.Visibility, lens.Visibility), input.Heading, input.EarlyWarning, input.Prevention, checks...)
	written, err := writeReasoningNodes(ctx, tx, reasoningWrite{
		reasoningCaller: caller, issue: key, at: at, nodes: []reasoningNode{risk},
	})
	if err != nil {
		refusal, _ := refusalNamed(err, namedEnd{storedEnd: checkEnd, address: check.Ref})
		s.writeHandlerError(w, r, refusal)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	node := written[0]
	answer := riskWritten{
		Address: refs.StoreRef(graphstore.KindRisk, id), ID: id, Lens: cmp.Or(lens.Ref, input.Lens),
		riskTexts:   riskTexts{Heading: input.Heading, EarlyWarning: input.EarlyWarning, Prevention: input.Prevention},
		PreventedBy: preventedBy, Author: writtenAuthor(node),
		CreatedAt: node.MadeAt, State: node.State, Visibility: node.Visibility,
	}
	shapeBuilt(wantsDisplayTrees(r), answer.shape)
	s.storeDisplayTrees(ctx, id, walkedTexts(answer.texts)...)
	WriteJSON(w, http.StatusCreated, answer)
}
