//go:build referenceoracle

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type disclosureOracleManifest struct {
	World   string            `json:"world"`
	Issues  map[string]string `json:"issues"`
	Readers []string          `json:"readers"`
	Broken  map[string]string `json:"broken"`
	Authors map[string]string `json:"authors"`
}

type disclosureOracleRead struct {
	Name    string            `json:"name"`
	Target  string            `json:"target"`
	Login   string            `json:"login"`
	Trees   bool              `json:"trees"`
	Status  int               `json:"status"`
	Form    string            `json:"form"`
	Limit   int               `json:"limit"`
	Offset  int               `json:"offset"`
	Total   int               `json:"total"`
	InTotal int               `json:"in_total"`
	Rows    []json.RawMessage `json:"rows,omitempty"`
	Also    []bool            `json:"also,omitempty"`
}

type disclosureOracleAnswer struct {
	Name   string `json:"name"`
	Status int    `json:"status"`
	ETag   string `json:"etag"`
	Body   string `json:"body"`
}

// TestEachDisclosureFormAnswersAsTheWholeRead drives prebuilt old and new test executables on
// the same isolated databases. The runner compares unmodified response bytes and ETags; the
// base executable alone fixes each window and its expected rows from the whole read.
//
//nolint:paralleltest // Two executables read the same database in the runner's specified order.
func TestEachDisclosureFormAnswersAsTheWholeRead(t *testing.T) {
	mode, name, server := os.Getenv("DISCLOSURE_ORACLE_MODE"), os.Getenv("DISCLOSURE_ORACLE_DATABASE"), os.Getenv("DISCLOSURE_ORACLE_SERVER")
	if mode == "" || name == "" || server == "" {
		t.Fatal("run testdata/references-disclosure-oracle/run.sh with prebuilt base and head executables and an isolated PostgreSQL server")
	}
	config, err := pgxpool.ParseConfig(server)
	if err != nil {
		t.Fatal("DISCLOSURE_ORACLE_SERVER does not parse")
	}
	ctx := t.Context()
	if mode == "create" || mode == "drop" {
		connection, err := pgx.ConnectConfig(ctx, config.ConnConfig)
		if err != nil {
			t.Fatalf("connect to the isolated server: %v", err)
		}
		defer connection.Close(ctx)
		statement := "create database "
		if mode == "drop" {
			statement = "drop database "
		}
		if _, err := connection.Exec(ctx, statement+pgx.Identifier{name}.Sanitize()); err != nil {
			t.Fatalf("%s%s: %v", statement, name, err)
		}
		return
	}
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the oracle database %s: %v", name, err)
	}
	t.Cleanup(pool.Close)
	database := &store.Store{Pool: store.NewPool(pool)}
	if mode == "seed" {
		if err := database.Migrate(ctx); err != nil {
			t.Fatalf("migrate the isolated database: %v", err)
		}
	}
	handler, _, _ := newTestServer(t, testServerOptions{store: database})
	switch mode {
	case "seed":
		disclosureOracleSeed(t, handler, database)
	case "plan":
		disclosureOraclePlan(t, handler)
	case "capture", "capture-mutated", "capture-errors":
		plan := disclosureOracleJSON[[]disclosureOracleRead](t, "DISCLOSURE_ORACLE_PLAN")
		file, err := os.Create(os.Getenv("DISCLOSURE_ORACLE_OUTPUT"))
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		encoder := json.NewEncoder(file)
		for _, read := range plan {
			answer := disclosureOracleSend(handler, read)
			if mode == "capture" {
				disclosureOracleCheck(t, read, answer)
			}
			if mode == "capture-mutated" && answer.Status != read.Status {
				t.Fatalf("%s: the sensitivity write changed status from %d to %d: %s", read.Name, read.Status, answer.Status, answer.Body)
			}
			if err := encoder.Encode(answer); err != nil {
				t.Fatal(err)
			}
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		t.Logf("captured %d responses", len(plan))
	case "mutate":
		manifest := disclosureOracleJSON[disclosureOracleManifest](t, "DISCLOSURE_ORACLE_MANIFEST")
		createReferenceAPIComment(t, handler, manifest.Issues["Y"], "An additional citation of dispatch://"+manifest.Issues["X"]+".")
	case "break-out", "break-in":
		manifest := disclosureOracleJSON[disclosureOracleManifest](t, "DISCLOSURE_ORACLE_MANIFEST")
		disclosureOracleExec(t, database, "break the "+strings.TrimPrefix(mode, "break-")+" comment's author", `update comments set author = '"alice"'::jsonb where id = $1::uuid`, manifest.Broken[strings.TrimPrefix(mode, "break-")])
	case "restore-out", "restore-in":
		manifest := disclosureOracleJSON[disclosureOracleManifest](t, "DISCLOSURE_ORACLE_MANIFEST")
		direction := strings.TrimPrefix(mode, "restore-")
		disclosureOracleExec(t, database, "restore the "+direction+" comment's author", `update comments set author = $2::jsonb where id = $1::uuid`, manifest.Broken[direction], manifest.Authors[direction])
	case "check-errors":
		disclosureOracleErrors(t, handler)
	default:
		t.Fatalf("unknown DISCLOSURE_ORACLE_MODE %q", mode)
	}
}

