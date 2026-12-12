package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// CloseSourceReader reads a complete Dispatch observation and its bounded source. It runs only
// after the selector's read-only transaction has ended. reading, when non-nil, is an original
// ListedIssue or ObservedIssue, never a row reconstructed from the mirror. Otherwise the reader
// fetches IssueRow. One EventsAfter(recorded.Key, 0) walk must establish the newest positive
// status change at or below V, or explicitly certify a complete interval with no status change,
// and every link change in (recorded.LastDispatchSeq, V], even for a detail with known links.
// An unreadable link or incomplete history returns an error. LinksAfter names that recorded
// sequence. The callback grants no movement or person-confirmation authority.
// The daemon supplies this reader using its ordinary source and link recovery helpers.
type CloseSourceReader func(ctx context.Context, recorded record.Issue, reading *intake.DispatchIssue) (*intake.ReadingSource, error)

type closeReadingsKey struct{}
type factClosePreparationKey struct{}
type summaryClosePreparationKey struct{}

// WithCloseReadings supplies complete readings already acquired for a tick or boot. It performs
// no reads and preserves the outer fact and launch totals. The caller must not mutate readings
// after passing the context to ApplyFact.
func WithCloseReadings(ctx context.Context, readings map[string]intake.DispatchIssue) context.Context {
	return context.WithValue(ctx, closeReadingsKey{}, readings)
}

// closeScope fences the identity and recorded ancestry of an affected issue. Link ownership is
// not frozen: the closing fact itself can transfer it. Consumption recomputes the affected set.
type closeScope struct {
	tree, parent, handedOver, repo string
	generation, treeGeneration     uint64
}

func closeScopeOf(issue record.Issue) closeScope {
	return closeScope{tree: issue.Tree, parent: intake.ParentKey(issue.Parent), handedOver: issue.HandedOverFrom, repo: issue.Repo,
		generation: issue.Generation, treeGeneration: issue.TreeRun()}
}

type preparedClose struct {
	before record.Issue
	links  []record.PullRequestLink
	// inPlace marks a close on the member's checks or its merge, which a lingering tree writes
	// where the member stands, with no leave (closeLeaves), unlike a departure Dispatch shows.
	inPlace bool
	source  *intake.ReadingSource
	err     error
}

type closePreparation struct {
	issues map[string]preparedClose
	scopes map[string]closeScope
}

// PrepareCloseSummaries prepares an ordered batch that a non-boot reconcile or a held-summary
// release will apply later. readings may include complete rows of ancestors omitted from the
// batch. It neither applies summaries nor replaces the outer appliedFact or its launch reads.
// Admission must fence its held target, keys, stamps and summaries before nested Engine.Apply;
// if that snapshot changed it calls WithoutSummaryClosePreparation on that transaction's context.
//
// A listing first prepares the ordinary provenance of done/backlog/icebox/triage departures:
// those rows are not pending non-done close-source candidates, and their actual actors and
// positive movement sequences decide whether they depart at all. It passes those authoritative
// facts here in application order with the remaining summaries, before calling listedWrite for
// any nondeparture. Selected sources (including their original errors) then replace that row's
// after-L walk; nonselected rows retain the ordinary listing read bound. Actual application
// retains its normal parents-first order.
func (e *Engine) PrepareCloseSummaries(ctx context.Context, pool store.TxPool, summaries []intake.DispatchIssue,
	readings map[string]intake.DispatchIssue) context.Context {
	facts := make([]intake.Fact, len(summaries))
	for i := range summaries {
		facts[i] = summaries[i]
	}
	return context.WithValue(ctx, summaryClosePreparationKey{}, e.prepareCloses(ctx, pool, facts, readings, true))
}

// WithoutSummaryClosePreparation discards only a held/listed batch's preparation. In particular,
// the original position fact, its launch totals and ordinary fact preparation remain intact.
func WithoutSummaryClosePreparation(ctx context.Context) context.Context {
	return context.WithValue(ctx, summaryClosePreparationKey{}, (*closePreparation)(nil))
}

