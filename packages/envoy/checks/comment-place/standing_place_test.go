package commentplace

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	commentWrite = regexp.MustCompile("(?is)\\b(?:update\\s+(?:only\\s+)?(?:public\\.)?\"?comments\"?|insert\\s+into\\s+(?:public\\.)?\"?comments\"?[^`;]*?\\bdo\\s+update)\\b(?:\\s+(?:as\\s+)?\\w+)?\\s+set\\b[^`;]*")
	placeSet     = regexp.MustCompile(`(?is)(?:\bset|,)\s*(?:"?(?:issue_key|artifact_id)"?\s*=|\([^()]*\b(?:issue_key|artifact_id)\b[^()]*\)\s*=)`)
)

func writesThatMoveAComment(source string) []string {
	return slices.DeleteFunc(commentWrite.FindAllString(source, -1), func(write string) bool { return !placeSet.MatchString(write) })
}

// A person's list holds no direct post, a comment on no issue and on no document, and nothing notes one for person_nodes.
// So a write that gives such a comment an issue or a document has to note it, and each save that moves a comment now would
// leave it off the lists of the people whom it reached (person_nodes_note_reached).
func TestNoStatementMovesAStandingComment(t *testing.T) {
	root := filepath.Join("..", "..")
	var writes int
	if err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "node_modules" {
			return filepath.SkipDir
		}
		if entry.IsDir() || strings.HasSuffix(file, "_test.go") || filepath.Ext(file) != ".go" && !strings.HasSuffix(file, ".up.sql") {
			return nil
		}
		source, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		writes += len(commentWrite.FindAllString(string(source), -1))
		for _, write := range writesThatMoveAComment(string(source)) {
			t.Errorf("%s changes the issue or the document of a comment that stands, so it has to note the comment for person_nodes:\n%s", file, write)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the sources of packages/envoy: %v", err)
	}
	if writes == 0 {
		t.Error("the sources of packages/envoy hold no update of comments, so this test read none")
	}
}

func TestTheCheckFindsAStatementThatMovesAComment(t *testing.T) {
	for _, moves := range []string{
		"update comments set issue_key = $2 where id = $1",
		"UPDATE public.comments AS c\nSET body = $3,\n  artifact_id = $2\nWHERE c.id = $1",
		"update comments c set (issue_key, artifact_id) = ($2, null) where c.id = $1",
		"insert into comments (id, issue_key) values ($1, $2) on conflict (id) do update set issue_key = excluded.issue_key",
		`update public.comments t set "issue_key" = null from moved where moved.id = t.id`,
	} {
		if len(writesThatMoveAComment(moves)) != 1 {
			t.Errorf("the check passes over %q", moves)
		}
	}
	for _, stays := range []string{
		"update comments set body = $2 where issue_key = $1",
		"update comment_deliveries set issue_key = $2",
		"update comments set anchor = $2 where id = $1 and artifact_id = $3",
		"insert into comments (id, issue_key) values ($1, $2)",
		"update comments set body = $1; update asks set issue_key = $2",
	} {
		if found := writesThatMoveAComment(stays); len(found) != 0 {
			t.Errorf("the check takes %q for a statement that moves a comment", stays)
		}
	}
}
