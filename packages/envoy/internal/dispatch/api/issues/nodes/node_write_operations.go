package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// Operations binds the write of a node to a handler that runs on the server that server answers.
func Operations(server func() *core.Server) []routing.Binding {
	handle := nodeHandlers{server}
	return []routing.Binding{
		routing.Bind(nodes.Write, handle.write, routing.Hooks{
			AuthorizeRequestKey:    handle.admitKeyed,
			AuthorizeStoredSuccess: handle.judgeKept,
			WithholdsStoredSuccess: handle.withholdsKept,
		}),
	}
}

type nodeHandlers struct{ server func() *core.Server }

func (h nodeHandlers) write(ctx context.Context, in *nodes.WriteInput) (*nodes.Answer, error) {
	s, input := &Server{Server: h.server()}, in.Body
	request, _ := routing.RequestOf(ctx)
	proving, err := admittedCaller(in.Callers())
	if err != nil {
		return nil, err
	}
	if err := s.admitIssueInBody(ctx, request.Headers, proving, input.Issue); err != nil {
		return nil, err
	}
	if err := refuseMembersOfAnotherKind(input); err != nil {
		return nil, err
	}
	recorded, err := issuekit.WriterOf(in.Callers(), input.Actor)
	if err != nil {
		return nil, err
	}
	caller, err := issuekit.Of(s.Server).ReasoningCallerFor(ctx, proving, recorded)
	if err != nil {
		return nil, err
	}
	node, err := s.storeNode(ctx, caller, input, issuekit.WantsTrees(ctx))
	if err != nil {
		return nil, s.nodeRefusal(ctx, caller.Reader, input, err)
	}
	return &nodes.Answer{Body: node}, nil
}

func (h nodeHandlers) admitKeyed(ctx context.Context, request *routing.Request) error {
	var input nodes.WriteNodeInput
	if err := routing.ReadJSON(request.Raw, &input); err != nil {
		return routing.RefuseBody(err)
	}
	if input.Issue == "" {
		return nil
	}
	caller, err := admittedCaller(request.Callers)
	if err != nil {
		return err
	}
	s := &Server{Server: h.server()}
	return s.admitIssueInBody(ctx, request.Headers, caller, input.Issue)
}

func (h nodeHandlers) judgeKept(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
	if err := h.admitKeyed(ctx, request); err != nil {
		return nil, err
	}
	caller, err := admittedCaller(request.Callers)
	if err != nil {
		return nil, err
	}
	s := &Server{Server: h.server()}
	if err := s.admitKeptParent(ctx, request.Headers, caller, stored); err != nil {
		return nil, err
	}
	return stored, nil
}

func (s *Server) admitKeptParent(ctx context.Context, headers http.Header, caller model.Actor, stored []byte) error {
	var node nodes.Node
	if json.Unmarshal(stored, &node) != nil {
		node = nodes.Node{}
	}
	if node.IssueKey != nil {
		return s.admitIssueInBody(ctx, headers, caller, *node.IssueKey)
	}
	if !core.ViewerHidesRows(ctx) {
		return nil
	}
	if node.Document != nil {
		if _, named := access.CanonicalID(node.Document.ArtifactID); named {
			return (&apiaccess.Server{Server: s.Server}).RefuseUnseenRow(ctx, routing.ProjectPathArtifact, core.StepPath{"id": node.Document.ArtifactID})
		}
	}
	unplaced := apicode.Refuse(apicode.AnswerNotKept, "Dispatch ran this request, but its answer is not replayed, since it names no issue and no document to judge it by")
	unplaced.StatusOverride = http.StatusCreated
	return unplaced
}

func (h nodeHandlers) withholdsKept(ctx context.Context, request *routing.Request, stored []byte) (bool, error) {
	var node nodes.Node
	if err := json.Unmarshal(stored, &node); err != nil {
		return false, fmt.Errorf("read the node that a kept answer names: %w", err)
	}
	caller, err := admittedCaller(request.Callers)
	if err != nil {
		return false, err
	}
	return graphkit.Of(h.server()).StoredGraphNodesUnread(ctx, caller, nodesNamed(node), nil)
}

func admittedCaller(callers routing.Callers) (model.Actor, error) {
	actor, _, err := callers.Admitted()
	if err != nil {
		return model.Actor{}, err
	}
	return actor.(model.Actor), nil
}

