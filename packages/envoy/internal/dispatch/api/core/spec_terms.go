package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func (j *specFormJudge) approvedFor(ctx context.Context, root, project string) (approvedSpec, error) {
	approved, err := j.approvedUnder(ctx, root)
	if err != nil {
		return approvedSpec{}, err
	}
	approved = approved.countedFor(project)
	if len(approved.gone) > 0 {
		return approvedSpec{}, approved.gone[0].refusal(ctx, j.q)
	}
	return approved, nil
}

func (j *specFormJudge) approvedUnder(ctx context.Context, root string) (approvedSpec, error) {
	if approved, read := j.approved[root]; read {
		return approved, nil
	}
	if j.lock {
		if err := lockSpecTerms(ctx, j.q, root); err != nil {
			return approvedSpec{}, err
		}
	}
	var approved approvedSpec
	err := store.AsOwnerIn(ctx, j.q, store.OwnerJudgesSpecForm, func(q store.Queryer) error {
		var err error
		approved, err = j.form.approvedSpecTexts(ctx, q, root)
		return err
	})
	if err != nil {
		return approvedSpec{}, err
	}
	j.approved[root] = approved
	return approved, nil
}

type specHome struct {
	project string
	private bool
}

func (h specHome) countsFor(project string) bool { return !h.private || h.project == project }

type goneApproval struct {
	home     specHome
	document approvedSpecDocument
}

func (g goneApproval) refusal(ctx context.Context, q store.Queryer) error {
	hidden, err := HiddenIssueKeys(ctx, q, []string{g.document.issue})
	if err != nil {
		return err
	}
	if hidden[g.document.issue] {
		return Errorf(apicode.VersionNotFound, "the approved version of a document under the root that you may not read is gone. "+
			"Ask a person who may read that document to approve a new version of it")
	}
	NoteRefusalItem(ctx, RefusalItem{Table: "artifacts", ID: g.document.id})
	return Errorf(apicode.VersionNotFound, "%s has no version %d", g.document.name, g.document.version)
}

func lockSpecTerms(ctx context.Context, q Queryer, root string) error {
	if err := store.ExecLockWait(ctx, q, `select pg_advisory_xact_lock(hashtext('spec-terms:' || $1))`, root); err != nil {
		return fmt.Errorf("lock the list of terms of %s: %w", root, err)
	}
	return nil
}

type approvedSpec struct {
	names       []approvedName
	definitions [][]approvedTerm
	unread      []specFormUnread
	gone        []goneApproval
}

type approvedName struct {
	artifactID, name string
	home             specHome
}

type approvedTerm struct {
	artifactID string
	home       specHome
	specFormTerm
}

func (a approvedSpec) countedFor(project string) approvedSpec {
	counted := approvedSpec{unread: []specFormUnread{}}
	for _, name := range a.names {
		if name.home.countsFor(project) {
			counted.names = append(counted.names, name)
		}
	}
	for _, definitions := range a.definitions {
		var held []approvedTerm
		for _, definition := range definitions {
			if definition.home.countsFor(project) {
				held = append(held, definition)
			}
		}
		if len(held) > 0 {
			counted.definitions = append(counted.definitions, held)
		}
	}
	for _, unread := range a.unread {
		if unread.home.countsFor(project) {
			counted.unread = append(counted.unread, unread)
		}
	}
	for _, gone := range a.gone {
		if gone.home.countsFor(project) {
			counted.gone = append(counted.gone, gone)
		}
	}
	return counted
}

func (a approvedSpec) systemNames(skip map[string]bool) []string {
	var names []string
	for _, name := range a.names {
		if !skip[name.artifactID] {
			names = append(names, name.name)
		}
	}
	return names
}

func (a approvedSpec) refusingDefinitions(skip map[string]bool) []specFormUnread {
	var refusing []specFormUnread
	for _, each := range a.unread {
		if !skip[each.ArtifactID] && !each.orders {
			refusing = append(refusing, each)
		}
	}
	return refusing
}

func (a approvedSpec) read() SpecFormList {
	read := SpecFormList{Terms: make([]specFormTerm, len(a.definitions)), Unread: slices.Clip(a.unread)}
	for index, definitions := range a.definitions {
		read.Terms[index] = definitions[0].specFormTerm
	}
	return read
}

