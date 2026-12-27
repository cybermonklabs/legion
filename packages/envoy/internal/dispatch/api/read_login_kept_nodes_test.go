package api

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// An address that somebody writes in a text is part of that text, so whoever reads the text reads it. The columns of
// these tables hold it as search words too.
const addressInText = `dispatch://[a-z_]+/[0-9a-f-]{36}(#b-[0-9a-f-]{36})?`

var searchedTexts = []string{"artifact_versions", "asks", "comments", "document_search", "messages"}

// writeOneNodeOfEachKind has alice write a node of each kind that a person can keep to themselves, each with word in its
// text, and a comment, a question, a message and a document that link to it. It answers what finds a row that carries any of them: the word and the nodes' ids.
func writeOneNodeOfEachKind(t *testing.T, rig reasoningRig, visibility, word string) string {
	t.Helper()
	const alice = "alice"
	marks := []string{word}
	var links strings.Builder
	written := func(what, id, address string) {
		t.Helper()
		marks = append(marks, id)
		link := "Look at " + what + " " + address + "."
		createThreadComment(t, rig.handler, rig.issue, map[string]any{"body": link}, alice)
		createIssueAsk(t, rig.handler, rig.issue, link)
		createIssueMessage(t, rig.handler, rig.issue, map[string]any{"body": link}, alice)
		links.WriteString(link + "\n\n")
	}
	post := func(path string, body map[string]any) map[string]any {
		t.Helper()
		body["visibility"] = visibility
		response := rig.post(path, body, alice)
		if response.Code != http.StatusCreated {
			t.Fatalf("POST %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		return decodeBody[map[string]any](t, response)
	}
	lens := rig.invoke(rig.spec, graphstore.LensKindPreMortem, alice, map[string]any{"verdict": "The " + word + " rollout waits.", "visibility": visibility})
	written("the lens", lens.ID, lens.Address)
	finding := post(nodePath(graphstore.KindLens+"/"+lens.ID, "findings"), map[string]any{"text": "The " + word + " queue drops writes."})
	written("the finding", finding["id"].(string), finding["address"].(string))
	risk := post("/risks", map[string]any{"lens": lens.Address, "heading": "The " + word + " cache fills the disk.",
		"early_warning": "The " + word + " alarm fires.", "prevention": "Cap the " + word + " cache."})
	written("the risk", risk["id"].(string), risk["address"].(string))
	constraint := post("/constraints", map[string]any{"standard": "The " + word + " standard", "reference": "Page two of the " + word + " notes."})
	written("the constraint", constraint["id"].(string), constraint["address"].(string))
	if response := rig.post(nodePath(rig.requirementNode, "pointers"), map[string]any{
		"kind": graphstore.TupleConstrainedBy, "action": pointerAppend, "to": constraint["address"],
	}, alice); response.Code != http.StatusOK {
		t.Fatalf("point the requirement at the constraint: status=%d body=%s", response.Code, response.Body.String())
	}
	run := decodeBody[askedRun](t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/going-requests", map[string]any{"words": "Where does the " + word + " job log?"}, alice))
	seedExec(t, rig.database, "who may read the run", `update graph_nodes set visibility = $1 where kind = $2 and id = $3`, visibility, graphstore.KindInteraction, run.ID)
	written("the run", run.ID, "dispatch://"+graphstore.KindInteraction+"/"+run.ID)
	for _, id := range marks[1:] {
		var held string
		if err := rig.database.Pool.QueryRow(t.Context(), `select visibility from graph_nodes where id = $1`, id).Scan(&held); err != nil || held != visibility {
			t.Fatalf("the node %s has the visibility %q (%v), want %s", id, held, err, visibility)
		}
	}
	uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "links-"+visibility+".md", links.String())
	for index, mark := range marks {
		marks[index] = regexp.QuoteMeta(mark)
	}
	return strings.Join(marks, "|")
}

func TestTheReadLoginReadsNothingThatAPersonKeepsToThemselves(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	open := writeOneNodeOfEachKind(t, rig, graphstore.VisibilityProject, "quillfeather")
	kept := writeOneNodeOfEachKind(t, rig, graphstore.VisibilityAuthor, "zephyrine")

	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	exec := func(statement string) error {
		return pgx.BeginFunc(t.Context(), tx, func(tx pgx.Tx) error { _, err := tx.Exec(t.Context(), statement); return err })
	}
	if err := exec(`do $role$ begin
		if to_regrole('dispatch_reader') is null then create role dispatch_reader nologin nobypassrls; end if;
	exception when duplicate_object or unique_violation then null; end $role$`); err != nil {
		t.Fatal(err)
	}
	login := "read_login_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if err := exec(`create role ` + login + ` nologin nosuperuser nobypassrls; grant ` + login + ` to current_user with set true, inherit false;
		grant dispatch_row_limited, dispatch_reader to ` + login + ` with inherit true; grant usage on schema public to dispatch_reader;
		grant select on all tables in schema public to dispatch_reader`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(t.Context(), `select relname::text, relkind = 'v' from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p', 'v') and not relispartition order by relname`)
	if err != nil {
		t.Fatal(err)
	}
	type relation struct {
		Name string
		View bool
	}
	relations, err := pgx.CollectRows(rows, pgx.RowToStructByPos[relation])
	if err != nil {
		t.Fatal(err)
	}
	var readable []string
	for _, relation := range relations {
		if !relation.View {
			rule, err := store.ReadLoginSQL([]string{relation.Name})
			if err != nil {
				t.Logf("no rule for %s: %v", relation.Name, err)
				continue
			}
			if err := exec(rule); err != nil {
				t.Errorf("the rule of %s: %v", relation.Name, err)
				continue
			}
		}
		var granted bool
		if err := tx.QueryRow(t.Context(), `select has_table_privilege('dispatch_reader', $1, 'select')`, pgx.Identifier{"public", relation.Name}.Sanitize()).Scan(&granted); err != nil {
			t.Fatal(err)
		}
		if granted {
			readable = append(readable, relation.Name)
		}
	}
	marked := func(name, marks string) string {
		if slices.Contains(searchedTexts, name) {
			marks, _, _ = strings.Cut(marks, "|")
		}
		return marks
	}
	rowsOf := `(select regexp_replace(to_jsonb(held)::text, '` + addressInText + `', '', 'g') as row from public.%s held) rows`
	count := func(name string) (counts [2]int) {
		t.Helper()
		if err := tx.QueryRow(t.Context(), fmt.Sprintf(`select count(*) filter (where row ~ $1), count(*) filter (where row ~ $2) from `+rowsOf, pgx.Identifier{name}.Sanitize()),
			marked(name, open), marked(name, kept)).Scan(&counts[0], &counts[1]); err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		return counts
	}
	owner := map[string][2]int{}
	for _, relation := range relations {
		if counts := count(relation.Name); counts != [2]int{} {
			owner[relation.Name] = counts
			if !slices.Contains(readable, relation.Name) {
				t.Logf("%s has %d open and %d kept rows, and the login does not read it", relation.Name, counts[0], counts[1])
			}
		}
	}
	// A run belongs to the person who started it, so the login does not read its node.
	run := open[strings.LastIndex(open, "|")+1:]
	openRows := func(name string) (rows int) {
		t.Helper()
		if err := tx.QueryRow(t.Context(), fmt.Sprintf(`select count(*) from `+rowsOf+` where row ~ $1 and row !~ $2`, pgx.Identifier{name}.Sanitize()), open, run).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	linked := map[string]int{}
	for _, name := range []string{"graph_nodes", "refs", "block_refs", "comment_block_refs", "ask_block_refs", "message_block_refs"} {
		linked[name] = openRows(name)
	}
	if err := exec(`set local role ` + login); err != nil {
		t.Fatal(err)
	}
	for _, name := range readable {
		held, found := owner[name]
		if !found {
			continue
		}
		seen := count(name)
		t.Logf("%s: the login reads %d of %d open and %d of %d kept rows", name, seen[0], held[0], seen[1], held[1])
		if seen[1] != 0 {
			var rows string
			if err := tx.QueryRow(t.Context(), fmt.Sprintf(`select string_agg(row, chr(10)) from `+rowsOf+` where row ~ $1`, pgx.Identifier{name}.Sanitize()), marked(name, kept)).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			t.Errorf("the login reads %d rows of %s that carry or name what alice keeps to herself:\n%s", seen[1], name, rows)
		}
	}
	for name, stored := range linked {
		if seen := openRows(name); seen != stored || seen == 0 {
			t.Errorf("the login reads %d of the %d rows of %s about what everybody may read", seen, stored, name)
		}
	}
}
