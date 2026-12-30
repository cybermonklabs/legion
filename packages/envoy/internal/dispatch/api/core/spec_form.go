package core

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// refuseSpecForm refuses, at its two call sites: the opening or hand-back of an approval request

const SpecFormFindingsHeld = 500

const termsSlug = "terms-md"

const (
	specScopeCovered = "covered"
	specScopeList    = "list"
	specScopeNoRoot  = "no_root"
	specScopeRoot    = "root"
	specScopeOutside = "outside"
	specScopeNotSpec = "not_spec"
)

const ActRead specform.Act = "read"

type SpecForm struct {
	Roots    []string     `json:"-" dispatch:"private"`
	Origins  text.Origins `json:"-" dispatch:"private"`
	snapshot bool
}

func (f SpecForm) OnSnapshot() SpecForm {
	f.snapshot = true
	return f
}

type specScope struct {
	Scope string  `json:"-" dispatch:"private"`
	Root  *string `json:"-" dispatch:"private"`
}

func (s specScope) InScope() bool {
	return s.Scope == specScopeCovered || s.Scope == specScopeList
}

func (f SpecForm) specScopeOf(ctx context.Context, q Queryer, artifact model.Artifact) (specScope, error) {
	if len(f.Roots) == 0 {
		return specScope{Scope: specScopeNoRoot}, nil
	}
	if artifact.IssueKey == nil {
		return specScope{Scope: specScopeOutside}, nil
	}
	issue := *artifact.IssueKey
	root, err := f.nearestSpecRoot(ctx, q, &issue)
	switch {
	case err != nil:
		return specScope{}, err
	case root == "":
		return specScope{Scope: specScopeOutside}, nil
	case root == issue && artifact.Kind == "doc" && artifact.Slug == termsSlug:
		return specScope{Scope: specScopeList, Root: &root}, nil
	case root == issue:
		return specScope{Scope: specScopeRoot, Root: &root}, nil
	case artifact.Kind == "doc" && (IsSpecDocument(artifact) || DocumentPlays(artifact, model.ArtifactRoleVerification)):
		return specScope{Scope: specScopeCovered, Root: &root}, nil
	}
	return specScope{Scope: specScopeNotSpec, Root: &root}, nil
}

type SpecFormFinding struct {
	Document   string `json:"document"`
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
	specform.Finding
}

type SpecFormError struct {
	Code          string            `json:"code"`
	Error         string            `json:"error"`
	Refusal       string            `json:"refusal"`
	NextStep      string            `json:"next_step"`
	ChangesReason string            `json:"changes_reason,omitempty"`
	Findings      []SpecFormFinding `json:"findings"`
	FindingsTotal int               `json:"findings_total"`
}

type specFormTerm struct {
	Term       string `json:"term"`
	Definition string `json:"definition"`
	Document   string `json:"document"`
	Version    int    `json:"version"`
	Issue      string `json:"issue"`
}

type specFormUnread struct {
	Document   string `json:"document"`
	ArtifactID string `json:"artifact_id"`
	Issue      string `json:"issue"`
	Version    int    `json:"version"`
	Line       string `json:"line"`
	cause      string
	orders     bool
	home       specHome
}

type SpecFormList struct {
	Terms  []specFormTerm   `json:"terms"`
	Unread []specFormUnread `json:"unread"`
}

type SpecFormSummary struct {
	Root   string                `json:"root"`
	Texts  map[specform.Kind]int `json:"texts"`
	Terms  int                   `json:"terms"`
	Unread []specFormUnread      `json:"unread"`
}

type specFormDocument struct {
	artifact model.Artifact
	version  int
	specScope
	Texts      map[specform.Kind]int `json:"-" dispatch:"private"`
	Findings   []SpecFormFinding     `json:"-" dispatch:"private"`
	List       SpecFormList          `json:"-" dispatch:"private"`
	unreadable *SpecFormFinding
}

type specFormResult struct {
	Documents []specFormDocument `json:"-" dispatch:"private"`
}

func (r specFormResult) refusing() []SpecFormFinding {
	var findings []SpecFormFinding
	for _, document := range r.Documents {
		if document.InScope() {
			findings = append(findings, document.Findings...)
		}
	}
	return findings
}