func (s *Server) admitIssueInBody(ctx context.Context, headers http.Header, caller model.Actor, key string) error {
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return err
	}
	tie := core.ProjectOfCaller(headers, caller)
	if tie.Tied() {
		apiaccess.HoldListedProject(ctx, caller.Credential, viewer, tie.Key())
		project, private, err := core.IssueProject(ctx, pool, key)
		if err != nil {
			return fmt.Errorf("read the project of the issue that the body names: %w", err)
		}
		if project == "" || !access.CredentialCovers(tie.Credential(viewer, caller.Credential), project, private) {
			return core.OutsideScopeRefusal(tie, false)
		}
	} else if err := (&apiaccess.Server{Server: s.Server}).RefuseUnseenRow(ctx, routing.ProjectPathIssue, core.StepPath{"key": key}); err != nil {
		return err
	}
	return core.IssueNotFoundOf(core.RefuseMissingIssue(ctx, pool, key), key)
}

func refuseMembersOfAnotherKind(input nodes.WriteNodeInput) error {
	constraint, lens := []string{nodes.KindConstraint}, []string{nodes.KindLens}
	risk, finding := []string{nodes.KindRisk}, []string{nodes.KindFinding}
	for _, member := range []struct {
		name  string
		sent  bool
		kinds []string
	}{
		{"standard", input.Standard != nil, constraint},
		{"reference", input.Reference != nil, constraint},
		{"measurement", input.Measurement != nil, constraint},
		{"value", input.Value != nil, constraint},
		{"taken_where", input.TakenWhere != nil, constraint},
		{"on", input.On != nil, lens},
		{"lens_kind", input.LensKind != nil, lens},
		{"verdict", input.Verdict != nil, lens},
		{"findings", input.Findings != nil, lens},
		{"triggered_by", input.TriggeredBy != nil, lens},
		{"lens", input.Lens != nil, []string{nodes.KindRisk, nodes.KindFinding}},
		{"heading", input.Heading != nil, risk},
		{"early_warning", input.EarlyWarning != nil, risk},
		{"prevention", input.Prevention != nil, risk},
		{"prevented_by", input.PreventedBy != nil, risk},
		{"text", input.Text != nil, finding},
	} {
		if member.sent && !slices.Contains(member.kinds, input.Kind) {
			return apicode.RefuseInput(member.name, apicode.InvalidInput, "a %s takes no %s", input.Kind, member.name)
		}
	}
	return nil
}

var writtenNodeQuery = `
	select ` + refs.StandingTextSQL("held", "$3") + `,
	       coalesce((` + refs.LensKindSQL("held", `kind_node.attributes->>'`+graphstore.AttributeWords+`'`, "$3") + `), ''),
	       array(
	         select placed.seq from unnest($4::text[]) with ordinality finding (id, at)
	         cross join lateral (
	           select t.seq from graph_tuples t
	           where t.from_kind = '` + refs.BlockNodeKind + `' and t.from_id = finding.id
	             and t.kind = '` + graphstore.TuplePartOf + `' and t.to_kind = '` + graphstore.KindLens + `'
	           order by t.seq desc limit 1
	         ) placed
	         order by finding.at)
	from graph_nodes held where held.kind = $1 and held.id = $2`

type nodeRead struct {
	text, words string
	ranks       []int64
}

func (read *nodeRead) of(ctx context.Context, tx pgx.Tx, reader model.Actor, kind, id string, findings ...string) error {
	if read == nil {
		return nil
	}
	if err := tx.QueryRow(ctx, writtenNodeQuery, kind, id, refs.VisibilityArg(reader), findings).Scan(&read.text, &read.words, &read.ranks); err != nil {
		return fmt.Errorf("read the %s that is written: %w", kind, err)
	}
	if len(read.ranks) != len(findings) {
		return fmt.Errorf("read the %s that is written: %d of its %d findings have a rank", kind, len(read.ranks), len(findings))
	}
	return nil
}

func (s *Server) storeNode(ctx context.Context, caller issuekit.ReasoningCaller, input nodes.WriteNodeInput, trees bool) (nodes.Node, error) {
	var read nodeRead
	node, err := s.storeKind(ctx, caller, input, trees, &read)
	if err != nil {
		return nodes.Node{}, err
	}
	title, piece := refs.Title(read.text, s.Deps.Origins)
	node.Title, node.IssueKey, node.Href = title, &input.Issue, "/issues/"+input.Issue
	if node.Lens != nil {
		node.Lens.Kind.Words = read.words
		for index, rank := range read.ranks {
			node.Lens.Findings[index].Rank = rank
		}
	}
	if node.Finding != nil {
		node.Finding.Rank = read.ranks[0]
	}
	texttrees.ShapeBuilt(trees, func(reader *texttrees.Reader) {
		reader.FirstLineIn(texttrees.ModeOfKind(node.Kind), &node.TitleTree, title, piece)
		if node.Lens != nil {
			reader.Text(&node.Lens.Kind.WordsTree, read.words)
		}
	})
	return node, nil
}