func listedWhere(document string, version int, issue string) string {
	return fmt.Sprintf("%s version %d of %s", document, version, issue)
}

var approvedSpecTextsQuery = `
		select covered.id::text, covered.name, covered.issue_key, covered.slug, covered.created_at,
			coalesce(covered.project_key, ''), coalesce(home.visibility = 'private', false),
			approved.version, approved.number, approved.markdown, approved.declared
		from artifacts covered
		left join public.projects home on home.key = covered.project_key
		cross join lateral (
			select latest.version, stored.number, coalesce(` + versions.TextOf("stored") + `, '') as markdown,
				coalesce(` + versions.SchemaVersionOf("stored") + `, 0) as declared
			from (
				select artifact_reviews.version from artifact_reviews
				where artifact_reviews.artifact_id = covered.id and artifact_reviews.state = 'approved'
				  and artifact_reviews.kind = '` + docs.ReviewKindPerson + `'
				order by ` + docs.ReviewOrder + `
				limit 1
			) latest
			left join artifact_versions stored on stored.artifact_id = covered.id and stored.number = latest.version
		) approved
		where covered.kind = 'doc'
		  and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = covered.id and deletion.deleted_at is not null) and (
			(covered.issue_key = any($1::text[]) and (covered.is_primary or ` + inboxsql.DocumentRolePredicate("covered", model.ArtifactRoleVerification) + `))
			or (covered.issue_key = $2 and covered.slug = $3)
		)
		order by covered.issue_key, covered.id
	`

func (f SpecForm) approvedSpecTexts(ctx context.Context, q store.Queryer, root string) (approvedSpec, error) {
	issues, err := refs.IssueDescendants(ctx, q, EveryReader, root)
	if err != nil {
		return approvedSpec{}, fmt.Errorf("read the issues under %s: %w", root, err)
	}
	for _, inner := range f.Roots {
		if inner == root || !slices.Contains(issues, inner) {
			continue
		}
		below, err := refs.IssueDescendants(ctx, q, EveryReader, inner)
		if err != nil {
			return approvedSpec{}, fmt.Errorf("read the issues under %s: %w", inner, err)
		}
		issues = slices.DeleteFunc(issues, func(issue string) bool { return issue == inner || slices.Contains(below, issue) })
	}
	rows, err := q.Query(ctx, approvedSpecTextsQuery, issues, root, termsSlug)
	if err != nil {
		return approvedSpec{}, fmt.Errorf("read the approved documents under %s: %w", root, err)
	}
	type approvedVersion struct {
		document approvedSpecDocument
		stored   *int
		markdown string
		declared int
	}
	approvedVersions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (approvedVersion, error) {
		var each approvedVersion
		document := &each.document
		err := row.Scan(&document.id, &document.name, &document.issue, &document.slug, &document.createdAt, &document.home.project, &document.home.private, &document.version, &each.stored, &each.markdown, &each.declared)
		return each, err
	})
	if err != nil {
		return approvedSpec{}, fmt.Errorf("read the approved documents under %s: %w", root, err)
	}
	var (
		approved  = approvedSpec{unread: []specFormUnread{}}
		documents []approvedSpecDocument
	)
	for _, each := range approvedVersions {
		document := each.document
		if each.stored == nil {
			approved.gone = append(approved.gone, goneApproval{home: document.home, document: document})
			continue
		}
		extracted, err := specform.ExtractStoredDocument(document.name, document.version, each.markdown, each.declared)
		if unreadable := (*specform.UnreadableError)(nil); errors.As(err, &unreadable) {
			approved.unread = append(approved.unread, unreadApproved(document, document.version, err, false))
			continue
		}
		if err != nil {
			return approvedSpec{}, err
		}
		for _, text := range extracted.Texts {
			if text.Kind == specform.KindName {
				approved.names = append(approved.names, approvedName{artifactID: document.id, name: text.Body, home: document.home})
			}
		}
		document.terms, document.termsMd = extracted.Terms, document.issue == root && document.slug == termsSlug
		documents = append(documents, document)
	}
	definers, keys := definersOf(documents)
	joins, older, err := definitionJoins(ctx, q, root, f.Roots, documents, contestedOf(documents, definers, keys))
	if err != nil {
		return approvedSpec{}, err
	}
	approved.unread = append(approved.unread, older...)
	approved.definitions = orderDefinitions(documents, definers, keys, joins)
	return approved, nil
}