func (r specFormResult) unread() []specFormUnread {
	type version struct {
		artifactID string
		version    int
		orders     bool
	}
	var lists [][]specFormUnread
	total := 0
	for _, document := range r.Documents {
		if document.InScope() {
			lists = append(lists, document.List.Unread)
			total += len(document.List.Unread)
		}
	}
	unread := make([]specFormUnread, 0, total)
	kept := make(map[version]bool, total)
	for _, list := range lists {
		for _, each := range list {
			if key := (version{each.ArtifactID, each.Version, each.orders}); !kept[key] {
				kept[key] = true
				unread = append(unread, each)
			}
		}
	}
	return unread
}

func (r specFormResult) refusal(act specform.Act) *specFormRefusal {
	findings := r.refusing()
	if len(findings) == 0 {
		return nil
	}
	refusal := &specFormRefusal{act: act, findings: findings, unread: r.unread()}
	lists := "lists them all."
	if len(findings) > SpecFormFindingsHeld {
		lists = fmt.Sprintf("lists the first %d of them.", SpecFormFindingsHeld)
	}
	for _, document := range r.Documents {
		if document.artifact.ID == findings[0].ArtifactID && document.artifact.IssueKey != nil {
			refusal.more = fmt.Sprintf("dispatch spec-form --issue %s --artifact %s --version %d %s",
				*document.artifact.IssueKey, document.artifact.Name, document.version, lists)
			refusal.moreIssue = *document.artifact.IssueKey
			break
		}
	}
	return refusal
}

func (r specFormResult) summary(artifactID string) *SpecFormSummary {
	var summary *SpecFormSummary
	for _, document := range r.Documents {
		if document.artifact.ID == artifactID && document.InScope() {
			summary = &SpecFormSummary{Root: *document.Root, Texts: map[specform.Kind]int{}, Terms: len(document.List.Terms), Unread: r.unread()}
		}
	}
	if summary == nil {
		return nil
	}
	for _, document := range r.Documents {
		if document.InScope() {
			for kind, count := range document.Texts {
				summary.Texts[kind] += count
			}
		}
	}
	return summary
}

func (r specFormResult) SummaryFor(ctx context.Context, q Queryer, artifactID string) (*SpecFormSummary, error) {
	summary := r.summary(artifactID)
	if summary == nil || !ViewerHidesRows(ctx) {
		return summary, nil
	}
	var list SpecFormList
	for _, document := range r.Documents {
		if document.artifact.ID == artifactID && document.InScope() {
			list = document.List
		}
	}
	list.Unread = summary.Unread
	root, _, held, err := SpecFormAnswerFor(ctx, q, artifactID, &summary.Root, nil, list)
	if err != nil {
		return nil, err
	}
	if root == nil {
		summary.Root = ""
	}
	summary.Terms, summary.Unread = len(held.Terms), held.Unread
	return summary, nil
}

// specFormRefusal is the error refuseSpecForm answers: writeHandlerError writes its body whole,
type specFormRefusal struct {
	act       specform.Act
	findings  []SpecFormFinding
	more      string
	moreIssue string
	unread    []specFormUnread
}

func (r *specFormRefusal) heldTo(ctx context.Context, q Queryer) (*specFormRefusal, error) {
	return r.heldFrom(ctx, q, "you")
}

func (r *specFormRefusal) heldFrom(ctx context.Context, q Queryer, reader string) (*specFormRefusal, error) {
	_, findings, list, err := specFormHeldFrom(ctx, q, "", nil, r.findings, SpecFormList{Unread: r.unread}, reader)
	if err != nil {
		return nil, err
	}
	held := *r
	held.findings, held.unread = findings, list.Unread
	if r.moreIssue != "" {
		hidden, err := HiddenIssueKeys(ctx, q, []string{r.moreIssue})
		if err != nil {
			return nil, err
		}
		if hidden[r.moreIssue] {
			held.more, held.moreIssue = "", ""
		}
	}
	return &held, nil
}

const askReaders = "some readers of this request"