// PreparedCloseSource is the source already read for a prospective close in this context. A
// listing reuses it instead of walking history a second time after L. found remains true on a
// failed read; err retains the original wrapped Dispatch error for the listing's omission and
// retry rules. The returned source and its slices must not be modified.
func PreparedCloseSource(ctx context.Context, key string) (source *intake.ReadingSource, found bool, err error) {
	prepared, found := closePreparedFor(ctx, key)
	return prepared.source, found, prepared.err
}

// closePreparations is each close preparation the context carries that prepared anything: a listed
// or held batch's (PrepareCloseSummaries) before the fact's own (ReadFact).
func closePreparations(ctx context.Context) []*closePreparation {
	preparations := make([]*closePreparation, 0, 2)
	for _, value := range []any{ctx.Value(summaryClosePreparationKey{}), ctx.Value(factClosePreparationKey{})} {
		if preparation, _ := value.(*closePreparation); preparation != nil {
			preparations = append(preparations, preparation)
		}
	}
	return preparations
}

// closePreparedFor is key's prepared close in the first of closePreparations that holds one.
func closePreparedFor(ctx context.Context, key string) (preparedClose, bool) {
	for _, preparation := range closePreparations(ctx) {
		if prepared, ok := preparation.issues[key]; ok {
			return prepared, true
		}
	}
	return preparedClose{}, false
}

func (e *Engine) prepareCloses(ctx context.Context, pool store.TxPool, facts []intake.Fact,
	readings map[string]intake.DispatchIssue, summaries bool) *closePreparation {
	// A batch prepares only where a fact of it can reach a member's close (closeProjectorOf), so a
	// fact that cannot, a check's wake or bound or a defect's report among them, reads nothing.
	if !slices.ContainsFunc(facts, func(fact intake.Fact) bool { return closeProjectorOf(fact) != nil }) {
		return nil
	}
	preparation := &closePreparation{issues: map[string]preparedClose{}, scopes: map[string]closeScope{}}
	projection := newCloseProjection(e)
	if summaries {
		// Reconcile mirrors its bounded snapshot before applying any summary.
		for _, fact := range facts {
			if summary, ok := fact.(intake.DispatchIssue); ok {
				projection.observed[summary.Key] = intake.IssueStatus{Key: summary.Key, Status: summary.Status, Seq: summary.Seq}
			}
		}
	}
	selectMore := func(project func(context.Context, pgx.Tx) error) bool {
		_, err := store.ReadOnly(ctx, pool, "select the members this fact can close", func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
			if err := project(ctx, tx); err != nil {
				return struct{}{}, err
			}
			return struct{}{}, projection.collect(ctx, tx, preparation)
		})
		if err != nil {
			e.log.Warn("workflow: the prospective closes could not be prepared; a newer reading will hold its parent", "error", err)
		}
		return err == nil
	}
	read := map[string]bool{}
	for _, fact := range facts {
		if !selectMore(func(ctx context.Context, tx pgx.Tx) error { return projection.project(ctx, tx, fact) }) {
			return preparation
		}
		for {
			var pending []string
			for key := range preparation.issues {
				if !read[key] {
					pending = append(pending, key)
				}
			}
			if len(pending) == 0 {
				if len(projection.actions) == 0 {
					break
				}
				if !selectMore(projection.nextCloseAction) {
					return preparation
				}
				continue
			}
			slices.Sort(pending)
			for _, key := range pending {
				read[key] = true
				prepared := preparation.issues[key]
				var reading *intake.DispatchIssue
				if original, ok := readings[key]; ok {
					reading = &original
				}
				// Every selector transaction has ended before this network callback.
				var err error
				if e.cfg.ReadCloseSource == nil {
					err = fmt.Errorf("no close source reader is configured")
				} else {
					prepared.source, err = e.cfg.ReadCloseSource(ctx, prepared.before, reading)
				}
				if err != nil {
					e.log.Warn("workflow: the source of a prospective close could not be read; its newer reading will hold its parent", "issue", key, "error", err)
					prepared.source = nil
				}
				prepared.err = err
				preparation.issues[key] = prepared
				if prepared.source != nil && !selectMore(func(ctx context.Context, tx pgx.Tx) error {
					_, err := projection.sourceLinks(ctx, tx, prepared)
					return err
				}) {
					return preparation
				}
			}
		}
		if summary, ok := fact.(intake.DispatchIssue); summaries && ok {
			if !selectMore(func(ctx context.Context, tx pgx.Tx) error { return projection.observeSummary(ctx, tx, summary) }) {
				return preparation
			}
		}
	}
	return preparation
}

