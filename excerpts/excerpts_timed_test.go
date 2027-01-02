package docs

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const mostExcerptedLinks = 100_000

func init() {
	lockRows = append(lockRows, lockRow{name: "X", probe: true, cites: mostExcerptedLinks, run: (*lockHolds).excerptsOfLinks})
}

// excerptsOfLinks times the write of all excerpts of a document, none of which stands, in a transaction with no limit that
// it rolls back: in one write, and then in the parts that the server takes. Then it times the server's own steps, the mark
// of the document's excerpts as stale, and last the block-index pass of a document as large, each link to an issue of its own.
func (h *lockHolds) excerptsOfLinks(t *testing.T, run int) {
	ctx := context.Background()
	ofItsOwn := func(links int) string {
		return paragraphs(paragraphsOfSmallDocument, func(index int) string {
			text := fmt.Sprintf("Own-%05d", index)
			for link := range links {
				text += fmt.Sprintf(" CORE-%d", firstCitedIssue+index*links+link)
			}
			return text
		})
	}
	most := most(mostExcerptedLinks/paragraphsOfSmallDocument, ofItsOwn)
	for _, made := range []struct{ slug, markdown string }{
		{"shared-12", paragraphsOfLinks("Old", 12)},
		{"own-12", ofItsOwn(12)},
		{"own-26", ofItsOwn(26)},
		{fmt.Sprintf("shared-%d", most), paragraphsOfLinks("Old", most)},
		{fmt.Sprintf("own-%d", most), ofItsOwn(most)},
	} {
		document := h.indexed(t, h.service, fmt.Sprintf("excerpts-%s-%d", made.slug, run), made.markdown)
		version := h.newest(t, document)
		schema := pmdoc.ServedSchema()
		markdown, blocks, hasState, err := h.service.indexedRead(ctx, document)
		if err != nil {
			t.Fatal(err)
		}
		record, err := refs.ReadIndexedVersion(ctx, h.database.Pool, document, version)
		if err != nil {
			t.Fatal(err)
		}
		reader := refs.NewReader(ctx, h.database.Pool, record.Writer, "artifact", document, h.service.origins)
		excerpts := refs.MentionExcerpts(markdown, blocks, reader.Mentions(markdown), h.service.origins)
		owe := func() {
			h.replica(t, `update refs set excerpt_version = null, excerpt_block_id = null, excerpt_text = null where from_kind = 'artifact' and from_id = $1::text`, document)
			h.replica(t, `delete from reference_excerpt_freshness where artifact_id = $1::uuid`, document)
		}
		for again := 0; again < 6; again++ {
			parts, how := math.MaxInt32, "in one write"
			if again%2 == 1 {
				parts, how = h.service.excerptBatchSize, "in parts"
			}
			owe()
			tx, err := h.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.LockOwner(ctx, tx, store.IssueOwner(lockHoldsIssue)); err != nil {
				t.Fatal(err)
			}
			var took, longest time.Duration
			var calls int
			for more := true; more && err == nil; calls++ {
				began := time.Now()
				_, more, err = refs.RecordExcerpts(ctx, tx, document, version, excerpts, parts)
				took += time.Since(began)
				longest = max(longest, time.Since(began))
			}
			var written, all int
			if err == nil {
				err = tx.QueryRow(ctx, `select count(*) filter (where excerpt_version = $2), count(*) from refs where from_kind = 'artifact' and from_id = $1::text`, document, version).Scan(&written, &all)
			}
			if err != nil {
				t.Errorf("record the excerpts of %s: %v", made.slug, err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			say("EXCERPTS %s run %d.%d %s: %d calls took %s, the longest %s, %d excerpts, %d of %d references written",
				made.slug, run, again/2+1, how, calls, rounded(took), rounded(longest), len(excerpts), written, all)
		}
		owe()
		cut := &markdown
		if !hasState {
			cut = nil
		}
		began := time.Now()
		outcome, err := h.service.recordReconciledExcerpts(ctx, refs.ExcerptDrift{FromID: document, Version: version}, excerpts, cut, schema)
		say("EXCERPTS %s run %d, the server's steps: %s, outcome %d, error %v", made.slug, run, rounded(time.Since(began)), outcome, err)
		if _, err := refs.MarkStaleExcerpts(ctx, h.database.Pool); err != nil {
			t.Fatal(err)
		}
		h.replica(t, `update refs set excerpt_version = 0 where from_kind = 'artifact' and from_id = $1::text`, document)
		h.replica(t, `delete from reference_excerpt_freshness where artifact_id = $1::uuid`, document)
		for _, what := range []string{"with the document to mark", "with nothing to mark"} {
			began := time.Now()
			marked, err := refs.MarkStaleExcerpts(ctx, h.database.Pool)
			say("EXCERPTS %s run %d, MarkStaleExcerpts %s: %s, %d marked, error %v", made.slug, run, what, rounded(time.Since(began)), marked, err)
		}
	}
	for again := 1; again <= 3; again++ {
		document := h.written(t, h.service, fmt.Sprintf("pass-own-%d-%d", run, again), ofItsOwn(most))
		h.passAlone(t, h.service, lockMeasurement{row: "X", run: again, what: fmt.Sprintf("every block new, %d links to issues of their own", most*paragraphsOfSmallDocument), limit: lockHoldStop}, document)
	}
}
