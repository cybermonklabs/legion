package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// Each side's database makes ids of its own, and a server can put rows in the order of theirs: the
// answers, and the numbers of the rows written in that order, would differ between two sides of one code.
func TestRowsInTheOrderOfTheirRandomIDsLieAlikeOnBothSides(t *testing.T) {
	t.Parallel()
	maker := func() *stub {
		s := newStub(t, `create table asks (id uuid primary key default gen_random_uuid(), question text not null);
			create table ended (seq bigint generated always as identity primary key, question text not null)`)
		s.mux.HandleFunc("POST /asks", func(w http.ResponseWriter, r *http.Request) {
			s.answers(w, r, http.StatusCreated, `with made as (insert into asks (question) select 'question ' || n from generate_series(1, 4) n returning id),
				named as (insert into asks (id, question) select gen_random_uuid(), 'named ' || n from generate_series(1, 4) n returning id)
				select '{}'::jsonb from (select count(*) from made) m, (select count(*) from named) n`)
		})
		s.mux.HandleFunc("POST /end", func(w http.ResponseWriter, r *http.Request) {
			s.answers(w, r, http.StatusOK, `with ending as (insert into ended (question) select question from asks order by id returning seq)
				select jsonb_build_object('ended', (select count(*) from ending), 'asks', (select jsonb_agg(question order by id) from asks))`)
		})
		return s
	}
	noneFound(t, sendTo(t, maker(), maker(),
		sidebyside.Request{Mount: "POST /asks", Method: http.MethodPost, Target: "/asks", Writes: true},
		sidebyside.Request{Mount: "POST /end", Method: http.MethodPost, Target: "/end", Writes: true}))
}

func TestEachSidesControlServerIsToldTheLineItIsSent(t *testing.T) {
	t.Parallel()
	left, right := newStub(t, ""), newStub(t, "")
	for _, s := range []*stub{left, right} {
		s.mux.HandleFunc("GET /notes", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	}
	read := sidebyside.Request{Mount: "GET /notes", Method: http.MethodGet, Target: "/notes"}
	noneFound(t, sendTo(t, left, right, read, read))
	for _, s := range []*stub{left, right} {
		if told := strings.Join(s.lines, ", "); told != "0, 1" {
			t.Errorf("the control server was told %q, want each line before its request", told)
		}
	}
}

// A request can name a time that an earlier answer showed, such as the answer it means to replace. Each
// side stamped its own.
func TestATimeAnAnswerShowedIsSentBackAsEachSidesOwn(t *testing.T) {
	t.Parallel()
	server := func(at string) *stub {
		s := newStub(t, "")
		s.mux.HandleFunc("GET /ask", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answered_at":"` + at + `"}`))
		})
		s.mux.HandleFunc("PUT /ask", func(w http.ResponseWriter, r *http.Request) {
			var body strings.Builder
			_ = r.Write(&body)
			if !strings.Contains(body.String(), `{"expected_answer_at":"`+at+`","due":"2027-01-01T00:00:00Z"}`) {
				w.WriteHeader(http.StatusConflict)
			}
		})
		return s
	}
	const recorded = "2026-12-28T10:00:00.190121Z"
	left, right := server("2026-12-28T10:05:00.5Z"), server("2026-12-28T10:05:00.52Z")
	log := sendTo(t, left, right,
		sidebyside.Request{Mount: "GET /ask", Method: http.MethodGet, Target: "/ask", Setup: 1,
			Answer: &sidebyside.Answer{Status: http.StatusOK, Body: []byte(`{"answered_at":"` + recorded + `"}`)}},
		sidebyside.Request{Mount: "PUT /ask", Method: http.MethodPut, Target: "/ask", Writes: true,
			Body: []byte(`{"expected_answer_at":"` + recorded + `","due":"2027-01-01T00:00:00Z"}`), Answer: &sidebyside.Answer{Status: http.StatusOK}})
	if len(log.ServedOtherwise) != 0 {
		t.Errorf("served otherwise: %+v, want each side sent the time it stamped itself", log.ServedOtherwise)
	}
}

