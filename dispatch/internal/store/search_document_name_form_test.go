package store

import "testing"

// A search reads a document's file name as SearchNameOfDocument stores it, for the endings `.md`
// and `.markdown` alone: a word loses such an ending, also where a space stands before the ending,
// as in `Quokka .md`, and every other ending stays, so `go.mod`, `main.go` and `package.json` keep
// their meaning. A word with no ending, `md` or `v1.2`, keeps its words.
func TestASearchReadsADocumentsFileNameAsItsStoredNameIs(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"lq73-reindex-playbook.md":   "lq73 reindex playbook",
		"lq73_reindex_playbook.md":   "lq73 reindex playbook",
		"lq73-reindex-playbook":      "lq73 reindex playbook",
		`"lq73-reindex-playbook.md"`: "lq73 reindex playbook",
		`"ports.md" twin`:            "ports twin",
		"notes.md,":                  "notes",
		"README.MD":                  "readme",
		"notes.markdown":             "notes",
		"Kettle.js upgrade.md":       "kettle js upgrade",
		"a.md b.md":                  "a b",
		"Quokka .md":                 "quokka",
		`"Quokka .markdown"`:         "quokka",
		"Quokka .md twin":            "quokka twin",
		"go.mod":                     "go mod",
		"main.go":                    "main go",
		"package.json":               "package json",
		"notes.txt":                  "notes txt",
		"md":                         "md",
		".md":                        "md",
		"v1.2":                       "v1 2",
		"INFRA-12.3":                 "infra 12 3",
	} {
		if words := SearchDocumentNameWords(text); words != want {
			t.Errorf("SearchDocumentNameWords(%q) = %q, want %q", text, words, want)
		}
	}
	for _, name := range []string{"lq73-reindex-playbook.md", "README.MD", "notes.markdown", "Design notes.md", "Kettle.js upgrade.md", "Quokka .md", "Quokka .markdown"} {
		if words, stored := SearchDocumentNameWords(name), SearchNameOfDocument(name, ""); words != stored {
			t.Errorf("the search %q reads as the name %q, and a document of that name is stored as %q", name, words, stored)
		}
	}
}