func disclosureOracleJSON[T any](t *testing.T, variable string) T {
	t.Helper()
	var value T
	raw, err := os.ReadFile(os.Getenv(variable))
	if err != nil {
		t.Fatalf("read %s: %v", variable, err)
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s: %v", variable, err)
	}
	return value
}

func disclosureOracleWrite(t *testing.T, variable string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv(variable), raw, 0o600); err != nil {
		t.Fatalf("write %s: %v", variable, err)
	}
}

func disclosureOracleExec(t *testing.T, database *store.Store, what, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func disclosureOracleRequire(t *testing.T, database *store.Store, what, statement string, args ...any) {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(t.Context(), statement, args...).Scan(&held); err != nil || !held {
		t.Fatalf("%s: held=%t err=%v", what, held, err)
	}
}

func disclosureOracleSeed(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	manifest := disclosureOracleManifest{
		World: os.Getenv("DISCLOSURE_ORACLE_WORLD"), Issues: map[string]string{}, Broken: map[string]string{}, Authors: map[string]string{},
	}
	world := apitest.NewReferencesAccessWorld()
	if manifest.World == "reserved" {
		world = apitest.NewReferencesAuthorHalfWorld()
	} else if manifest.World != "access" {
		t.Fatalf("unknown world %q", manifest.World)
	}
	world.Seed(t, referencesAccessClient{handler: handler}, database.Pool)
	for _, read := range world.Reads() {
		path, whole := strings.CutSuffix(read.Path, "/references")
		key, issue := strings.CutPrefix(path, "/api/v1/issues/")
		if !read.Backlinks || !whole || !issue {
			continue
		}
		manifest.Issues[strings.TrimPrefix(read.Of, "issue ")] = key
		if !slices.Contains(manifest.Readers, read.Login) {
			manifest.Readers = append(manifest.Readers, read.Login)
		}
	}
	if len(manifest.Issues) == 0 || len(manifest.Readers) < 2 {
		t.Fatalf("the seed has issues %v and readers %v", manifest.Issues, manifest.Readers)
	}
	required := []string{"X"}
	if manifest.World == "access" {
		required = append(required, "Y", "R")
	}
	for _, label := range required {
		if manifest.Issues[label] == "" {
			t.Fatalf("the %s world's backlinks reads omit required issue %s: %v", manifest.World, label, manifest.Issues)
		}
	}
	if manifest.World == "access" {
		disclosureOracleExtras(t, handler, database, &manifest)
	}
	disclosureOracleWrite(t, "DISCLOSURE_ORACLE_MANIFEST", manifest)
}

func disclosureOracleExtras(t *testing.T, handler http.Handler, database *store.Store, manifest *disclosureOracleManifest) {
	t.Helper()
	x, y := manifest.Issues["X"], manifest.Issues["Y"]
	source := createReferenceAPIComment(t, handler, x, "The supplemental outgoing references.")
	link := func(kind, id string) {
		t.Helper()
		disclosureOracleExec(t, database, "link the supplemental comment to "+kind+" "+id, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, $2, $3, 'mentions') on conflict do nothing`, source.ID, kind, id)
		disclosureOracleRequire(t, database, "the supplemental "+kind+" link",
			`select exists (select 1 from refs where from_kind = 'comment' and from_id = $1 and to_kind = $2 and to_id = $3 and kind = 'mentions')`, source.ID, kind, id)
	}
	removed := uploadDocument(t, handler, "/api/v1/issues/"+y, "removed-citation.md", "# Removed\n\nIt cites dispatch://"+x+".\n").Artifact
	var block string
	if err := database.Pool.QueryRow(t.Context(), `select node_id from document_blocks where artifact_id = $1::uuid order by block_id limit 1`, removed.ID).Scan(&block); err != nil {
		t.Fatalf("read the block of the document %s to be deleted: %v", removed.ID, err)
	}
	link("block", block)
	disclosureOracleExec(t, database, "mark the cited document deleted", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1::uuid, now(), '{"kind":"user","id":"alice"}'::jsonb, 1)`, removed.ID)
	disclosureOracleRequire(t, database, "the deleted document's retained block",
		`select exists (select 1 from document_blocks b join artifact_deletions d on d.artifact_id = b.artifact_id where b.artifact_id = $1::uuid and d.deleted_at is not null)`, removed.ID)
	edited := createReferenceAPIComment(t, handler, y, "It cites dispatch://"+x+" until an edit.\n\nThe paragraph that stays.")
	if err := database.Pool.QueryRow(t.Context(), `select node_id from comment_blocks where comment_id = $1::uuid and excerpt like 'It cites%' limit 1`, edited.ID).Scan(&block); err != nil {
		t.Fatalf("read the citation block of comment %s before its edit: %v", edited.ID, err)
	}
	link("comment_block", block)
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+edited.ID, map[string]string{"body": "The paragraph that stays."}, "alice")
	if response.Code/100 != 2 {
		t.Fatalf("edit the comment: status=%d body=%s", response.Code, response.Body.String())
	}
	var removedBlock bool
	if err := database.Pool.QueryRow(t.Context(), `select position is null from comment_blocks where node_id = $1`, block).Scan(&removedBlock); err != nil || !removedBlock {
		t.Fatalf("the edited comment's cited block was not removed: removed=%t err=%v", removedBlock, err)
	}
	for _, node := range []struct{ kind, id, state string }{{"person", "gone-person@example.com", "gone"}, {"supertag", "oracle-supertag", "live"}} {
		disclosureOracleExec(t, database, "store the "+node.state+" "+node.kind+" "+node.id, `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event) values ($1, $2, $1, 'project', $3, '{}', now(), '{"kind":"user","id":"alice"}', 0)`, node.kind, node.id, node.state)
		link(node.kind, node.id)
	}
	lensed := uploadDocument(t, handler, "/api/v1/issues/"+y, "lensed.md", "# Lensed\n\nThe lens stands here.\n").Artifact
	response = dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+y+"/lenses", map[string]any{
		"on": "dispatch://" + y + "/artifact/" + lensed.Slug, "kind": graphstore.LensKindPreMortem, "findings": []string{"It cites dispatch://" + x + "."},
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("place the lens: status=%d body=%s", response.Code, response.Body.String())
	}
	placed := decodeBody[lensInvoked](t, response)
	link(graphstore.KindLens, placed.ID)
	disclosureOracleExec(t, database, "make the lens's recorded document identity stale", `update graph_nodes set attributes = jsonb_set(attributes, '{artifact_id}', to_jsonb('00000000-0000-4000-8000-000000000001'::text)) where kind = 'lens' and id = $1`, placed.ID)
	disclosureOracleRequire(t, database, "the stale lens's mismatched document identity",
		`select exists (select 1 from graph_nodes where kind = 'lens' and id = $1 and attributes->>'artifact_id' <> $2)`, placed.ID, lensed.ID)
	var retiredID, retiredRef string
	if err := database.Pool.QueryRow(t.Context(), `select a.id::text, a.ref_key from artifacts a join artifact_retirements r on r.artifact_id = a.id where a.issue_key = $1 order by a.id limit 1`, manifest.Issues["R"]).Scan(&retiredID, &retiredRef); err != nil {
		t.Fatalf("read the retired document of issue R (%s): %v", manifest.Issues["R"], err)
	}
	link("artifact", retiredRef)
	link("issue", manifest.Issues["R"])
	disclosureOracleExec(t, database, "link the retired document to issue X", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('artifact', $1, 'issue', $2, 'mentions') on conflict do nothing`, retiredID, x)
	disclosureOracleRequire(t, database, "the live retired document and its incoming link",
		`select exists (select 1 from artifacts a join artifact_retirements r on r.artifact_id = a.id
			join refs f on f.from_kind = 'artifact' and f.from_id = a.id::text and f.to_kind = 'issue' and f.to_id = $2
			where a.id = $1::uuid and not exists (select 1 from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null))`, retiredID, x)
	var result string
	if err := database.Pool.QueryRow(t.Context(), `
		select r.id::text from check_results r
		left join graph_nodes n on n.kind = 'result' and n.id = r.id::text
		where r.check_issue_key = $1 and coalesce(n.state, 'live') <> 'gone'
		  and not exists (select 1 from check_result_retractions retracted where retracted.result_id = r.id)
		order by r.id limit 1`, x).Scan(&result); err != nil {
		t.Fatalf("read a live recorded check result for issue X (%s): %v", x, err)
	}
	link("result", result)
	disclosureOracleRequire(t, database, "the linked live result",
		`select exists (select 1 from check_results r
			left join graph_nodes n on n.kind = 'result' and n.id = r.id::text
			where r.id = $1::uuid and r.check_issue_key = $2 and coalesce(n.state, 'live') <> 'gone'
			  and not exists (select 1 from check_result_retractions retracted where retracted.result_id = r.id))`, result, x)
	var sessionDocument, sessionRef string
	if err := database.Pool.QueryRow(t.Context(), `insert into artifacts (session_id, slug, name, kind, created_by) values ('oracle-unplaced-session', 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text, ref_key`).Scan(&sessionDocument, &sessionRef); err != nil {
		t.Fatalf("create the projectless session document: %v", err)
	}
	disclosureOracleExec(t, database, "write the projectless session document's version", `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1::uuid, 1, '# Session notes', '[{"kind":"user","id":"alice"}]')`, sessionDocument)
	link("artifact", sessionRef)
	disclosureOracleRequire(t, database, "the versioned session document with no project",
		`select exists (select 1 from artifacts a join artifact_versions v on v.artifact_id = a.id
			where a.id = $1::uuid and a.session_id = 'oracle-unplaced-session' and a.project_key is null and a.issue_key is null and v.number = 1)`, sessionDocument)
	out := createReferenceAPIComment(t, handler, y, "The outgoing row whose author can be broken.")
	link("comment", out.ID)
	in := createReferenceAPIComment(t, handler, y, "The incoming row cites dispatch://"+x+".")
	manifest.Broken["out"], manifest.Broken["in"] = out.ID, in.ID
	for direction, id := range manifest.Broken {
		var author string
		if err := database.Pool.QueryRow(t.Context(), `select author::text from comments where id = $1::uuid`, id).Scan(&author); err != nil {
			t.Fatalf("read the original author of the %s comment %s: %v", direction, id, err)
		}
		manifest.Authors[direction] = author
	}
}

func disclosureOracleSend(handler http.Handler, read disclosureOracleRead) disclosureOracleAnswer {
	request := httptest.NewRequest(http.MethodGet, read.Target, nil)
	request.Header.Set("X-Dispatch-User", read.Login)
	if read.Trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return disclosureOracleAnswer{Name: read.Name, Status: response.Code, ETag: response.Header().Get("ETag"), Body: response.Body.String()}
}

func disclosureOraclePlan(t *testing.T, handler http.Handler) {
	t.Helper()
	manifest := disclosureOracleJSON[disclosureOracleManifest](t, "DISCLOSURE_ORACLE_MANIFEST")
	labels := make([]string, 0, len(manifest.Issues))
	for label := range manifest.Issues {
		labels = append(labels, label)
	}
	slices.Sort(labels)
	var plan []disclosureOracleRead
	for _, label := range labels {
		v1, v2 := "/api/v1/issues/"+manifest.Issues[label]+"/references", "/api/v2/issues/"+manifest.Issues[label]+"/references"
		for _, login := range manifest.Readers {
			for _, trees := range []bool{false, true} {
				for _, versions := range []string{"", "versions=latest&"} {
					whole := disclosureOracleRead{Name: fmt.Sprintf("%s as %s trees=%t %swhole", label, login, trees, versions), Target: v1 + "?" + strings.TrimSuffix(versions, "&"), Login: login, Trees: trees, Form: "whole"}
					answer := disclosureOracleSend(handler, whole)
					if answer.Status != http.StatusOK && answer.Status != http.StatusForbidden {
						t.Fatalf("%s: status=%d body=%s", whole.Name, answer.Status, answer.Body)
					}
					if login == apitest.ReferencesAccessFirstReader && answer.Status != http.StatusOK {
						t.Fatalf("the author cannot read %s: %s", label, answer.Body)
					}
					whole.Status = answer.Status
					plan = append(plan, whole)
					var lists struct {
						Links      []json.RawMessage `json:"links"`
						LinkedFrom []json.RawMessage `json:"linked_from"`
					}
					if answer.Status == http.StatusOK {
						if err := json.Unmarshal([]byte(answer.Body), &lists); err != nil {
							t.Fatal(err)
						}
					}
					outgoing, incoming := map[string]bool{}, map[string]bool{}
					key := func(raw json.RawMessage) string {
						var row model.ReferenceLink
						if err := json.Unmarshal(raw, &row); err != nil {
							t.Fatal(err)
						}
						if row.Node.Ref != "" {
							return row.Node.Ref
						}
						return row.Node.Kind + " " + row.Node.ID
					}
					var in, members []json.RawMessage
					for _, row := range lists.Links {
						outgoing[key(row)] = true
						var link model.ReferenceLink
						if err := json.Unmarshal(row, &link); err != nil {
							t.Fatal(err)
						}
						if link.Node.Kind == "artifact" {
							members = append(members, row)
						}
					}
					for _, row := range lists.LinkedFrom {
						incoming[key(row)] = true
						if !outgoing[key(row)] {
							in = append(in, row)
						}
					}
					counts := whole
					counts.Name, counts.Target, counts.Form = strings.TrimSuffix(whole.Name, "whole")+"counts", v1+"?"+versions+"counts=only", "counts"
					counts.Total, counts.InTotal = len(lists.Links), len(in)
					plan = append(plan, counts)
					for _, side := range []struct {
						form, query, target string
						rows                []json.RawMessage
					}{{"v1-out", "direction=out", v1 + "?" + versions, lists.Links}, {"v1-in", "direction=in", v1 + "?" + versions, in},
						{"v2-links", "relation=links", v2 + "?", lists.Links}, {"v2-members", "relation=members", v2 + "?", members}, {"v2-linked_from", "relation=linked_from", v2 + "?", lists.LinkedFrom}} {
						if versions != "" && strings.HasPrefix(side.form, "v2-") {
							continue
						}
						offsets := []int{0, 1, max(0, len(side.rows)-1), len(side.rows), len(side.rows) + 5}
						slices.Sort(offsets)
						for _, offset := range slices.Compact(offsets) {
							for _, limit := range []int{1, 2, 50, 200} {
								read := whole
								window := "&limit=" + strconv.Itoa(limit) + "&offset=" + strconv.Itoa(offset)
								read.Name = strings.TrimSuffix(whole.Name, "whole") + side.form + window
								read.Target, read.Form, read.Total, read.Offset, read.Limit = side.target+side.query+window, side.form, len(side.rows), offset, limit
								read.Rows = side.rows[min(offset, len(side.rows)):min(offset+limit, len(side.rows))]
								if read.Form == "v1-out" {
									for _, row := range read.Rows {
										read.Also = append(read.Also, incoming[key(row)])
									}
								}
								plan = append(plan, read)
							}
						}
					}
				}
			}
		}
	}
	disclosureOracleWrite(t, "DISCLOSURE_ORACLE_PLAN", plan)
	t.Logf("planned %d responses from the base whole reads", len(plan))
}

func disclosureOracleCheck(t *testing.T, read disclosureOracleRead, answer disclosureOracleAnswer) {
	t.Helper()
	if answer.Status != read.Status {
		t.Fatalf("%s: status=%d, want %d: %s", read.Name, answer.Status, read.Status, answer.Body)
	}
	if answer.Status != http.StatusOK {
		return
	}
	if answer.ETag == "" {
		t.Fatalf("%s has no ETag", read.Name)
	}
	if read.Form == "whole" {
		return
	}
	if read.Form == "counts" {
		var counts struct {
			Out       int  `json:"references_count"`
			In        int  `json:"referenced_by_count"`
			Truncated bool `json:"truncated"`
		}
		if err := json.Unmarshal([]byte(answer.Body), &counts); err != nil {
			t.Fatal(err)
		}
		if counts.Out != read.Total || counts.In != read.InTotal || counts.Truncated {
			t.Fatalf("%s: counts=%+v, want %d out and %d in", read.Name, counts, read.Total, read.InTotal)
		}
		return
	}
	var page struct {
		Items  []json.RawMessage `json:"items"`
		Total  int               `json:"total"`
		Limit  int               `json:"limit"`
		Offset int               `json:"offset"`
	}
	if err := json.Unmarshal([]byte(answer.Body), &page); err != nil {
		t.Fatal(err)
	}
	if page.Total != read.Total || page.Limit != read.Limit || page.Offset != read.Offset || len(page.Items) != len(read.Rows) {
		t.Fatalf("%s: got %d of %d at limit=%d offset=%d, want %d of %d at limit=%d offset=%d", read.Name,
			len(page.Items), page.Total, page.Limit, page.Offset, len(read.Rows), read.Total, read.Limit, read.Offset)
	}
	for index, raw := range page.Items {
		var got, want map[string]any
		if strings.HasPrefix(read.Form, "v1-") {
			var row struct {
				Row  json.RawMessage `json:"row"`
				Also bool            `json:"also_references"`
			}
			if err := json.Unmarshal(raw, &row); err != nil {
				t.Fatal(err)
			}
			wantAlso := read.Form == "v1-out" && read.Also[index]
			if row.Also != wantAlso {
				t.Fatalf("%s row %d: also_references=%t, want %t", read.Name, index, row.Also, wantAlso)
			}
			raw = row.Row
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(read.Rows[index], &want); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(read.Form, "v2-") {
			delete(got, "artifact")
			delete(got, "name_tree")
			delete(want, "name_tree")
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s row %d differs from the base whole read: got %s, want %s", read.Name, index, raw, read.Rows[index])
		}
	}
}

func disclosureOracleErrors(t *testing.T, handler http.Handler) {
	t.Helper()
	manifest := disclosureOracleJSON[disclosureOracleManifest](t, "DISCLOSURE_ORACLE_MANIFEST")
	plan := disclosureOracleJSON[[]disclosureOracleRead](t, "DISCLOSURE_ORACLE_PLAN")
	broken := manifest.Broken[os.Getenv("DISCLOSURE_ORACLE_BROKEN_DIRECTION")]
	if broken == "" {
		t.Fatal("DISCLOSURE_ORACLE_BROKEN_DIRECTION must name a seeded broken row")
	}
	file, err := os.Open(os.Getenv("DISCLOSURE_ORACLE_BASELINE"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	failed, err := os.Open(os.Getenv("DISCLOSURE_ORACLE_ERROR_BASELINE"))
	if err != nil {
		t.Fatal(err)
	}
	defer failed.Close()
	errors := json.NewDecoder(failed)
	var v1Failures, v2Failures int
	for _, read := range plan {
		var before, base disclosureOracleAnswer
		if err := decoder.Decode(&before); err != nil {
			t.Fatal(err)
		}
		if err := errors.Decode(&base); err != nil {
			t.Fatal(err)
		}
		if before.Name != read.Name || base.Name != read.Name {
			t.Fatalf("baseline %q and error baseline %q do not match %q", before.Name, base.Name, read.Name)
		}
		answer := disclosureOracleSend(handler, read)
		if strings.HasPrefix(read.Target, "/api/v1/") {
			if base.Status == http.StatusInternalServerError {
				v1Failures++
			}
			if answer != base {
				t.Errorf("%s differs from the old build with the same broken actor: got %+v, want %+v", read.Name, answer, base)
			}
			continue
		}
		wantFailure := false
		for _, row := range read.Rows {
			var link model.ReferenceLink
			if err := json.Unmarshal(row, &link); err != nil {
				t.Fatal(err)
			}
			wantFailure = wantFailure || link.Node.Kind == "comment" && link.Node.ID == broken
		}
		if wantFailure {
			v2Failures++
			if answer.Status != http.StatusInternalServerError {
				t.Errorf("%s: broken actor answers %d, want 500: %s", read.Name, answer.Status, answer.Body)
			}
		} else if answer != before {
			t.Errorf("%s changed outside the broken row's page: got %+v, want %+v", read.Name, answer, before)
		}
	}
	if v1Failures == 0 || v2Failures == 0 {
		t.Fatalf("the broken actor reached %d v1 failures and %d v2 pages, want both nonzero", v1Failures, v2Failures)
	}
}
