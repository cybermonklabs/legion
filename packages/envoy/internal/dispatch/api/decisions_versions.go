package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// markKeptAcrossRenderers decides waiting_review for each agent decision whose keep holds another
// sum than its text's. A keep holds the sum of the text it agreed with and the version the
// decision then stood at (decision_keeps), not the text, and that version's stored markdown holds
// the text. A renderer change (pmdoc.RendererVersion) leaves every version stored before it in its
// renderer's spelling of the document, so a decision kept before the change sums otherwise in this
// build's spelling though nobody changed it. Such a decision is kept when another renderer
// version stored the version its keep names, or none stamped it (pmdoc.OtherRenderer), that
// version's text of the decision (decisionCuts, named by its sectionKey) has the keep's sum,
// which makes it the text the keep agreed with, that text stood alone there and the decision's
// text stands alone now (decisionCut.alone), and this build reads that text as the decision's text
// now, both alone (pmdoc.FragmentReadsAs). Both sides are read by one cut (decisionCuts): the
// stored version's, and the document's as it stands (current, readDecisions); a decision whose
// heading stands in a list item, a quote or a footnote definition has no cut now. The decision
// waits for review otherwise: a version the view could not read - the parser refuses its markdown
// (storedDecisions.refused) - a version that holds no such text - the decision's heading changed
// since, or a block left the decision after that version - a decision that does not stand alone
// then or now, kept text that reads otherwise alone, and kept text or text now that holds `[^`
// (pmdoc.FragmentReadsAs) leave it waiting, as a version this renderer version stored does.
//
// Of the versions the keeps of decisions that stand alone now name, those another renderer
// version stored, or none stamped, are read in one query (otherRendererDecisionsAt), and a
// version this renderer version stored is not read, so a decisions view pays nothing for a keep
// whose version this renderer version wrote. Each version read is cut by scanStoredDecisions, and
// only a keep whose text there has the keep's sum also pays pmdoc.FragmentReadsAs. It answers
// every version it read, for the links' pass (markStaleLinks).
func (s *server) markKeptAcrossRenderers(
	ctx context.Context, artifactID string, decisions []model.Decision, keys []sectionKey,
	current documentCut,
) (map[int]storedDecisions, error) {
	// A candidate is a decision waiting for review that a keep names and that stands alone now.
	candidate := func(i int) bool {
		now, ok := current.cuts[keys[i]]
		return decisions[i].WaitingReview && decisions[i].Kept != nil && ok && now.alone
	}
	numbers := map[int]bool{}
	for i, decision := range decisions {
		if candidate(i) {
			numbers[decision.Kept.ChangedVersion] = true
		}
	}
	if len(numbers) == 0 {
		return nil, nil
	}
	versions, err := s.otherRendererDecisionsAt(ctx, artifactID, sortedNumbers(numbers), current)
	if err != nil {
		return nil, err
	}
	for i := range decisions {
		decision := &decisions[i]
		if !candidate(i) {
			continue
		}
		version, read := versions[decision.Kept.ChangedVersion]
		if !read {
			continue
		}
		kept, held := version.decisions[keys[i]]
		if held && kept.alone && kept.sum == decision.Kept.TextSHA256 && pmdoc.FragmentReadsAs(kept.text, decision.Text) {
			decision.WaitingReview = false
		}
	}
	return versions, nil
}

// storedDecisions is one stored version's decisions, cut from its markdown (decisionCuts), and
// whether another renderer version stored that markdown or none stamped it (pmdoc.OtherRenderer):
// such a version may spell a decision otherwise than this build does though its tree is the same.
// refused is whether the parser refuses that markdown, which gives no decisions and makes it a
// version the view could not read, as one the document does not hold, to the keeps' pass and to
// the links' pass alike (markKeptAcrossRenderers, markStaleLinks). It is kept rather than left
// out, so the links' pass reads no version again that the keeps' pass read.
type storedDecisions struct {
	otherRenderer bool
	refused       bool
	decisions     map[sectionKey]decisionCut
}

// holds reports whether this version holds now, the text of the decision key as the document
// stands: its text of that decision has now's sum, or, for a version of another renderer version,
// both texts stand alone (decisionCut.alone) and this build reads its text of that decision as
// now's text, both alone (pmdoc.FragmentReadsAs), which a text that holds `[^` on either side does
// not. Only a version of another renderer version whose sum differs pays pmdoc.FragmentReadsAs. A
// version that gives the decision no text holds none of it.
func (v storedDecisions) holds(key sectionKey, now decisionCut) bool {
	stored, ok := v.decisions[key]
	return ok && (stored.sum == now.sum || v.otherRenderer && stored.alone && now.alone && pmdoc.FragmentReadsAs(stored.text, now.text))
}