// A time is written without its fraction's last zeros, so two texts that say the same can have two sizes.
func TestADocumentsSizeIsHeldToItsTextOnceTheTimesInItAreMatched(t *testing.T) {
	t.Parallel()
	shapes := map[string]tableShape{
		"artifact_versions": {Name: "artifact_versions", Key: []string{"id"}},
		"events":            {Name: "events", Key: []string{"id"}},
	}
	wrote := func(id, answeredAt, said string, size string) []change {
		return []change{
			{Table: "artifact_versions", Op: "INSERT", New: row("id", id, "markdown", "An answer at "+answeredAt+": "+said+".")},
			{Table: "events", Op: "INSERT", New: map[string]any{"id": "e1", "issue_key": "A-1", "seq": 5, "type": "artifact.version", "payload": map[string]any{"version": map[string]any{"size": json.Number(size)}}}},
		}
	}
	const was, long, short = "2026-12-27T10:00:00.123456Z", "2026-12-27T10:00:02.123456Z", "2026-12-27T10:00:02.12345Z"
	const left, right = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	envelope := func(size string) sidebyside.Published {
		return sidebyside.Published{Outbox: []json.RawMessage{json.RawMessage(`{"payload":"{\"version\":{\"size\":` + size + `}}"}`)}}
	}
	run := onePlainRequest()
	namedOnly(t, run.rows(0, shapes, wrote(left, was, "Left", "47"), wrote(right, short, "Left", "46")))
	namedOnly(t, run.published(0, envelope("47"), envelope("46")))
	namedOnly(t, run.published(0, envelope("47"), envelope("45")), "published outbox /0/payload")
	namedOnly(t, onePlainRequest().rows(0, shapes, wrote(left, was, "Left", "47"), wrote(right, short, "Left", "45")), "event artifact.version #5 of issue A-1 column payload")
	namedOnly(t, onePlainRequest().rows(0, shapes, wrote(left, was, "Left", "47"), wrote(right, long, "Left", "46")), "event artifact.version #5 of issue A-1 column payload")
}

// A block's place counts the bytes before it in its document's text, so a time there that one side writes
// a zero shorter moves the place: by that much, and behind that time alone.
func TestABlocksPlaceIsHeldToItsTextOnceTheTimesInItAreMatched(t *testing.T) {
	t.Parallel()
	shapes := map[string]tableShape{"artifact_versions": {Name: "artifact_versions", Key: []string{"id"}}}
	wrote := func(id, answeredAt string) []change {
		return []change{{Table: "artifact_versions", Op: "INSERT", New: row("id", id, "markdown", "One.\n\nAn answer at "+answeredAt+".\n\nTwo.\n")}}
	}
	const was, short = "2026-12-27T10:00:00.123456Z", "2026-12-27T10:00:02.12345Z"
	const left, right = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	blocks := func(places ...int) answer {
		var held []string
		for k := 0; k < len(places); k += 2 {
			held = append(held, fmt.Sprintf(`{"type":"paragraph","from":%d,"to":%d}`, places[k], places[k+1]))
		}
		return jsonAnswer(http.StatusOK, "["+strings.Join(held, ",")+"]")
	}
	onBase := blocks(0, 4, 6, 47, 49, 53)
	run := onePlainRequest()
	namedOnly(t, run.answers(0, onBase, blocks(0, 4, 6, 46, 48, 52)), "body /1/to", "body /2/from", "body /2/to")
	namedOnly(t, run.rows(0, shapes, wrote(left, was), wrote(right, short)))
	namedOnly(t, run.answers(0, onBase, blocks(0, 4, 6, 46, 48, 52)))
	namedOnly(t, run.answers(0, onBase, blocks(0, 4, 6, 46, 48, 53)), "body /1/to", "body /2/from")
	namedOnly(t, run.answers(0, onBase, blocks(0, 3, 5, 46, 48, 52)), "body /0/to", "body /1/from", "body /1/to", "body /2/from", "body /2/to")
}
