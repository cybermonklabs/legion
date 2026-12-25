package api

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// relatedRankQuery reads, over the related-item check's meaning statement (readSearchCTE), the
// keyword leg's places of the comments, as ranked numbers them, and each comment's fused score.
const relatedRankQuery = `
select 'keyword', id, pos::text from ranked where kind = 'comment' and list = 'keyword'
union all
select 'fused', id, score::text from fused where kind = 'comment'`

// relatedRankObserver keeps what relatedRankQuery read of the last meaning statement a server
// sent, through the statement observer (testServerOptions' statementObserved).
type relatedRankObserver struct {
	mu      sync.Mutex
	keyword map[int]string
	fused   map[string]float64
	err     error
}

func (o *relatedRankObserver) observe(ctx context.Context, tx pgx.Tx, statement string, arguments []any) {
	rows, err := readSearchCTE(ctx, tx, statement, arguments, relatedRankQuery)
	keyword, fused := map[int]string{}, map[string]float64{}
	for _, row := range rows {
		switch row[0] {
		case "keyword":
			place, _ := strconv.Atoi(row[2])
			keyword[place] = row[1]
		case "fused":
			fused[row[1]], _ = strconv.ParseFloat(row[2], 64)
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.keyword, o.fused, o.err = keyword, fused, err
}

// relatedCheck is the related-item check of rig's project over title, run by its GET route as
// alice, whose answer is read whole.
func relatedCheck(t *testing.T, rig *movedMeaningRig, title string) *displaymodel.Suggestions {
	t.Helper()
	target := "/api/v1/projects/" + rig.project + "/related?" + url.Values{"title": {title}}.Encode()
	return crossRouteSuggestions(t, "GET "+target, dispatchRequest(t, rig.handler, http.MethodGet, target, nil, "alice"))
}

// relatedPlace is the place of the item of kind and id among suggestions' related items, -1 where
// it is not listed.
func relatedPlace(suggestions *displaymodel.Suggestions, kind, id string) int {
	return slices.IndexFunc(suggestions.Related, func(item displaymodel.WriteSuggestion) bool { return item.Kind == kind && item.ID == id })
}

// TestARelatedCheckFindsAMovedPostByMeaning holds the related-item check's meaning stage
// (relatedMeaningSearch over buildSearchMeaningBody) to the moved posts' arm, with the related-words
// embedder, whose meaning hits share no word with their query. A moved post M, written as the base
// writes one, that shares no word with the checked text is listed as related by meaning alone, its
// meaning one row of the statement's legs: in a project at or below the bound, read exactly, and in
// one above it, walked through its index. A project above the bound whose index is not built yet is
// left out of the meaning half, which the check's search_note says
// (relatedMovedPostsPartialNote), and the check still lists its other meaning hits. And where the
// checked text shares one word with M and with a release-1 comment on a more recently updated
// issue, the two with equal vectors, the keyword leg numbers the comment first and M second, and
// the comment ranks above M: the comment's keyword and own-window places fuse to 2/61, M's keyword
// and moved posts' places to 1/62 + 1/61, since the own-window legs leave M to the moved posts' arm.
//
// Negative controls, each shown once: the moved posts' arm left out of the check's statement, and
// M is not listed in the meaning-alone rows; the note left out, and the project skipped gives no
// note; the check's own-window legs kept over the moved posts, and in the rank row M takes a third
// row, scores 2/62 + 1/61 and ranks above the comment.
func TestARelatedCheckFindsAMovedPostByMeaning(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name, project string
		bound         int
		path          store.MovedCommentVectorPath
	}{
		{"by meaning alone, read exactly", "RMVX", 0, store.MovedCommentVectorExact},
		{"by meaning alone, through the index", "RMVI", 1, store.MovedCommentVectorIndex},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var legs observedLegs
			rig := newMovedMeaningRig(t, testServerOptions{movedVectorExactBound: row.bound, statementObserved: legs.observe, relatedBound: meaningVerdictBound(t)}, row.project)
			moved := rig.baseMovedPost(t, "The lynx crossed the survey line at dawn.")
			other := rig.baseMovedPost(t, "The tripod legs were packed.")
			rig.embed(t)
			requireMovedPostCopied(t, rig.database, moved, other)
			if row.bound > 0 {
				// The rig's tick ran the copy before the windows held vectors, which no base
				// database does, so the copy starts again over the embedded windows, and the index
				// pass then builds the project's index.
				seedExec(t, rig.database, "start the copy again", `update embeddings_copy set cursor = null, ended = false, done = false`)
				rig.copyDone(t)
				rig.indexPass(t)
			}
			suggestions := relatedCheck(t, rig, "bobcat")
			if path := rig.path(rig.project); path != row.path {
				t.Fatalf("the check read %s's moved posts by %q, want %q", rig.project, path, row.path)
			}
			if suggestions.Search != relatedMeaningAndKeywords || suggestions.SearchNote != "" {
				t.Errorf("the check searched %q, noting %q, want %q and no note", suggestions.Search, suggestions.SearchNote, relatedMeaningAndKeywords)
			}
			if relatedPlace(suggestions, "comment", moved) < 0 {
				t.Errorf("the check of %q does not list the moved post %s, which means it: %+v", "bobcat", moved, suggestions.Related)
			}
			if rows := legs.meaningRows(t, moved); rows != 1 {
				t.Errorf("the moved post %s holds %d meaning rows in the check's legs, want 1, the moved posts' arm's", moved, rows)
			}
		})
	}

	t.Run("a project above the bound whose index is not built", func(t *testing.T) {
		t.Parallel()
		rig := newMovedMeaningRig(t, testServerOptions{movedVectorExactBound: 1, relatedBound: meaningVerdictBound(t)}, "RMVS")
		moved := rig.baseMovedPost(t, "The lynx crossed the survey line at dawn.")
		other := rig.baseMovedPost(t, "The tripod legs were packed.")
		sightings := createSearchIssue(t, rig.handler, rig.project, "Lynx sightings", "Where the lynx was seen.")
		rig.embed(t)
		requireMovedPostCopied(t, rig.database, moved, other)
		// The project gets its partition, as the index pass's first step gives it, and no index: a
		// project still in the default partition is read exactly whatever it holds.
		if err := rig.database.EnsureMovedCommentVectorPartitions(context.Background()); err != nil {
			t.Fatalf("give %s its partition of moved_comment_vectors: %v", rig.project, err)
		}
		suggestions := relatedCheck(t, rig, "bobcat")
		if path := rig.path(rig.project); path != store.MovedCommentVectorSkipped {
			t.Fatalf("the check read %s's moved posts by %q, want %q", rig.project, path, store.MovedCommentVectorSkipped)
		}
		if suggestions.Search != relatedMeaningAndKeywords || suggestions.SearchNote != relatedMovedPostsPartialNote {
			t.Errorf("the check searched %q, noting %q, want %q noting %q", suggestions.Search, suggestions.SearchNote, relatedMeaningAndKeywords, relatedMovedPostsPartialNote)
		}
		if !slices.Contains(relatedOwnerKeys(suggestions.Related), sightings) {
			t.Errorf("the check does not list %s, which means %q, while the moved posts are left out: %+v", sightings, "bobcat", suggestions.Related)
		}
		if relatedPlace(suggestions, "comment", moved) >= 0 {
			t.Errorf("the check lists the moved post %s of a project it left out of its meaning half", moved)
		}
	})

	t.Run("a moved post beside a comment of a later issue", func(t *testing.T) {
		t.Parallel()
		var ranks relatedRankObserver
		rig := newMovedMeaningRig(t, testServerOptions{statementObserved: ranks.observe, relatedBound: meaningVerdictBound(t)}, "RMVR")
		const text = "Lynx quokka report."
		moved := rig.baseMovedPost(t, text)
		later := createSearchIssue(t, rig.handler, rig.project, "Camp notes", "Notes of the camp.")
		comment := decodeBody[model.Comment](t, asOfWrite(t, rig.handler, http.MethodPost, "/api/v1/issues/"+later+"/comments",
			map[string]any{"body": text}, "alice")).ID
		rig.embed(t)
		requireMovedPostCopied(t, rig.database, moved)
		refreshTermStats(t, rig.database, rig.project)
		var updatedLater bool
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select (select updated_at from issues where key = $1) > (select updated_at from issues where key = $2)`, later, rig.issue).
			Scan(&updatedLater); err != nil || !updatedLater {
			t.Fatalf("%s, the comment's issue, was updated after %s, the moved post's: %t (%v), want true", later, rig.issue, updatedLater, err)
		}
		suggestions := relatedCheck(t, rig, "quokka bobcat")
		ranks.mu.Lock()
		keyword, fused, err := ranks.keyword, ranks.fused, ranks.err
		ranks.mu.Unlock()
		if err != nil {
			t.Fatalf("read the check's meaning statement: %v", err)
		}
		if keyword[1] != comment || keyword[2] != moved {
			t.Fatalf("the keyword leg numbers the comments %v, want the comment %s first and the moved post %s second", keyword, comment, moved)
		}
		for id, want := range map[string]float64{comment: 2.0 / 61, moved: 1.0/62 + 1.0/61} {
			if math.Abs(fused[id]-want) > 1e-12 {
				t.Errorf("the fused score of %s is %v, want %v", id, fused[id], want)
			}
		}
		if first, second := relatedPlace(suggestions, "comment", comment), relatedPlace(suggestions, "comment", moved); first < 0 || second < 0 || first > second {
			t.Errorf("the check lists the comment %s at %d and the moved post %s at %d, want the comment above the moved post: %+v",
				comment, first, moved, second, suggestions.Related)
		}
	})
}
