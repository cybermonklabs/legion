package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// markedTree creates a project and an issue born converted in it and answers the issue and its
// tree artifact, after holding the tree's row to what the store keeps of it: a row of kind file
// that the issue's issue_trees row marks (migration 20261117045607_issue_tree_rooms).
func markedTree(t *testing.T, handler http.Handler, database *store.Store, project string) (model.Issue, string) {
	t.Helper()
	createRoomProject(t, handler, project)
	issue, tree := createRoomIssue(t, handler, database, project, "An issue with a tree", "The spec's words.\n", "")
	if tree == "" {
		t.Fatalf("issue %s was created with no tree while no live process lacks the issue room", issue.Key)
	}
	var stored string
	var marked bool
	if err := database.Pool.QueryRow(context.Background(), `
		select a.kind, exists (select 1 from issue_trees t where t.artifact_id = a.id and t.issue_key = a.issue_key)
		from artifacts a where a.id = $1`, tree).Scan(&stored, &marked); err != nil {
		t.Fatalf("read the stored row of the tree %s: %v", tree, err)
	}
	if stored != "file" || !marked {
		t.Fatalf("the tree %s of %s is stored of kind %q, marked %t, want kind file and its issue_trees row", tree, issue.Key, stored, marked)
	}
	return issue, tree
}

// requireRefusedByRule fails t unless err is the refusal of the marker rule rule
// (20261203134807_issue_tree_marker_rules): a check_violation naming rule as its constraint, whose
// message begins with the rule's name.
func requireRefusedByRule(t *testing.T, what string, err error, rule string) {
	t.Helper()
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) {
		t.Fatalf("%s: got %v, want the refusal of %s", what, err, rule)
	}
	if refusal.Code != "23514" || refusal.ConstraintName != rule || !strings.HasPrefix(refusal.Message, rule+": ") {
		t.Fatalf("%s: refused with code %s, constraint %q and message %q, want check_violation 23514 naming %s",
			what, refusal.Code, refusal.ConstraintName, refusal.Message, rule)
	}
}

// inRolledBack runs write in a transaction it rolls back and answers its error.
func inRolledBack(t *testing.T, database *store.Store, write func(ctx context.Context, tx pgx.Tx) error) error {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	return write(ctx, tx)
}

// An issue's tree is stored as a row of kind file that its issue_trees row marks, and every route
// answers it as kind tree: the artifact read, the text read, which takes it as a document, the tree
// read, which names it as the issue's tree, the issue read, which lists it among no documents, and
// the references read of a document that mentions the tree and a block of the tree's own fragment,
// each of which carries the tree (refs.Outgoing).
func TestATreeStoredAsAFileAnswersKindTreeOnEveryRoute(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue, tree := markedTree(t, handler, database, "MARK")

	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+tree, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the tree artifact: status=%d body=%s", read.Code, read.Body.String())
	}
	artifact := decodeBody[model.Artifact](t, read)
	if artifact.Kind != "tree" {
		t.Errorf("GET /api/v1/artifacts/%s answers kind %q, want tree", tree, artifact.Kind)
	}

	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+tree+"/text", nil, "alice")
	if text.Code != http.StatusOK {
		t.Errorf("GET /api/v1/artifacts/%s/text: status=%d body=%s, want 200: the tree reads as a document", tree, text.Code, text.Body.String())
	}

	walked := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/tree", nil, "alice")
	if walked.Code != http.StatusOK {
		t.Fatalf("read the tree of %s: status=%d body=%s", issue.Key, walked.Code, walked.Body.String())
	}
	answer := decodeBody[model.IssueTreeRead](t, walked)
	if !answer.Converted || answer.Tree == nil || *answer.Tree != tree {
		t.Errorf("the tree read of %s answers converted %t and tree %v, want converted and the tree %s", issue.Key, answer.Converted, answer.Tree, tree)
	}
	for _, document := range answer.DocumentNodes {
		if document.ArtifactID == tree {
			t.Errorf("the tree read of %s lists its tree %s among its documents", issue.Key, tree)
		}
	}

	detail := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")
	if detail.Code != http.StatusOK {
		t.Fatalf("read the issue: status=%d body=%s", detail.Code, detail.Body.String())
	}
	for _, document := range decodeBody[struct {
		Artifacts []model.Artifact `json:"artifacts"`
	}](t, detail).Artifacts {
		if document.ID == tree {
			t.Errorf("the issue read of %s lists its tree %s among its documents, as kind %q", issue.Key, tree, document.Kind)
		}
	}

	const criterion = ":::criterion{#k1}\nThe tree's own criterion.\n:::\n"
	if edited := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+tree+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": criterion}},
	}, "alice"); edited.Code != http.StatusOK {
		t.Fatalf("write a criterion into the tree's own fragment: status=%d body=%s", edited.Code, edited.Body.String())
	}
	address := "dispatch://" + issue.Key + "/artifact/" + artifact.Slug
	notes := createProjectDocument(t, handler, "MARK", "Notes", "The tree: "+address+"\n\nIts criterion: "+address+"#b-k1\n")
	references := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+notes.ID+"/references", nil, "alice")
	if references.Code != http.StatusOK {
		t.Fatalf("read the references of %s: status=%d body=%s", notes.ID, references.Code, references.Body.String())
	}
	var carried []string
	for _, reference := range decodeBody[model.ArtifactReferences](t, references).Outgoing {
		owner := "none"
		if reference.Artifact != nil {
			owner = reference.Artifact.ID + " of kind " + reference.Artifact.Kind
		}
		carried = append(carried, reference.Kind+" "+reference.ToID+" carrying "+owner)
	}
	if want := []string{
		"artifact " + artifact.RefKey + " carrying " + tree + " of kind tree",
		"block " + blockKeyOf(t, database, tree) + "#k1 carrying " + tree + " of kind tree",
	}; !slices.Equal(carried, want) {
		t.Errorf("GET /api/v1/artifacts/%s/references answers outgoing %q, want %q", notes.ID, carried, want)
	}
}