func (r *specFormRefusal) heldToAskReaders(ctx context.Context, q Queryer, askID string) (*specFormRefusal, error) {
	facts, err := asks.FactsUnchecked(ctx, q, askID)
	if err != nil {
		return nil, fmt.Errorf("read the project of ask %s: %w", askID, err)
	}
	reader := model.Viewer{Restricted: true, AnyPrivate: true}
	if facts.Project != nil {
		reader.Sees = []string{*facts.Project}
	}
	return r.heldFrom(WithHeldViewer(ctx, reader), q, askReaders)
}

func (r *specFormRefusal) notes() []string {
	notes := make([]string, len(r.unread))
	for index, unread := range r.unread {
		notes[index] = unread.Line
	}
	return notes
}

func (r *specFormRefusal) plain() []specform.Finding {
	return PlainFindings(r.findings)
}

func PlainFindings(findings []SpecFormFinding) []specform.Finding {
	plain := make([]specform.Finding, len(findings))
	for index, finding := range findings {
		plain[index] = finding.Finding
	}
	return plain
}

func (r *specFormRefusal) words() specform.Words {
	return specform.Message(r.act, r.plain(), len(r.findings), r.more, r.notes()...)
}

func (r *specFormRefusal) Error() string {
	return r.words().String()
}

func (r *specFormRefusal) body(code string) SpecFormError {
	words := r.words()
	body := SpecFormError{
		Code:          code,
		Error:         words.String(),
		Refusal:       words.Refusal,
		NextStep:      words.NextStep,
		Findings:      r.findings[:min(len(r.findings), SpecFormFindingsHeld)],
		FindingsTotal: len(r.findings),
	}
	if r.act == specform.ActApproval {
		body.ChangesReason = specform.ChangesReason(r.plain(), len(r.findings), r.more, r.notes()...)
	}
	return body
}

func (f SpecForm) SpecFormOf(ctx context.Context, q Queryer, documents []model.AskApprovalDocument, act specform.Act) (specFormResult, error) {
	var result specFormResult
	if len(f.Roots) == 0 && act != ActRead {
		return result, nil
	}
	judge := &specFormJudge{
		form: f, q: q, lock: !f.snapshot && (act == specform.ActApproval || act == specform.ActParentApproval),
		skip: map[string]bool{}, approved: map[string]approvedSpec{},
		defined: map[string][]requestTerm{}, governing: map[termsUnder][]specform.Term{}, private: map[string]bool{},
	}
	for _, document := range documents {
		judge.skip[document.ArtifactID] = true
	}
	var read []*specform.Extracted
	for _, named := range documents {
		artifact, err := ArtifactMetadata(ctx, q, named.ArtifactID)
		if err != nil {
			return specFormResult{}, err
		}
		scope, err := f.specScopeOf(ctx, q, artifact)
		if err != nil {
			return specFormResult{}, err
		}
		document := specFormDocument{artifact: artifact, version: named.Version, specScope: scope}
		var extracted *specform.Extracted
		if scope.InScope() || act == ActRead {
			NoteRefusalItem(ctx, RefusalItem{Table: "artifacts", ID: artifact.ID})
			texts, err := judge.read(ctx, &document)
			if err != nil {
				return specFormResult{}, err
			}
			extracted = &texts
		}
		result.Documents = append(result.Documents, document)
		read = append(read, extracted)
	}
	for index, extracted := range read {
		if extracted != nil {
			if err := judge.judge(ctx, &result.Documents[index], *extracted); err != nil {
				return specFormResult{}, err
			}
		}
	}
	return result, nil
}

// refuseSpecForm judges documents (specFormOf) and answers the judgment, with a *specFormRefusal
func (f SpecForm) RefuseSpecForm(ctx context.Context, q Queryer, documents []model.AskApprovalDocument, act specform.Act) (specFormResult, error) {
	result, err := f.SpecFormOf(ctx, q, documents, act)
	if err != nil {
		return specFormResult{}, err
	}
	if refusal := result.refusal(act); refusal != nil {
		held, err := refusal.heldTo(ctx, q)
		if err != nil {
			return specFormResult{}, err
		}
		held.noteSources(ctx)
		return result, held
	}
	return result, nil
}