type definer struct {
	document int
	term     specform.Term
}

func definersOf(documents []approvedSpecDocument) (map[string][]definer, []string) {
	definers := map[string][]definer{}
	var keys []string
	for index, document := range documents {
		for _, term := range document.terms {
			key := specform.TermKey(term.Name)
			held := definers[key]
			if len(held) > 0 && held[len(held)-1].document == index {
				continue
			}
			if len(held) == 0 {
				keys = append(keys, key)
			}
			definers[key] = append(held, definer{document: index, term: term})
		}
	}
	return definers, keys
}

func contestedOf(documents []approvedSpecDocument, definers map[string][]definer, keys []string) map[int][]string {
	contested := map[int][]string{}
	for _, key := range keys {
		others := slices.DeleteFunc(slices.Clone(definers[key]), func(d definer) bool { return documents[d.document].termsMd })
		if len(others) > 1 {
			for _, d := range others {
				contested[d.document] = append(contested[d.document], key)
			}
		}
	}
	return contested
}

func orderDefinitions(documents []approvedSpecDocument, definers map[string][]definer, keys []string, joins map[definitionOf]joinOrder) [][]approvedTerm {
	ordered := make([][]approvedTerm, 0, len(keys))
	for _, key := range keys {
		held := slices.Clone(definers[key])
		slices.SortFunc(held, func(a, b definer) int {
			if aTerms, bTerms := documents[a.document].termsMd, documents[b.document].termsMd; aTerms != bTerms {
				if aTerms {
					return -1
				}
				return 1
			}
			aJoin, bJoin := joins[definitionOf{a.document, key}], joins[definitionOf{b.document, key}]
			aDocument, bDocument := documents[a.document], documents[b.document]
			return cmp.Or(aJoin.joined().compare(bJoin.joined()), aJoin.approved.compare(bJoin.approved),
				aDocument.createdAt.Compare(bDocument.createdAt), strings.Compare(aDocument.id, bDocument.id))
		})
		definitions := make([]approvedTerm, len(held))
		for index, d := range held {
			document := documents[d.document]
			definitions[index] = approvedTerm{artifactID: document.id, home: document.home, specFormTerm: specFormTerm{
				Term: d.term.Name, Definition: d.term.Definition, Document: document.name, Version: document.version, Issue: document.issue,
			}}
		}
		ordered = append(ordered, definitions)
	}
	slices.SortStableFunc(ordered, func(a, b []approvedTerm) int {
		return strings.Compare(strings.ToLower(a[0].Term), strings.ToLower(b[0].Term))
	})
	return ordered
}

func unreadApproved(document approvedSpecDocument, version int, err error, older bool) specFormUnread {
	slog.Warn("dispatch: the form of The Spec compares no text with an approved version that it cannot read",
		"artifact", document.id, "document", document.name, "issue", document.issue, "version", version, "older", older, "error", docs.LoggedError(err))
	cause := err.Error()
	if unreadable := (*specform.UnreadableError)(nil); errors.As(err, &unreadable) {
		cause = unreadable.Err.Error()
	}
	line := specform.UnreadLine(document.name, version, document.issue)
	if older {
		line = specform.UnreadOlderLine(document.name, version, document.issue)
	}
	return specFormUnread{
		Document: document.name, ArtifactID: document.id, Issue: document.issue, Version: version,
		Line: line, cause: cause, orders: older, home: document.home,
	}
}

type approvedSpecDocument struct {
	id, name, issue, slug string
	home                  specHome
	createdAt             time.Time
	version               int
	terms                 []specform.Term
	termsMd               bool
}

type moment struct {
	event int64
	at    time.Time
}

func (m moment) compare(other moment) int {
	return cmp.Or(cmp.Compare(m.event, other.event), m.at.Compare(other.at))
}

