package api

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAPatchWritesOnlyTheLinksThatChange(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	key := createTestIssue(t, handler, "LINKED", "Linked work")
	if _, err := database.Pool.Exec(t.Context(), `create table link_writes (op text not null, url text not null);
		create function note_link_write() returns trigger language plpgsql as $$ begin
			insert into link_writes values (tg_op, case when tg_op = 'DELETE' then old.url else new.url end);
			return null;
		end $$;
		create trigger note_link_write after insert or update or delete on issue_external_links for each row execute function note_link_write()`); err != nil {
		t.Fatal(err)
	}
	link := func(number int) model.ExternalLink {
		return model.ExternalLink{URL: fmt.Sprintf("https://example.com/work/%d", number), Kind: "url"}
	}
	note := model.ExternalLink{URL: link(2).URL, Kind: "note"}
	for _, step := range []struct {
		name          string
		links, answer []model.ExternalLink
		writes        map[string]int64
	}{
		{"the first links", []model.ExternalLink{link(1), link(2), link(3)}, []model.ExternalLink{link(1), link(2), link(3)}, map[string]int64{"INSERT": 3}},
		{"one more, in another order", []model.ExternalLink{link(4), link(3), link(1), link(2)}, []model.ExternalLink{link(1), link(2), link(3), link(4)}, map[string]int64{"INSERT": 1}},
		{"the same again", []model.ExternalLink{link(1), link(2), link(3), link(4)}, []model.ExternalLink{link(1), link(2), link(3), link(4)}, map[string]int64{}},
		{"another kind of one", []model.ExternalLink{link(1), note, link(3), link(4)}, []model.ExternalLink{link(1), note, link(3), link(4)}, map[string]int64{"INSERT": 1, "DELETE": 1}},
		{"one for another", []model.ExternalLink{link(1), note, link(3), link(5)}, []model.ExternalLink{link(1), note, link(3), link(5)}, map[string]int64{"INSERT": 1, "DELETE": 1}},
		{"none", []model.ExternalLink{}, []model.ExternalLink{}, map[string]int64{"DELETE": 4}},
	} {
		response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"external_links": step.links}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", step.name, response.Code, response.Body.String())
		}
		if answered := decodeBody[model.Issue](t, response).ExternalLinks; !slices.Equal(answered, step.answer) {
			t.Errorf("%s: the answer holds %v, want %v", step.name, answered, step.answer)
		}
		if read := readTestIssue(t, handler, key).ExternalLinks; !slices.Equal(read, step.answer) {
			t.Errorf("%s: a read finds %v, want %v", step.name, read, step.answer)
		}
		writes := map[string]int64{}
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			if rows := countRows(t, database, `select count(*) from link_writes where op = $1`, op); rows != 0 {
				writes[op] = rows
			}
		}
		if !maps.Equal(writes, step.writes) {
			t.Errorf("%s: the patch wrote the rows %v, want %v", step.name, writes, step.writes)
		}
		if _, err := database.Pool.Exec(t.Context(), `truncate link_writes`); err != nil {
			t.Fatal(err)
		}
	}
}