func (s *Server) storeKind(
	ctx context.Context, caller issuekit.ReasoningCaller, input nodes.WriteNodeInput, trees bool, read *nodeRead,
) (nodes.Node, error) {
	switch input.Kind {
	case nodes.KindConstraint:
		written, err := s.storeConstraint(ctx, caller, input.Issue, constraintInput{
			Standard: core.Deref(input.Standard), Reference: core.Deref(input.Reference),
			Measurement: core.Deref(input.Measurement), Value: core.Deref(input.Value), TakenWhere: core.Deref(input.TakenWhere),
			Visibility: input.Visibility,
		}, trees, read)
		return constraintNode(written), err
	case nodes.KindLens:
		if issuekit.BlankText(core.Deref(input.LensKind)) {
			return nodes.Node{}, apicode.RefuseInput("lens_kind", apicode.InvalidInput,
				"a lens carries exactly one kind: name the id of a lens_kind node in lens_kind; %s", issuekit.LensCatalogueRead)
		}
		written, err := s.storeLens(ctx, caller, input.Issue, LensInvocationInput{
			On: core.Deref(input.On), Kind: *input.LensKind, Verdict: input.Verdict, Findings: input.Findings,
			TriggeredBy: input.TriggeredBy, Visibility: input.Visibility,
		}, trees, read)
		return lensNode(written), err
	case nodes.KindRisk:
		written, err := s.storeRisk(ctx, caller, input.Issue, riskInput{
			Lens: core.Deref(input.Lens), Heading: core.Deref(input.Heading), EarlyWarning: core.Deref(input.EarlyWarning),
			Prevention: core.Deref(input.Prevention), PreventedBy: input.PreventedBy, Visibility: input.Visibility,
		}, trees, read)
		return riskNode(written), err
	case nodes.KindFinding:
		if issuekit.BlankText(core.Deref(input.Lens)) {
			return nodes.Node{}, apicode.RefuseInput("lens", apicode.InvalidInput, "lens is required: the dispatch:// address of the lens that the finding stands under")
		}
		written, err := s.storeFinding(ctx, caller, input.Issue, *input.Lens, lensFindingInput{
			Text: core.Deref(input.Text), Visibility: input.Visibility,
		}, trees, read)
		return findingNode(written), err
	}
	return nodes.Node{}, fmt.Errorf("no write stores a node of the kind %q", input.Kind)
}

func (s *Server) nodeRefusal(ctx context.Context, reader model.Actor, input nodes.WriteNodeInput, err error) error {
	if broken, ok := errors.AsType[*graphstore.InvalidPointerError](err); ok {
		member := broken.Kind
		switch member {
		case graphstore.TuplePartOf:
			member = "lens"
		case graphstore.TupleHasKind:
			member = "lens_kind"
		}
		return refuseNodeMember(member, broken.Error())
	}
	if wider, ok := errors.AsType[*graphstore.VisibilityWiderThanParentError](err); ok {
		return refuseNodeMember("visibility", wider.Named(
			refs.StoreRef(wider.ChildKind, wider.ChildID), refs.StoreRef(wider.ParentKind, wider.ParentID)))
	}
	if deleted, ok := errors.AsType[*core.ArtifactDeletedRefusal](err); ok {
		return apicode.Refuse(apicode.NodeDeleted, "%s", deleted.Error())
	}
	refused, ok := errors.AsType[*apicode.Refused](err)
	if !ok {
		return err
	}
	switch refused.Code {
	case apicode.ConstraintInput, apicode.LensInput, apicode.RiskInput, apicode.FindingInput:
		if strings.HasPrefix(refused.Message, refused.Input) {
			return apicode.RefuseInput(refused.Input, apicode.InvalidInput, "%s", refused.Message)
		}
		return refuseNodeMember(refused.Input, refused.Message)
	case apicode.InvalidPointer:
		member := "lens"
		if input.Kind == nodes.KindLens {
			member = "lens_kind"
		}
		return refuseNodeMember(member, refused.Message)
	case apicode.NodeGone:
		return apicode.Refuse(apicode.NodeDeleted, "%s", refused.Message)
	case apicode.NotFound:
		return s.missingNodeRefusal(ctx, reader, input, refused)
	}
	return err
}