const unpreparedCloseLine = "workflow: a closed member's newer reading has no valid prepared source; the reading holds its parent"

// consumeClose runs only at an actual done write: putStanding calls it only for a non-root,
// non-handed-over member's committed done, before leave can judge the ancestors and before
// Admission runs. Missing or invalid preparation does not undo that independent close. Only the
// member's own mirror row can hold a pending reading of it (ownMirror, record.ClosedMemberReading).
func (e *Engine) consumeClose(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.Issue, error) {
	mirrors, err := e.store.DispatchIssuesOf(ctx, tx, []string{issue.Key})
	if err != nil {
		return issue, err
	}
	if mirror := ownMirror(mirrors, issue.Key); !record.ClosedMemberReading(issue, mirror.Status, mirror.Seq) {
		return issue, nil
	}
	prepared, refusal, err := e.standingPreparation(ctx, tx, issue, e.store.PullRequestLinksOf)
	if err != nil {
		return issue, err
	}
	switch refusal {
	case preparationMissing:
		e.warnOnCommit(ctx, unpreparedCloseLine, "issue", issue.Key)
		return issue, nil
	case preparationLinksChanged:
		e.warnOnCommit(ctx, unpreparedCloseLine, "issue", issue.Key, "reason", "the closing member's links changed")
		return issue, nil
	case preparationSourceChanged:
		e.warnOnCommit(ctx, unpreparedCloseLine, "issue", issue.Key, "reason", "the observation or its link coverage changed")
		return issue, nil
	}
	if err := e.keepClosedReading(ctx, tx, issue.Key, *prepared.source); err != nil {
		return issue, err
	}
	current, err := e.store.Issue(ctx, tx, issue.Key)
	if err != nil || current == nil {
		return issue, err
	}
	return *current, nil
}

// preparationRefusal is why a member's prepared close does not stand in the deciding transaction
// (standingPreparation), each the reason consumeClose's line gives.
type preparationRefusal uint8

const (
	// preparationStands is a preparation that stands.
	preparationStands preparationRefusal = iota
	// preparationMissing is no preparation of the member that holds a source, or one prepared for
	// another identity or ancestry of the member (closeScope), or from a newer sequence than the
	// member's record holds now.
	preparationMissing
	// preparationLinksChanged is a set of links of the member that changed since the preparation
	// read it (closeLinksMatch).
	preparationLinksChanged
	// preparationSourceChanged is a prepared source that no longer proves the member's reading
	// (validCloseSource).
	preparationSourceChanged
)

// linksRead reads the links of an issue: the store's (record.Store.PullRequestLinksOf), or a
// projection's (closeProjection.PullRequestLinksOf).
type linksRead func(ctx context.Context, tx pgx.Tx, issue string) ([]record.PullRequestLink, error)

// standingPreparation is the prepared close of issue, the member's record as the deciding
// transaction holds it, where it still stands there, and otherwise why not, judged in this order:
// a preparation holding a source for the member's identity and ancestry at no newer sequence, the
// member's links as linksOf reads them matching the prepared ones, and the prepared source still
// proving the member's reading (validCloseSource). consumeClose reads it for the closing member
// and closeSourceScope for each member a source induces to close. It writes and logs nothing.
func (e *Engine) standingPreparation(ctx context.Context, tx pgx.Tx, issue record.Issue, linksOf linksRead) (preparedClose, preparationRefusal, error) {
	prepared, ok := closePreparedFor(ctx, issue.Key)
	if !ok || prepared.source == nil || closeScopeOf(issue) != closeScopeOf(prepared.before) ||
		issue.LastDispatchSeq < prepared.before.LastDispatchSeq {
		return prepared, preparationMissing, nil
	}
	links, err := linksOf(ctx, tx, issue.Key)
	if err != nil {
		return prepared, preparationMissing, err
	}
	matches, err := e.closeLinksMatch(ctx, tx, links, prepared.links)
	if err != nil || !matches {
		return prepared, preparationLinksChanged, err
	}
	valid, err := e.validCloseSource(ctx, tx, issue, *prepared.source)
	if err != nil || !valid {
		return prepared, preparationSourceChanged, err
	}
	return prepared, preparationStands, nil
}

