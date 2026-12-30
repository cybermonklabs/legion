package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const asciiSpace = " \t\n\v\f\r"

func sameWords(a, b string) bool {
	for {
		a, b = strings.TrimLeft(a, asciiSpace), strings.TrimLeft(b, asciiSpace)
		end := strings.IndexAny(a, asciiSpace)
		if end < 0 {
			return a == strings.TrimRight(b, asciiSpace)
		}
		if !strings.HasPrefix(b, a[:end]) {
			return false
		}
		a, b = a[end:], b[end:]
		if b != "" && !strings.ContainsRune(asciiSpace, rune(b[0])) {
			return false
		}
	}
}

func stored(text string) (string, bool) {
	tree, _, err := pmdoc.ParseWritten(text, nil)
	if err != nil {
		return "", false
	}
	tree = pmdoc.StripAnchorMarks(tree)
	pmdoc.StripServerOwnedAttrs(tree)
	out, err := pmdoc.Render(tree)
	return out, err == nil
}

func main() {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, os.Args[1])
	if err != nil {
		panic(err)
	}
	for _, root := range os.Args[2:] {
		var all, bytes, words, alike, unlike, othersAlike int
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".md") {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil || len(b) < 200 || len(b) > 1<<20 {
				return nil
			}
			sent := strings.ToValidUTF8(string(b), "")
			out, ok := stored(sent)
			if !ok {
				return nil
			}
			all++
			if out == sent {
				bytes++
			}
			var equal bool
			if err := conn.QueryRow(ctx, `with l as (select 1 as n, u.* from unnest(search_vector('', search_document_text('Title' || e'\n' || $1::text))) u
				union all select 2, u.* from unnest(search_vector('', search_document_text('Title' || e'\n' || $2::text))) u)
				select not exists (select lexeme, positions from l group by lexeme, positions having count(*) <> 2)`, sent, out).Scan(&equal); err != nil {
				fmt.Println("REFUSED BY POSTGRES", path, err); all--; return nil
			}
			switch {
			case sameWords("Title\n"+sent, "Title\n"+out) && equal:
				words, alike = words+1, alike+1
			case sameWords("Title\n"+sent, "Title\n"+out):
				words, unlike = words+1, unlike+1
				fmt.Println("UNLIKE", path)
			case equal:
				othersAlike++
			}
			return nil
		})
		fmt.Printf("%s: %d documents; %d same bytes; %d same words, of them %d with the same lexemes and places and %d without; %d of the others have the same lexemes too\n",
			root, all, bytes, words, alike, unlike, othersAlike)
	}
}