func refuseNodeMember(member, words string) error {
	return apicode.RefuseInput(member, apicode.InvalidInput, "%s: %s", member, words)
}

func (s *Server) missingNodeRefusal(ctx context.Context, reader model.Actor, input nodes.WriteNodeInput, missing *apicode.Refused) error {
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	for _, address := range []*string{input.On, input.Lens, input.TriggeredBy, input.PreventedBy} {
		if address == nil {
			continue
		}
		_, _, err := findWrittenNode(ctx, pool, reader, input.Issue, *address)
		if err == nil {
			continue
		}
		if refused, ok := errors.AsType[*apicode.Refused](err); ok && refused.Code == apicode.NotFound {
			break
		}
		return s.nodeRefusal(ctx, reader, input, err)
	}
	return apicode.Refuse(apicode.NodeNotFound, "%s", missing.Message)
}

func constraintNode(written issuekit.ConstraintRead) nodes.Node {
	return nodes.Node{
		Kind: nodes.KindConstraint, Address: written.Address, ID: written.ID, Author: (*nodes.Author)(written.Author),
		CreatedAt: &written.CreatedAt, State: written.State, Visibility: written.Visibility,
		Constraint: &nodes.Constraint{
			Standard: written.Standard, StandardTree: written.StandardTree,
			Reference: written.Reference, ReferenceTree: written.ReferenceTree,
			Measurement: written.Measurement, MeasurementTree: written.MeasurementTree,
			Value: written.Value, ValueTree: written.ValueTree,
			TakenWhere: written.TakenWhere, TakenWhereTree: written.TakenWhereTree,
		},
	}
}

func lensNode(written issuekit.LensInvoked) nodes.Node {
	lens := &nodes.Lens{
		Kind: &nodes.LensKind{ID: written.Kind}, On: &written.On, Verdict: written.Verdict, VerdictTree: written.VerdictTree,
		TriggeredBy: []string{}, Triggered: []string{}, Findings: make([]nodes.LensFinding, len(written.Findings)), Risks: []nodes.LensRisk{},
	}
	if written.TriggeredBy != nil {
		lens.TriggeredBy = append(lens.TriggeredBy, *written.TriggeredBy)
	}
	for index, finding := range written.Findings {
		lens.Findings[index] = nodes.LensFinding{
			Address: finding.Address, Text: finding.Text, TextTree: finding.TextTree, State: finding.State, Visibility: finding.Visibility,
		}
	}
	return nodes.Node{
		Kind: nodes.KindLens, Address: written.Address, ID: written.ID, Author: (*nodes.Author)(written.Author),
		CreatedAt: &written.CreatedAt, State: written.State, Visibility: written.Visibility, Lens: lens,
	}
}

func riskNode(written issuekit.RiskWritten) nodes.Node {
	return nodes.Node{
		Kind: nodes.KindRisk, Address: written.Address, ID: written.ID, Author: (*nodes.Author)(written.Author),
		CreatedAt: &written.CreatedAt, State: written.State, Visibility: written.Visibility,
		Risk: &nodes.Risk{
			Heading: written.Heading, HeadingTree: written.HeadingTree,
			EarlyWarning: written.EarlyWarning, EarlyWarningTree: written.EarlyWarningTree,
			Prevention: written.Prevention, PreventionTree: written.PreventionTree, PreventedBy: written.PreventedBy,
			Lens: written.Lens,
		},
	}
}

func findingNode(written issuekit.LensFinding) nodes.Node {
	return nodes.Node{
		Kind: nodes.KindFinding, Address: written.Address, ID: written.ID, Author: (*nodes.Author)(written.Author),
		CreatedAt: &written.CreatedAt, State: written.State, Visibility: written.Visibility,
		Finding: &nodes.Finding{Text: written.Text, TextTree: written.TextTree, Lens: written.Lens},
	}
}

func nodesNamed(node nodes.Node) []string {
	named := []string{node.Address}
	switch {
	case node.Lens != nil:
		named = append(append(named, core.Deref(node.Lens.On)), node.Lens.TriggeredBy...)
		if node.Lens.Kind != nil {
			named = append(named, refs.StoreRef(graphstore.KindLensKind, node.Lens.Kind.ID))
		}
		for _, finding := range node.Lens.Findings {
			named = append(named, finding.Address)
		}
	case node.Risk != nil:
		named = append(append(named, node.Risk.Lens), node.Risk.PreventedBy...)
	case node.Finding != nil:
		named = append(named, node.Finding.Lens)
	}
	return named
}