func (r *specFormRefusal) noteSources(ctx context.Context) {
	for _, finding := range r.findings {
		if finding.Source != "" {
			NoteRefusalItem(ctx, RefusalItem{Table: "artifacts", ID: finding.Source})
		}
	}
	for _, unread := range r.unread {
		NoteRefusalItem(ctx, RefusalItem{Table: "artifacts", ID: unread.ArtifactID})
	}
}

// (refuseSpecForm at ActApproval): a text of one of those documents that breaks the form refuses
func (f SpecForm) ApprovalDocuments(ctx context.Context, q Queryer, request *model.AskApproval, document model.AskApprovalDocument, state string) ([]model.AskApprovalDocument, error) {
	documents := []model.AskApprovalDocument{document}
	if request != nil {
		documents = make([]model.AskApprovalDocument, 0, len(request.Documents)+1)
		named := false
		for _, other := range request.Documents {
			if other.ArtifactID == document.ArtifactID {
				other.Version, named = document.Version, true
			}
			documents = append(documents, other)
		}
		if !named {
			documents = append(documents, document)
		}
	}
	if state == "approved" {
		if _, err := f.RefuseSpecForm(ctx, q, documents, specform.ActApproval); err != nil {
			return nil, err
		}
	}
	return documents, nil
}

func (f SpecForm) CarryBreaksForm(ctx context.Context, tx pgx.Tx, request *model.AskApproval, document model.AskApprovalDocument) (bool, error) {
	if _, resolved := ResolvedViewer(ctx, false); !resolved && len(f.Roots) != 0 {
		var err error
		ctx, err = deferredCarryViewer(ctx, tx, document)
		if err != nil {
			return false, err
		}
	}
	_, err := f.ApprovalDocuments(ctx, tx, request, document, "approved")
	var refusal *specFormRefusal
	if errors.As(err, &refusal) {
		return true, nil
	}
	return false, err
}

type specFormJudge struct {
	form           SpecForm
	q              Queryer
	lock           bool
	skip           map[string]bool
	base           *specform.Context
	namesByProject map[string][]string
	approved       map[string]approvedSpec
	defined        map[string][]requestTerm
	governing      map[termsUnder][]specform.Term
	private        map[string]bool
}

type termsUnder struct{ root, project string }

type requestTerm struct {
	project string
	specform.Term
}

func (j *specFormJudge) read(ctx context.Context, document *specFormDocument) (specform.Extracted, error) {
	markdown, declared, err := specFormMarkdown(ctx, j.q, document.artifact, document.version)
	if err != nil {
		return specform.Extracted{}, err
	}
	extracted, err := specform.ExtractStoredDocument(document.artifact.Name, document.version, markdown, declared)
	if unreadable := (*specform.UnreadableError)(nil); errors.As(err, &unreadable) {
		document.unreadable = &SpecFormFinding{
			Document: document.artifact.Name, ArtifactID: document.artifact.ID, Version: document.version, Finding: unreadable.Finding(),
		}
		return specform.Extracted{Counts: map[specform.Kind]int{}}, nil
	}
	if err != nil {
		return specform.Extracted{}, err
	}
	if document.Root != nil {
		where := listedWhere(document.artifact.Name, document.version, *document.artifact.IssueKey)
		for _, term := range extracted.Terms {
			term.Where, term.Issue, term.Source = where, *document.artifact.IssueKey, document.artifact.ID
			j.defined[*document.Root] = append(j.defined[*document.Root], requestTerm{project: document.artifact.Project, Term: term})
		}
	}
	return extracted, nil
}