type joinOrder struct {
	approved moment
	arrived  *moment
}

func (o joinOrder) joined() moment {
	if o.arrived != nil && o.arrived.compare(o.approved) > 0 {
		return *o.arrived
	}
	return o.approved
}

type definitionOf struct {
	document int
	key      string
}

var definitionJoinsQuery = `
	with approved as (
		select artifact_id, version, event_seq, created_at,
			row_number() over (partition by artifact_id order by ` + docs.ReviewOrder + `) as newest,
			row_number() over (partition by artifact_id, version order by ` + docs.ReviewOrder + `) as of_version
		from artifact_reviews
		where artifact_id = any($1::uuid[]) and state = 'approved'
		  and kind = '` + docs.ReviewKindPerson + `'
	)
	select ap.artifact_id::text, ap.version, coalesce(e.id, 0), ap.created_at,
		case when ap.version <> latest.version and ap.of_version = 1 then coalesce(` + versions.TextOf("v") + `, '') end,
		coalesce(` + versions.SchemaVersionOf("v") + `, 0)
	from approved ap
	join unnest($1::uuid[], $2::int[]) as latest(id, version) on latest.id = ap.artifact_id
	join artifacts a on a.id = ap.artifact_id
	left join events e on e.issue_key = a.issue_key and e.seq = ap.event_seq
	left join artifact_versions v on v.artifact_id = ap.artifact_id and v.number = ap.version
	order by ap.artifact_id, ap.newest
`