// closeSourceScope re-derives the source's outgoing ownership effects in the deciding transaction.
// Any newly affected identity or newly closable pending member without eligible prepared coverage
// is inconclusive, and so is a source whose own projection collects nothing (sourceLinks), since
// its coverage is then unknown. Ownership which the fact already transferred is intentionally not
// compared.
func (e *Engine) closeSourceScope(ctx context.Context, tx pgx.Tx, issue record.Issue, source intake.ReadingSource) (bool, error) {
	p := newCloseProjection(e)
	projected := preparedClose{before: issue, source: &source}
	if prepared, ok := closePreparedFor(ctx, issue.Key); ok {
		projected.before, projected.inPlace = prepared.before, prepared.inPlace
	}
	if collected, err := p.sourceLinks(ctx, tx, projected); err != nil || !collected {
		return false, err
	}
	required := &closePreparation{issues: map[string]preparedClose{}, scopes: map[string]closeScope{}}
	visited := map[string]bool{issue.Key: true}
	for {
		if err := p.collect(ctx, tx, required); err != nil {
			return false, err
		}
		for key, scope := range required.scopes {
			// The source's own current identity has already been checked. A controller's
			// existing source may have no separate close preparation for that issue.
			if key == issue.Key {
				continue
			}
			covered := false
			for _, preparation := range closePreparations(ctx) {
				kept, ok := preparation.scopes[key]
				covered = covered || ok && kept == scope
			}
			if prepared, ok := closePreparedFor(ctx, key); ok {
				covered = covered || closeScopeOf(prepared.before) == scope
			}
			if !covered {
				return false, nil
			}
		}
		more := false
		for _, key := range slices.Sorted(maps.Keys(required.issues)) {
			if visited[key] {
				continue
			}
			visited[key], more = true, true
			if prepared, ok := closePreparedFor(ctx, key); !ok || prepared.source == nil {
				return false, nil
			}
			current, err := e.store.Issue(ctx, tx, key)
			if err != nil || current == nil {
				return false, err
			}
			prepared, refusal, err := e.standingPreparation(ctx, tx, *current, p.PullRequestLinksOf)
			if err != nil || refusal != preparationStands {
				return false, err
			}
			// An induced member whose source keeps no close of its own collects nothing more.
			if _, err := p.sourceLinks(ctx, tx, prepared); err != nil {
				return false, err
			}
		}
		if more {
			continue
		}
		if len(p.actions) == 0 {
			return true, nil
		}
		if err := p.nextCloseAction(ctx, tx); err != nil {
			return false, err
		}
	}
}

// validCloseSource says whether source still proves a reading of issue in this transaction, over
// the store's mirror (proveSource). It asks no keep verdict: a still-verifying member that another
// member's source induces to close, before its own close, and a source its reading will judge a
// reopen, still prove their reading, and the reading is judged at the member's close
// (keepClosedReading).
func (e *Engine) validCloseSource(ctx context.Context, tx pgx.Tx, issue record.Issue, source intake.ReadingSource) (bool, error) {
	proof, _, err := e.proveSource(ctx, tx, issue, source, e.store.DispatchIssuesOf, proofFirst)
	return proof == sourceProven, err
}

// ownMirror is key's own row of rows, a read of the mirror for key (record.Store.DispatchIssuesOf,
// closeProjection.closeMirrors), and the zero row where the read holds none. That read also holds
// the row of each issue key's row lists as a blocker, whose status and sequence are no reading of
// key. The zero row's sequence 0 passes no reading and stands behind no record, so it holds no
// pending reading (record.ClosedMemberReading).
func ownMirror(rows []record.DispatchIssueRow, key string) record.DispatchIssueRow {
	for _, row := range rows {
		if row.Key == key {
			return row
		}
	}
	return record.DispatchIssueRow{}
}