func (j *specFormJudge) judge(ctx context.Context, document *specFormDocument, extracted specform.Extracted) error {
	context, err := j.baseContext(ctx, document.artifact.Project)
	if err != nil {
		return err
	}
	context.Pages = documentPages(document.artifact)
	document.List = SpecFormList{Terms: []specFormTerm{}, Unread: []specFormUnread{}}
	var (
		compared, defined []specform.Term
		refusing          []specFormUnread
	)
	if document.Root != nil {
		project := document.artifact.Project
		approved, err := j.approvedFor(ctx, *document.Root, project)
		if err != nil {
			return err
		}
		named, err := j.definedFor(ctx, *document.Root, project)
		if err != nil {
			return err
		}
		context.SystemNames = approved.systemNames(j.skip)
		for _, governing := range j.governingUnder(*document.Root, project, approved, named) {
			if governing.Source != document.artifact.ID {
				compared = append(compared, governing)
			}
		}
		for _, other := range named {
			if other.Source != document.artifact.ID {
				defined = append(defined, other)
			}
		}
		document.List = approved.read()
		refusing = approved.refusingDefinitions(j.skip)
	}
	document.Texts = extracted.Counts
	document.Findings = []SpecFormFinding{}
	if document.unreadable != nil {
		document.Findings = append(document.Findings, *document.unreadable)
		return nil
	}
	found, err := specform.Check(ctx, context, specform.Input{Texts: extracted.Texts, Proposed: extracted.Terms, List: compared, Defined: defined})
	if err != nil {
		return err
	}
	for _, finding := range found {
		document.Findings = append(document.Findings, SpecFormFinding{
			Document: document.artifact.Name, ArtifactID: document.artifact.ID, Version: document.version, Finding: finding,
		})
	}
	if len(extracted.Terms) > 0 {
		for _, unread := range refusing {
			document.Findings = append(document.Findings, SpecFormFinding{
				Document: document.artifact.Name, ArtifactID: document.artifact.ID, Version: document.version,
				Finding: specform.UnreadListFinding(unread.Document, unread.Version, unread.Issue, unread.cause),
			})
		}
	}
	return nil
}

func documentPages(artifact model.Artifact) []string {
	owner := text.DocumentOwner{Project: artifact.Project, Slug: artifact.Slug, Role: artifact.Role, Primary: artifact.Primary}
	switch {
	case artifact.IssueKey != nil:
		owner.IssueKey = *artifact.IssueKey
	case artifact.SessionID != nil:
		owner.Session = *artifact.SessionID
	}
	return text.DocumentPages(owner)
}

func (j *specFormJudge) baseContext(ctx context.Context, project string) (specform.Context, error) {
	viewer, restricted := RestrictedPersonViewer(ctx)
	if j.base == nil {
		projects := viewer.Sees
		if !restricted {
			var err error
			projects, err = SpecFormStrings(ctx, j.q, `select key from projects`)
			if err != nil {
				return specform.Context{}, fmt.Errorf("read the project keys: %w", err)
			}
		}
		j.base = &specform.Context{
			IsProjectKey: func(key string) bool { return slices.Contains(projects, key) },
			Origins:      j.form.Origins,
		}
		if !restricted {
			people, err := SpecFormStrings(ctx, j.q, `select email from people`)
			if err != nil {
				return specform.Context{}, fmt.Errorf("read the people: %w", err)
			}
			j.base.PersonNames = people
		}
	}
	base := *j.base
	if restricted {
		names, read := j.namesByProject[project]
		if !read {
			var err error
			names, err = ProjectNamedPeople(ctx, j.q, viewer, project, nil)
			if err != nil {
				return specform.Context{}, err
			}
			if j.namesByProject == nil {
				j.namesByProject = make(map[string][]string)
			}
			j.namesByProject[project] = names
		}
		base.PersonNames = names
	}
	return base, nil
}

func specFormMarkdown(ctx context.Context, q Queryer, artifact model.Artifact, version int) (string, int, error) {
	if tx, ok := q.(pgx.Tx); ok {
		if markdown, queued := docs.QueuedVersionMarkdown(ctx, tx, artifact.ID, version); queued {
			return markdown, 0, nil
		}
	}
	stored, err := versions.Text(ctx, q, artifact.ID, version)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, Errorf(apicode.VersionNotFound, "%s has no version %d", artifact.Name, version)
	}
	if err != nil {
		return "", 0, fmt.Errorf("read version %d of %s: %w", version, artifact.Name, err)
	}
	return stored.Text, stored.SchemaVersion, nil
}

func SpecFormStrings(ctx context.Context, q store.Queryer, query string) ([]string, error) {
	rows, err := q.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
