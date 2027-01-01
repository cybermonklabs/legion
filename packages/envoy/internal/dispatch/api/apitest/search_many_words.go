//go:build testhooks

package apitest

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ManyWords gives count different words of a letter and a digit, at most 400, each of which an index
// keeps as it stands.
func ManyWords(count int) []string {
	words := make([]string, 0, count)
	for n := 0; len(words) < count; n++ {
		letter, digit := 'f'+rune(n/2/10), n/2%10
		if n%2 == 0 {
			words = append(words, fmt.Sprintf("%c%d", letter, digit))
		} else {
			words = append(words, fmt.Sprintf("%d%c", digit, letter))
		}
	}
	return words
}

var searchReadsOfAnIndex = map[string]string{
	"search_items_bm25":               `true order by (text || '')`,
	"search_items_bm25_comment":       `kind = 'comment' order by text`,
	"search_items_name_bm25":          `name <> '' order by (name || '')`,
	"search_items_name_bm25_issue":    `kind = 'issue' and name <> '' order by name`,
	"search_items_name_bm25_document": `kind = 'document' and name <> '' order by name`,
}

// SearchIndexesThatRefuse writes what the bm25 indexes hold out as one piece for each index, with
// its blocks not compressed, and names the indexes that then refuse a read of the words: the library
// holds one of a process's 200 locks for each of them. It reads a block in place, and so holds its
// lock, only where the lengths of the piece's words add up to a multiple of four.
func SearchIndexesThatRefuse(t testing.TB, database *store.Store, words []string) map[string]bool {
	t.Helper()
	refuse := map[string]bool{}
	for index, read := range searchReadsOfAnIndex {
		for _, statement := range []string{`select bm25_spill_index($1::text)`, `select bm25_force_merge($1::text)`} {
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local pg_textsearch.compress_segments = off`); err != nil {
					return err
				}
				_, err := tx.Exec(t.Context(), statement, index)
				return err
			}); err != nil {
				t.Fatalf("%s of %s: %v", statement, index, err)
			}
		}
		err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local enable_seqscan = off; set local enable_sort = off; set local default_text_search_config = 'pg_catalog.english'`); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `select id from search_items where `+read+` <@> to_bm25query(`+store.QuoteLiteral(strings.Join(words, " "))+`, '`+index+`') limit 1`)
			return err
		})
		var refused *pgconn.PgError
		switch {
		case err == nil:
		case errors.As(err, &refused) && refused.Code == pgerrcode.InternalError && strings.Contains(refused.Message, "too many LWLocks"):
			refuse[index] = true
		default:
			t.Fatalf("read %s: %v", index, err)
		}
	}
	return refuse
}