// recordClosedSource is the one source-consumption door into recordOwnWrite. Its ownership
// effects must be covered even when the source arrived on the tick's ordinary recovery path.
func (e *Engine) recordClosedSource(ctx context.Context, tx pgx.Tx, issue record.Issue, source intake.ReadingSource) (bool, error) {
	known, identityMatches := false, false
	current := closeScopeOf(issue)
	for _, preparation := range closePreparations(ctx) {
		if scope, ok := preparation.scopes[issue.Key]; ok {
			known = true
			// The source itself can update the observed parent. Its ancestor and link
			// effects are recomputed below; its generation and tree cannot change.
			scope.parent = current.parent
			identityMatches = identityMatches || scope == current
		}
	}
	if known && !identityMatches || source.Reading.ResolvedRepo != "" && !e.sameRepository(issue.Repo, source.Reading.ResolvedRepo) {
		e.warnOnCommit(ctx, unpreparedCloseLine, "issue", issue.Key, "reason", "the source's member identity changed")
		return false, nil
	}
	if source.Reading.LinksKnown || known {
		covered, err := e.closeSourceScope(ctx, tx, issue, source)
		if err != nil {
			return false, err
		}
		if !covered {
			e.warnOnCommit(ctx, unpreparedCloseLine, "issue", issue.Key, "reason", "the source's induced closes lack prepared coverage")
			return false, nil
		}
	}
	err := e.recordOwnWrite(ctx, tx, issue, source.Reading)
	return err == nil, err
}

// closeReadingsOf merges caller-supplied complete readings with complete sources already on a
// tick. An IssueStatus alone is deliberately insufficient to construct a complete observation.
func closeReadingsOf(ctx context.Context, fact intake.Fact) map[string]intake.DispatchIssue {
	given, _ := ctx.Value(closeReadingsKey{}).(map[string]intake.DispatchIssue)
	readings := maps.Clone(given)
	if tick, ok := fact.(intake.ControllerTick); ok {
		for _, observed := range tick.Observed {
			if observed.Source != nil {
				if readings == nil {
					readings = map[string]intake.DispatchIssue{}
				}
				readings[observed.Key] = observed.Source.Reading
			}
		}
	}
	return readings
}

// closeLinksMatch fences the closing member's own set against a concurrent link edit. A missing
// expected link is allowed only when an observation already consumed in this transaction took it
// for another prepared issue. That is a legitimate induced transfer, not a frozen ownership test.
func (e *Engine) closeLinksMatch(ctx context.Context, tx pgx.Tx, current, expected []record.PullRequestLink) (bool, error) {
	for _, link := range current {
		at := slices.IndexFunc(expected, sameLink(link))
		if at < 0 || link.Refused != expected[at].Refused || link.ClearedRead != expected[at].ClearedRead {
			return false, nil
		}
	}
	for _, link := range expected {
		if slices.ContainsFunc(current, sameLink(link)) {
			continue
		}
		holder, err := e.linkOf(ctx, tx, link.Repo, link.Number)
		if err != nil || holder == nil {
			return false, err
		}
		prepared, ok := closePreparedFor(ctx, holder.Issue)
		if !ok || prepared.source == nil || !prepared.source.Reading.LinksKnown {
			return false, nil
		}
		owner, err := e.store.Issue(ctx, tx, holder.Issue)
		if err != nil {
			return false, err
		}
		if owner == nil || owner.Phase != phase.Done || owner.Status != record.DoneStatus ||
			owner.LastDispatchSeq < prepared.source.Reading.Seq || closeScopeOf(*owner) != closeScopeOf(prepared.before) {
			return false, nil
		}
		taken := e.linksFor(*owner, prepared.source.Reading.Links)
		if !slices.ContainsFunc(taken, sameLink(link)) {
			return false, nil
		}
	}
	return true, nil
}