// A marker row is refused for an artifact of another kind than file, and for a file a version of
// which holds the bytes of an upload: issue_tree_marks_a_bare_file.
func TestTheMarkerRefusesAnArtifactThatIsNoBareFile(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue, _ := markedTree(t, handler, database, "BARE")

	err := inRolledBack(t, database, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into issue_trees (issue_key, artifact_id) values ('BARE-404', $1)`, issue.PrimaryArtifactID)
		return err
	})
	requireRefusedByRule(t, "mark the spec, a doc, as a tree", err, "issue_tree_marks_a_bare_file")

	err = inRolledBack(t, database, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			with uploaded as (
				insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ('00000000-0000-4000-8000-0000000b1e00', $1, 'BARE', 'upload-bin', 'upload.bin', 'file', false, '{"kind":"user","id":"alice"}')
				returning id
			)
			insert into artifact_versions (artifact_id, number, mime, size, sha256, authors)
			select id, 1, 'application/octet-stream', 3, repeat('a', 64), '[]' from uploaded`, issue.Key); err != nil {
			t.Fatalf("store an uploaded file: %v", err)
		}
		_, err := tx.Exec(ctx, `insert into issue_trees (issue_key, artifact_id) values ('BARE-404', '00000000-0000-4000-8000-0000000b1e00')`)
		return err
	})
	requireRefusedByRule(t, "mark an uploaded file as a tree", err, "issue_tree_marks_a_bare_file")
}

// The release before stores a binary upload under a name its owner holds a file of as that file's
// next version (storeArtifact): its find of the name reads the stored kind, which is a converted
// issue's tree's, file, so it takes the file's branch and inserts a version holding the upload's
// bytes and digest. This replays that find and that insert, statement for statement, against the
// tree of an issue born converted, and the insert is refused (issue_tree_versions_hold_no_file),
// as an update that gives a tree's version bytes is.
func TestTheReleaseBeforesUploadOfAFileNamedTreeOntoAConvertedIssueIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue, tree := markedTree(t, handler, database, "ROLL")
	ctx := context.Background()

	// The release before's findArtifactByNameOrSlug for an issue's upload named tree, over its
	// own artifact columns, which read kind as stored.
	var found, kind string
	if err := database.Pool.QueryRow(ctx, `
		select id::text, kind from artifacts where issue_key = $1 and $2 in (name, slug) order by slug = $2 desc limit 1`,
		issue.Key, "tree").Scan(&found, &kind); err != nil {
		t.Fatalf("find the upload's name as the release before finds it: %v", err)
	}
	if found != tree || kind != "file" {
		t.Fatalf("the release before's find of %q on %s reads %s of kind %q, want the tree %s of kind file: its upload takes the file's branch",
			"tree", issue.Key, found, kind, tree)
	}
	var next int
	if err := database.Pool.QueryRow(ctx, `select coalesce(max(number), 0) + 1 from artifact_versions where artifact_id = $1`, tree).Scan(&next); err != nil {
		t.Fatalf("read the tree's next version number: %v", err)
	}
	content := []byte{0x89, 'P', 'N', 'G'}
	digest := sha256.Sum256(content)
	err := inRolledBack(t, database, func(ctx context.Context, tx pgx.Tx) error {
		// queueFileVersion's insert, as the release before's storeArtifact queues it.
		_, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors, named, summary, created_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`, tree, next, content, "image/png", len(content), hex.EncodeToString(digest[:]), `[{"kind":"user","id":"alice"}]`, false, nil, time.Now())
		return err
	})
	requireRefusedByRule(t, "the release before's upload named tree onto "+issue.Key, err, "issue_tree_versions_hold_no_file")

	err = inRolledBack(t, database, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update artifact_versions set sha256 = $2 where artifact_id = $1 and number = 1`, tree, hex.EncodeToString(digest[:]))
		return err
	})
	requireRefusedByRule(t, "give the tree's first version a digest", err, "issue_tree_versions_hold_no_file")
}

// A marked row keeps its kind: an update that changes the kind of an issue's tree is refused
// (issue_tree_kind_stays_file), whichever kind it names.
func TestAMarkedRowKeepsItsKind(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	_, tree := markedTree(t, handler, database, "KEEP")
	for _, kind := range []string{"doc", "image"} {
		err := inRolledBack(t, database, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update artifacts set kind = $2 where id = $1`, tree, kind)
			return err
		})
		requireRefusedByRule(t, "make the tree a "+kind, err, "issue_tree_kind_stays_file")
	}
}