// storedDecisionsQuery reads the number, renderer version, text (versions.TextOf, the empty text
// for a file version) and declared schema version (versions.SchemaVersionOf, 0 for none) of the
// named versions of a document, the columns scanStoredDecisions scans in that order.
var storedDecisionsQuery = `
	select number, renderer_version, coalesce(` + versions.TextOf("") + `, ''), coalesce(` + versions.SchemaVersionOf("") + `, 0)
	from artifact_versions
	where artifact_id = $1::uuid and number = any($2::int[])`

// storedDecisionsAt is each named version's decisions, each one's text and its sum: the version's
// own stored markdown, cut by the same rule as the document as it stands, read beside the
// renderer version that stored it. A version in keepsRead, which the keeps' pass read
// (markKeptAcrossRenderers), is taken from there, and only the others are read, in one query
// (scanStoredDecisions).
func (s *server) storedDecisionsAt(
	ctx context.Context, artifactID string, numbers []int, current documentCut, keepsRead map[int]storedDecisions,
) (map[int]storedDecisions, error) {
	decisions := make(map[int]storedDecisions, len(numbers))
	var unread []int
	for _, number := range numbers {
		if version, ok := keepsRead[number]; ok {
			decisions[number] = version
		} else {
			unread = append(unread, number)
		}
	}
	if len(unread) == 0 {
		return decisions, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, storedDecisionsQuery, artifactID, unread)
	if err != nil {
		return nil, err
	}
	if err := scanStoredDecisions(artifactID, rows, current, decisions); err != nil {
		return nil, err
	}
	return decisions, nil
}

// otherRendererDecisionsAt is storedDecisionsAt for those of the named versions another renderer
// version stored or none stamped (pmdoc.OtherRenderer), the only versions that may spell a
// decision otherwise than this build does: a version this renderer version stored is not read.
// Its rows are cut as storedDecisionsAt's are (scanStoredDecisions).
func (s *server) otherRendererDecisionsAt(
	ctx context.Context, artifactID string, numbers []int, current documentCut,
) (map[int]storedDecisions, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, storedDecisionsQuery+`
		and renderer_version is distinct from $3`, artifactID, numbers, pmdoc.RendererVersion)
	if err != nil {
		return nil, err
	}
	decisions := map[int]storedDecisions{}
	if err := scanStoredDecisions(artifactID, rows, current, decisions); err != nil {
		return nil, err
	}
	return decisions, nil
}

// scanStoredDecisions reads rows of versions' number, renderer_version, markdown and declared
// schema version (storedDecisionsQuery), every row, and closes them before it cuts any
// (pgx.CollectRows), so no parse runs while the query holds a pool connection. It then puts each
// version's decisions into decisions, its markdown cut by decisionCuts: a version whose markdown
// is current's, the document's as it stands, takes current's cut rather than a second parse of
// the same markdown, and every other takes the cut the process keeps for that version of
// artifactID (documentCuts), which parses its markdown only where none is kept. So a view parses
// each version it reads at most once, and none whose cut is kept. A version whose markdown the
// parser refuses is marked refused (storedDecisions.refused) rather than read as a version that
// holds no decision's text, and so is a version that declares a schema version this build does
// not read (pmdoc.AdmitDeclared), before any cut of it is read or made.
func scanStoredDecisions(artifactID string, rows pgx.Rows, current documentCut, decisions map[int]storedDecisions) error {
	type storedVersion struct {
		number   int
		stamp    *int
		markdown string
		declared int
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedVersion, error) {
		var version storedVersion
		err := row.Scan(&version.number, &version.stamp, &version.markdown, &version.declared)
		return version, err
	})
	if err != nil {
		return err
	}
	for _, version := range stored {
		if pmdoc.AdmitDeclared(version.declared) != nil {
			decisions[version.number] = storedDecisions{otherRenderer: pmdoc.OtherRenderer(version.stamp), refused: true}
			continue
		}
		cut := current
		if version.markdown != current.markdown {
			cut = documentCuts.cut(documentCutKey{artifactID: artifactID, number: version.number}, version.markdown)
		}
		decisions[version.number] = storedDecisions{
			otherRenderer: pmdoc.OtherRenderer(version.stamp), refused: !cut.read, decisions: cut.cuts,
		}
	}
	return nil
}