func definitionJoins(ctx context.Context, q store.Queryer, root string, roots []string, documents []approvedSpecDocument, contested map[int][]string) (map[definitionOf]joinOrder, []specFormUnread, error) {
	joins := map[definitionOf]joinOrder{}
	if len(contested) == 0 {
		return joins, nil, nil
	}
	var (
		ids     = make([]string, 0, len(contested))
		numbers = make([]int, 0, len(contested))
		moved   []string
		unread  []specFormUnread
	)
	byID := make(map[string]approvedSpecDocument, len(contested))
	queued := make(map[string]bool, len(contested))
	for index := range contested {
		document := documents[index]
		ids = append(ids, document.id)
		numbers = append(numbers, document.version)
		byID[document.id] = document
		if issue := document.issue; issue != root && !queued[issue] {
			queued[issue] = true
			moved = append(moved, issue)
		}
	}
	type approval struct {
		version int
		at      moment
	}
	approvals := map[string][]approval{}
	held := map[string]map[int]map[string]bool{}
	rows, err := q.Query(ctx, definitionJoinsQuery, ids, numbers)
	if err != nil {
		return nil, nil, fmt.Errorf("read the approved versions of %d covered documents: %w", len(ids), err)
	}
	var (
		id         string
		one        approval
		event      int64
		approvedAt time.Time
		markdown   *string
		declared   int
	)
	if _, err := pgx.ForEachRow(rows, []any{&id, &one.version, &event, &approvedAt, &markdown, &declared}, func() error {
		one.at = moment{event: event}
		if event == 0 {
			one.at = moment{at: approvedAt}
		}
		approvals[id] = append(approvals[id], one)
		if markdown != nil {
			extracted, err := specform.ExtractStoredDocument(byID[id].name, one.version, *markdown, declared)
			if unreadable := (*specform.UnreadableError)(nil); errors.As(err, &unreadable) {
				unread = append(unread, unreadApproved(byID[id], one.version, err, true))
				return nil
			}
			if err != nil {
				return err
			}
			if held[id] == nil {
				held[id] = map[int]map[string]bool{}
			}
			held[id][one.version] = termKeys(extracted.Terms)
		}
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("read the approved versions of %d covered documents: %w", len(ids), err)
	}
	history, err := readParentHistory(ctx, q, moved)
	if err != nil {
		return nil, nil, err
	}
	for index, keys := range contested {
		document := documents[index]
		latest := termKeys(document.terms)
		holds := func(version int, key string) bool {
			if version == document.version {
				return latest[key]
			}
			return held[document.id][version][key]
		}
		var arrived *moment
		if event, ok := history.arrival(document.issue, root, roots); ok {
			arrived = &moment{event: event}
		}
		list := approvals[document.id]
		for _, key := range keys {
			order := joinOrder{arrived: arrived}
			for at := 0; at < len(list) && holds(list[at].version, key); at++ {
				order.approved = list[at].at
			}
			joins[definitionOf{index, key}] = order
		}
	}
	return joins, unread, nil
}

func termKeys(terms []specform.Term) map[string]bool {
	keys := make(map[string]bool, len(terms))
	for _, term := range terms {
		keys[specform.TermKey(term.Name)] = true
	}
	return keys
}

func (j *specFormJudge) definedFor(ctx context.Context, root, project string) ([]specform.Term, error) {
	var counted []specform.Term
	for _, defined := range j.defined[root] {
		if defined.project != project {
			private, err := j.privateProject(ctx, defined.project)
			if err != nil {
				return nil, err
			}
			if private {
				continue
			}
		}
		counted = append(counted, defined.Term)
	}
	return counted, nil
}

func (j *specFormJudge) privateProject(ctx context.Context, project string) (bool, error) {
	if private, read := j.private[project]; read {
		return private, nil
	}
	var private bool
	if err := store.AsOwnerIn(ctx, j.q, store.OwnerJudgesSpecForm, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select visibility = 'private' from public.projects where key = $1`, project).Scan(&private)
	}); err != nil {
		return false, fmt.Errorf("read whether project %s is private: %w", project, err)
	}
	j.private[project] = private
	return private, nil
}

func (j *specFormJudge) governingUnder(root, project string, approved approvedSpec, defined []specform.Term) []specform.Term {
	under := termsUnder{root: root, project: project}
	if governing, made := j.governing[under]; made {
		return governing
	}
	named := map[string][]specform.Term{}
	var keys []string
	for _, term := range defined {
		key := specform.TermKey(term.Name)
		if _, seen := named[key]; !seen {
			keys = append(keys, key)
		}
		named[key] = append(named[key], term)
	}
	governing := []specform.Term{}
	listed := make(map[string]bool, len(approved.definitions))
	for _, definitions := range approved.definitions {
		key := specform.TermKey(definitions[0].Term)
		listed[key] = true
		if first, ok := firstGoverning(definitions, named[key], j.skip); ok {
			governing = append(governing, first)
		} else if len(named[key]) > 0 {
			governing = append(governing, named[key][0])
		}
	}
	for _, key := range keys {
		if !listed[key] {
			governing = append(governing, named[key][0])
		}
	}
	j.governing[under] = governing
	return governing
}

func firstGoverning(definitions []approvedTerm, named []specform.Term, skip map[string]bool) (specform.Term, bool) {
	for _, definition := range definitions {
		if !skip[definition.artifactID] {
			return specform.Term{
				Name: definition.Term, Definition: definition.Definition, Where: listedWhere(definition.Document, definition.Version, definition.Issue),
				Issue: definition.Issue, Source: definition.artifactID,
			}, true
		}
		if at := slices.IndexFunc(named, func(term specform.Term) bool { return term.Source == definition.artifactID }); at >= 0 {
			return named[at], true
		}
	}
	return specform.Term{}, false
}

func (f SpecForm) lockSpecTermsOfMove(ctx context.Context, tx pgx.Tx, before, after *string) error {
	if len(f.Roots) == 0 {
		return nil
	}
	left, err := f.nearestSpecRoot(ctx, tx, before)
	if err != nil {
		return err
	}
	joined, err := f.nearestSpecRoot(ctx, tx, after)
	if err != nil || joined == "" || joined == left {
		return err
	}
	return lockSpecTerms(ctx, tx, joined)
}

func (f SpecForm) nearestSpecRoot(ctx context.Context, q Queryer, parent *string) (string, error) {
	if parent == nil {
		return "", nil
	}
	if slices.Contains(f.Roots, *parent) {
		return *parent, nil
	}
	ancestors, err := refs.IssueAncestors(ctx, q, *parent)
	if err != nil {
		return "", fmt.Errorf("read the ancestors of %s: %w", *parent, err)
	}
	for _, ancestor := range ancestors {
		if slices.Contains(f.Roots, ancestor) {
			return ancestor, nil
		}
	}
	return "", nil
}
