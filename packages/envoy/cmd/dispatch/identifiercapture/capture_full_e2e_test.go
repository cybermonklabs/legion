//go:build e2e

package identifiercapture

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// valueForm is one spelling a slot's value is captured in: the bytes it puts inside the value.
type valueForm struct {
	name, insert, note string
}

// sForms are the forms of a %s slot (and of a concatenated one), qForms those of a %q slot, which
// adds the backslash before a lone CR that %q writes as \\\r.
func sForms() []valueForm {
	return []valueForm{
		{"lone-cr", "\r", "a lone CR inside the value"},
		{"crlf", "\r\n", "a CR LF inside the value"},
		{"backslash-r", `\r`, "a literal backslash and r inside the value (%s keeps it, %q writes \\\\r)"},
	}
}

func qForms() []valueForm {
	return append(sForms(), valueForm{"backslash-lone-cr", "\\\r", "a literal backslash then a lone CR inside the value, which %q writes as \\\\\\r"})
}

// crForms are the forms that hold a CR. A template whose check reads the value's slug answers only
// these (a literal r is a slug letter), and so does one whose check takes a backslash in the value.
func crForms() []valueForm {
	forms := []valueForm{}
	for _, form := range qForms() {
		if form.name != "backslash-r" {
			forms = append(forms, form)
		}
	}
	return forms
}

func within(prefix string, form valueForm, suffix string) string {
	return prefix + form.insert + suffix
}

// pathValue writes value as one escaped path segment.
func pathValue(value string) string {
	return url.PathEscape(value)
}

// run captures one variant in a subtest of its own, so a variant the warning build answers in a way
// the capture did not expect fails alone and is listed with its reason.
func (r *rig) run(name string, capture func()) {
	parent := r.t
	ok := parent.Run(name, func(t *testing.T) {
		r.t = t
		defer func() { r.t = parent }()
		capture()
	})
	if !ok {
		r.notCaptured(name, "the capture subtest failed; the run's log names what the warning build answered")
	}
}

func (r *rig) exec(statement string, args ...any) {
	r.t.Helper()
	if _, err := r.db.Exec(r.ctx, statement, args...); err != nil {
		r.t.Fatalf("seed the isolated database (%s): %v", strings.Fields(statement)[0], err)
	}
}

func (r *rig) newProject() string {
	r.projects++
	n := r.projects
	key := fmt.Sprintf("K%c%c%c", 'A'+n/676%26, 'A'+n/26%26, 'A'+n%26)
	r.project(key)
	return key
}

func (r *rig) newIssue(fields map[string]any) string {
	r.t.Helper()
	project := r.newProject()
	body := map[string]any{"project": project, "title": "Capture issue " + project, "spec": "A spec\n", "force": true}
	for name, value := range fields {
		body[name] = value
	}
	return decode[createdIssue](r.t, r.seed(http.MethodPost, "/api/v1/issues", body, http.StatusCreated)).Key
}

func (r *rig) issueImage(owner, name string) uploaded {
	r.t.Helper()
	body, contentType := multipartBody(r.t, map[string]string{"name": name}, "capture.png", "image/png", pngBytes("pixels "+name))
	return decode[uploaded](r.t, r.seedRaw(http.MethodPost, owner+"/artifacts", contentType, bytes.NewReader(body), http.StatusCreated, nil))
}

func agentActor(id string) map[string]any {
	return map[string]any{"kind": "session", "id": id}
}

func notes(slot string, form valueForm, route string) map[string]any {
	return map[string]any{"slot": slot, "form": form.note, "route": route}
}

func (r *rig) captureFull() {
	r.captureT15(false)
	r.captureResultRefusals()
	r.captureAccepted()
	r.captureStderr()
	r.captureT1()
	r.captureT2()
	r.captureT4()
	r.captureUploadNames()
	r.captureRenames()
	r.captureT14()
	r.captureGroups()
	r.captureRemovals()
	r.captureReviews()
	r.captureT27()
	r.captureT29()
	r.captureT31()
	r.captureSlugReferences()
	r.captureT35()
	r.captureSpecForm()
	r.captureMarks()
	r.captureDaemonWrites()
	r.recordNotCaptured()
}

// recordNotCaptured lists each template row stored under a key that this capture does not make,
// and the stored-keyed forms no request reaches, with why.
func (r *rig) recordNotCaptured() {
	r.notCaptured("stored-refusal-T3", "T3 (`%s is already linked from another issue`) is answered only when another issue's insert of the same URL commits between this patch's read and its insert: a race; the API row seeds its stored answer")
	r.notCaptured("stored-refusal-T28-artifacts-go-276", "T28's artifacts.go:276 form is written fresh by the recovery replay of a keyed upload and is never stored under a key")
	r.notCaptured("stored-refusal-T30", "deferred to the native/race capture (the plan's approved-packet additions: a W/B stored CLAIM_CONTENDED with a lone-CR holder ID): CLAIM_CONTENDED is answered only when the claim's holder changes twice while one request runs, a race this sequential capture does not drive")
	r.notCaptured("stored-refusal-T32", "T32 ANSWERED_ASK_KEPT names an ask or block address, a stored slug or an agent document's session id, and no current writer makes such an address with a lone CR; the API row seeds its stored answer")
	r.notCaptured("stored-refusal-T49", "deferred to the native-listener capture (the plan's approved-packet additions: NOT_REMOVABLE with the registered notifications.dispatch.>.<lone-CR-token> topic): the topic is held by a native listener with a verified Dispatch identity, which this capture's registry stand-in is not")
	r.notCaptured("stored-refusal-T7-s1-retired-name", "T7's stored slot is a retired decisions document's name, which no warning-build writer makes (decisionsAreNodes refuses the upload), and retiredDocumentRefusal prints the write's name or the ASCII slug")
	for _, id := range []string{"T7", "T10", "T11", "T13"} {
		r.notCaptured("stored-refusal-"+id+"-r1-backslash-r", id+" is answered only for a name whose slug is a decisions or role document's slug; a literal r is a slug letter, so the backslash-r form gives another slug and no such refusal")
	}
	for _, id := range []string{"T17", "T42", "T43", "T47", "T48"} {
		r.notCaptured("stored-refusal-"+id, id+" is never stored under a key (an unkeyed route, a GET, a refusal outside the keyed layer, or a 5xx): it has no stored or replayed fixture")
	}
}

// captureResultRefusals captures refusal-v1 and refusal-v2: each version's 400 RESULT_INPUT for a
// result whose screenshot reference a lone CR breaks, with no Idempotency-Key.
func (r *rig) captureResultRefusals() {
	r.run("refusal-v1-v2", func() {
		key, shot := r.resultIssue(r.nextKey())
		half := len(shot) / 2
		for _, version := range []string{"v1", "v2"} {
			for _, form := range []struct{ name, value, note string }{
				{"leading-lone-cr", "\r" + shot, "a lone CR before the reference"},
				{"interior-lone-cr", shot[:half] + "\r" + shot[half:], "a lone CR inside the reference"},
			} {
				a := r.capture(cmdFixtures, "refusal-"+version+"-"+form.name, exchange{
					method: http.MethodPost, path: "/api/" + version + "/issues/" + key + "/results",
					body: jsonBody(r.t, resultRequest(form.value)), credential: "person",
				}, map[string]any{"form": form.note, "route": "POST /api/" + version + "/issues/{key}/results", "expected_code": "RESULT_INPUT"})
				if code, _ := shape(a.status, a.header, a.body)["code"].(string); a.status != http.StatusBadRequest || code != "RESULT_INPUT" {
					r.t.Errorf("refusal-%s-%s answered %d %s, want 400 RESULT_INPUT", version, form.name, a.status, code)
				}
			}
		}
	})
}

func (r *rig) nextKey() string {
	r.projects++
	n := r.projects
	return fmt.Sprintf("K%c%c%c", 'A'+n/676%26, 'A'+n/26%26, 'A'+n%26)
}

// dbNow reads the database's clock, the clock every generated time is stamped by.
func (r *rig) dbNow() time.Time {
	r.t.Helper()
	var now time.Time
	if err := r.db.QueryRow(r.ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		r.t.Fatal(err)
	}
	return now
}

// bindings names each generated value of an accepted answer by the stored column that holds it,
// and each time by the window of the database's clock around the request.
func bindings(t *testing.T, body []byte, columns map[string]string, before, after time.Time) []map[string]any {
	t.Helper()
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("an accepted answer is no JSON: %v", err)
	}
	var bound []map[string]any
	var walk func(path string, node any)
	walk = func(path string, node any) {
		switch typed := node.(type) {
		case map[string]any:
			for name, child := range typed {
				walk(path+"."+name, child)
			}
		case []any:
			for index, child := range typed {
				walk(fmt.Sprintf("%s[%d]", path, index), child)
			}
		case string:
			binding := map[string]any{"field": strings.TrimPrefix(path, ".")}
			matched := false
			for column, stored := range columns {
				if stored == typed {
					binding["column"] = column
					matched = true
				}
			}
			if at, err := time.Parse(time.RFC3339Nano, typed); err == nil {
				binding["time_window"] = map[string]any{"from": before.UTC().Format(time.RFC3339Nano), "to": after.UTC().Format(time.RFC3339Nano), "inside": !at.Before(before.Add(-time.Second)) && !at.After(after.Add(time.Second))}
				matched = true
			}
			if matched {
				bound = append(bound, binding)
			}
		case float64:
			for column, stored := range columns {
				if stored == fmt.Sprint(typed) {
					bound = append(bound, map[string]any{"field": strings.TrimPrefix(path, "."), "column": column})
				}
			}
		}
	}
	walk("", value)
	return bound
}

// captureAccepted captures accepted-upload and accepted-result for each version: the ordinary
// answer and the accepted warning-stage lone-CR form (row 9's upload name, row 21's after-ref
// screenshot), each generated field bound to its stored column or its time window.
func (r *rig) captureAccepted() {
	r.run("accepted-upload", func() {
		key := r.newIssue(nil)
		for _, version := range []string{"v1", "v2"} {
			for _, form := range []struct{ name, value, note string }{
				{"ordinary", "notes " + version + ".md", "an ordinary name"},
				{"lone-cr", "notes\r" + version + ".md", "an interior lone CR in the name, which the warning build accepts and warns of"},
			} {
				before := r.dbNow()
				fixture := "accepted-upload-" + version + "-" + form.name
				a := r.capture(cmdFixtures, fixture, exchange{
					method: http.MethodPost, path: "/api/" + version + "/issues/" + key + "/artifacts",
					body: jsonBody(r.t, map[string]any{"name": form.value, "content": "# Notes\n\nAccepted.\n", "actor": agentActor("capture-uploader-session")}), credential: "person",
				}, map[string]any{"form": form.note, "route": "POST /api/" + version + "/issues/{key}/artifacts"})
				after := r.dbNow()
				if a.status != http.StatusCreated {
					r.t.Errorf("%s answered %d, want 201", fixture, a.status)
					continue
				}
				columns := map[string]string{}
				var id, slug, name, refKey string
				if err := r.db.QueryRow(r.ctx, `select id::text, slug, name, ref_key from artifacts where issue_key = $1 and name = $2`, key, strings.TrimSpace(form.value)).Scan(&id, &slug, &name, &refKey); err != nil {
					r.t.Fatalf("read the uploaded artifact: %v", err)
				}
				columns["artifacts.id"], columns["artifacts.slug"], columns["artifacts.name"], columns["artifacts.ref_key"] = id, slug, name, refKey
				var number int
				var versionID string
				if err := r.db.QueryRow(r.ctx, `select id::text, number from artifact_versions where artifact_id = $1 order by number desc limit 1`, id).Scan(&versionID, &number); err != nil {
					r.t.Fatalf("read the uploaded version: %v", err)
				}
				columns["artifact_versions.id"], columns["artifact_versions.number"] = versionID, fmt.Sprint(number)
				r.writeBindings(fixture, bindings(r.t, a.body, columns, before, after))
			}
		}
	})
	r.run("accepted-result", func() {
		key, shot := r.resultIssue(r.nextKey())
		for _, version := range []string{"v1", "v2"} {
			for _, form := range []struct{ name, value, note string }{
				{"ordinary", shot, "an ordinary screenshot reference"},
				{"after-ref-lone-cr", shot + "\r", "a lone CR after the reference, which the warning build accepts and warns of"},
				{"after-ref-tail-lone-cr", shot + "\rtail", "a lone CR and text after the reference, which the warning build accepts and warns of"},
			} {
				before := r.dbNow()
				fixture := "accepted-result-" + version + "-" + form.name
				a := r.capture(cmdFixtures, fixture, exchange{
					method: http.MethodPost, path: "/api/" + version + "/issues/" + key + "/results",
					body: jsonBody(r.t, resultRequest(form.value)), credential: "person",
				}, map[string]any{"form": form.note, "route": "POST /api/" + version + "/issues/{key}/results"})
				after := r.dbNow()
				if a.status != http.StatusCreated {
					r.t.Errorf("%s answered %d, want 201", fixture, a.status)
					continue
				}
				var recorded struct {
					Result struct {
						ID string `json:"id"`
					} `json:"result"`
				}
				if err := json.Unmarshal(a.body, &recorded); err != nil || recorded.Result.ID == "" {
					r.t.Fatalf("%s names no result id: %v", fixture, err)
				}
				columns := map[string]string{"check_results.id": recorded.Result.ID}
				var artifactID, blockID, seq string
				if err := r.db.QueryRow(r.ctx, `select check_artifact_id::text, check_block_id, coalesce(event_seq::text, '') from check_results where id = $1::uuid`, recorded.Result.ID).Scan(&artifactID, &blockID, &seq); err != nil {
					r.t.Fatalf("read the recorded result: %v", err)
				}
				columns["check_results.check_artifact_id"], columns["check_results.check_block_id"], columns["check_results.event_seq"] = artifactID, blockID, seq
				r.writeBindings(fixture, bindings(r.t, a.body, columns, before, after))
			}
		}
	})
}

func (r *rig) writeBindings(fixture string, bound []map[string]any) {
	path := filepath.Join(r.out, cmdFixtures, fixture+".meta.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatal(err)
	}
	var meta map[string]any
	if err := json.Unmarshal(raw, &meta); err != nil {
		r.t.Fatal(err)
	}
	meta["generated"] = bound
	raw, err = json.MarshalIndent(meta, "", "  ")
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		r.t.Fatal(err)
	}
	for index, record := range r.records {
		if record["fixture"] == fixture {
			r.records[index]["generated"] = bound
		}
	}
}

// stderrSlice sends e with a distinct User-Agent and answers the complete lines the warning process
// wrote to stderr from the request's start until its access line.
func (r *rig) stderrSlice(name string, e exchange) (answer, string) {
	r.t.Helper()
	e.userAgent = "l3242-capture-" + name + "-" + randomHex(r.t, 6)
	from := r.stderr.Len()
	a := r.capture(cmdFixtures, "stderr-request-"+name, e, map[string]any{"purpose": "the request whose stderr lines " + name + ".stderr holds"})
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(r.stderr.String()[from:], e.userAgent) {
		if time.Now().After(deadline) {
			r.t.Fatalf("the warning process wrote no access line for %s", name)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return a, e.userAgent
}

// captureStderr captures warning.stderr (an accepted lone-CR write), access.stderr (a lone-CR
// follower path) and silence.stderr (the ordinary, LF and CR LF twins of the warning write): the
// private raw lines with their digest, and a public copy whose synthetic markers are fixed.
func (r *rig) captureStderr() {
	r.run("stderr", func() {
		project := r.newProject()
		key := r.newIssue(nil)
		ask := decode[struct {
			ID string `json:"id"`
		}](r.t, r.seedAgent(http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
			"question": "Ship it?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}, "actor": agentActor("capture-asker-session"),
		}, http.StatusCreated)).ID
		write := func(label string) exchange {
			return exchange{method: http.MethodPost, path: "/api/v1/issues", credential: "person",
				body: jsonBody(r.t, map[string]any{"project": project, "title": "Labelled " + randomHex(r.t, 3), "force": true, "labels": []string{label}, "actor": agentActor("capture-labeller-session")})}
		}
		type slice struct {
			fixture, request string
			e                exchange
		}
		groups := map[string][]slice{
			"warning": {{"warning", "lone-cr-label", write("Plain\rlabel")}},
			"access":  {{"access", "lone-cr-follower-path", exchange{method: http.MethodPut, path: "/api/v1/asks/" + ask + "/followers/" + pathValue("session\rfollower"), credential: "person"}}},
			"silence": {
				{"silence", "ordinary-label", write("Plain label")},
				{"silence", "lf-label", write("Plain\nlabel")},
				{"silence", "crlf-label", write("Plain\r\nlabel")},
			},
		}
		for _, group := range []string{"warning", "access", "silence"} {
			var raw strings.Builder
			substitutions := map[string]string{}
			statuses := []map[string]any{}
			for _, each := range groups[group] {
				from := r.stderr.Len()
				a, userAgent := r.stderrSlice(each.request, each.e)
				lines := r.stderr.String()[from:]
				if cut := strings.LastIndex(lines, "\n"); cut >= 0 {
					lines = lines[:cut+1]
				}
				raw.WriteString(lines)
				substitutions[userAgent] = "l3242-capture-" + each.request + "-UA"
				statuses = append(statuses, map[string]any{"request": each.request, "status": a.status})
			}
			private := filepath.Join(r.out, "private", group+".stderr.raw")
			if err := os.WriteFile(private, []byte(raw.String()), 0o600); err != nil {
				r.t.Fatal(err)
			}
			public := raw.String()
			substitutions[r.base] = "http://127.0.0.1:CAPTURE_PORT"
			substitutions["127.0.0.1:"+fmt.Sprint(r.port)] = "127.0.0.1:CAPTURE_PORT"
			for marker, fixed := range substitutions {
				public = strings.ReplaceAll(public, marker, fixed)
			}
			path := filepath.Join(r.out, cmdFixtures, group+".stderr")
			if err := os.WriteFile(path, []byte(public), 0o644); err != nil {
				r.t.Fatal(err)
			}
			warned := strings.Count(public, "a write's identifier holds a lone carriage return")
			meta := map[string]any{
				"fixture": group + ".stderr", "directory": cmdFixtures, "warning_commit": warningCommit,
				"command":                "the warning process's stderr, written to a private file; the requests are the stderr-request-* fixtures beside it",
				"substitutions":          substitutions,
				"sha256":                 fileSHA(r.t, path),
				"private_raw":            "private/" + group + ".stderr.raw",
				"private_raw_sha256":     fileSHA(r.t, private),
				"content_type":           "text/plain; slog text lines",
				"identifier_warnings":    warned,
				"requests":               statuses,
				"process_exit_status_in": "capture-index.json timings.exit_status",
			}
			encoded, err := json.MarshalIndent(meta, "", "  ")
			if err != nil {
				r.t.Fatal(err)
			}
			if err := os.WriteFile(path+".meta.json", append(encoded, '\n'), 0o644); err != nil {
				r.t.Fatal(err)
			}
			r.records = append(r.records, meta)
			switch {
			case group == "silence" && warned != 0:
				r.t.Errorf("silence.stderr holds %d identifier warnings, want none", warned)
			case group != "silence" && warned != 1:
				r.t.Errorf("%s.stderr holds %d identifier warnings, want one", group, warned)
			}
		}
	})
}

func (r *rig) captureT1() {
	for _, form := range sForms() {
		r.run("T1/r1-actor-id-"+form.name, func() {
			key := r.newIssue(map[string]any{"labels": []string{"legion"}})
			r.exec(`insert into project_role_holder_marks (project_key) values ($1)`, strings.Split(key, "-")[0])
			r.keyed("T1", "r1-actor-id-"+form.name, "DOCUMENT_WRITER_NOT_ARCHITECT", exchange{
				method: http.MethodPost, path: "/api/v1/issues/" + key + "/artifacts", credential: "agent",
				body: jsonBody(r.t, map[string]any{"name": "verification.md", "content": twoChecks, "actor": agentActor(within("capture-writer", form, "session"))}),
			}, notes("Session %s (body actor.id, request, untrimmed)", form, "POST /api/v1/issues/{key}/artifacts"))
		})
		r.run("T1/s5-architect-"+form.name, func() {
			key := r.newIssue(map[string]any{"labels": []string{"legion"}})
			r.exec(`insert into project_role_holder_marks (project_key) values ($1)`, strings.Split(key, "-")[0])
			r.exec(`insert into issue_role_session_holders (issue_key, role, session) values ($1, 'architect', $2)`, key, within("capture-architect", form, "session"))
			r.keyed("T1", "s5-architect-"+form.name, "DOCUMENT_WRITER_NOT_ARCHITECT", exchange{
				method: http.MethodPost, path: "/api/v1/issues/" + key + "/artifacts", credential: "agent",
				body: jsonBody(r.t, map[string]any{"name": "verification.md", "content": twoChecks, "actor": agentActor("capture-writer-session")}),
			}, merge(notes("the architects list (`session <id> on <issue>`, stored issue_role_session_holders.session, seeded directly: role-holder publication refuses a CR)", form, "POST /api/v1/issues/{key}/artifacts"), map[string]any{"seed": "direct insert into issue_role_session_holders"}))
		})
	}
}

func (r *rig) captureT2() {
	forms := []struct {
		valueForm
		url string
	}{
		{valueForm{"trailing-lone-cr", "", "a lone CR after the URL, which the URL check trims and the link keeps"}, "https://example.test/capture-t2/%s\r"},
		{valueForm{"trailing-crlf", "", "a CR LF after the URL, which the URL check trims and the link keeps"}, "https://example.test/capture-t2/%s\r\n"},
		{valueForm{"interior-backslash-r", "", "a literal backslash and r inside the URL's path"}, "https://example.test/capture-t2/%s\\rpath"},
	}
	for _, form := range forms {
		r.run("T2/r1-url-"+form.name, func() {
			link := fmt.Sprintf(form.url, randomHex(r.t, 4))
			holder := r.newIssue(nil)
			r.seed(http.MethodPatch, "/api/v1/issues/"+holder, map[string]any{"external_links": []map[string]string{{"url": link}}}, http.StatusOK)
			key := r.newIssue(nil)
			r.keyed("T2", "r1-url-"+form.name, "EXTERNAL_LINK_TAKEN", exchange{
				method: http.MethodPatch, path: "/api/v1/issues/" + key, credential: "person",
				body: jsonBody(r.t, map[string]any{"external_links": []map[string]string{{"url": link}}, "actor": agentActor("capture-linker-session")}),
			}, notes("slot 1 %s (request URL, untrimmed)", form.valueForm, "PATCH /api/v1/issues/{key}"))
		})
	}
	r.notCaptured("stored-refusal-T2-r1-url-interior-lone-cr", "the URL check refuses an interior CR (400 INVALID_URL, a compatibility form), so only a CR at the URL's end reaches T2")
}

func (r *rig) captureT4() {
	for _, form := range sForms() {
		r.run("T4/r1-session-"+form.name, func() {
			r.keyed("T4", "r1-session-"+form.name, "BROADCAST_EMPTY", exchange{
				method: http.MethodPost, path: "/api/v1/broadcasts", credential: "person",
				body: jsonBody(r.t, map[string]any{"body": "A capture broadcast.", "delivery": "btw", "session_ids": []string{within("capture-absent", form, "session")}}),
			}, merge(notes("an exclusion's name: the trimmed request session id, which no listener record names", form, "POST /api/v1/broadcasts"), map[string]any{"listener": "the in-test registry stand-in answers 404 for the session"}))
		})
	}
}

func (r *rig) uploadJSON(owner string, body map[string]any) exchange {
	return exchange{method: http.MethodPost, path: owner + "/artifacts", credential: "person", body: jsonBody(r.t, body)}
}

// uploadImageExchange is a multipart picture upload of fields, by a session a bearer names in the
// form's actor field.
func (r *rig) uploadImageExchange(owner string, fields map[string]string) exchange {
	fields["actor"] = `{"kind":"session","id":"capture-uploader-session"}`
	body, contentType := multipartBody(r.t, fields, "capture.png", "image/png", pngBytes("replacement pixels"))
	return exchange{method: http.MethodPost, path: owner + "/artifacts", credential: "person", body: body, contentType: contentType}
}

const wrongToken = `{"document":"sha256:0000000000000000000000000000000000000000000000000000000000000000"}`

// captureUploadNames captures the upload templates T5 to T11 and T21.
func (r *rig) captureUploadNames() {
	actor := agentActor("capture-uploader-session")
	for _, form := range qForms() {
		r.run("T5/r1-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			var precondition map[string]string
			if err := json.Unmarshal([]byte(wrongToken), &precondition); err != nil {
				r.t.Fatal(err)
			}
			r.keyed("T5", "r1-name-"+form.name, "PRECONDITION_FAILED", r.uploadJSON(owner, map[string]any{
				"name": within("capture-t5", form, "name.md"), "content": "# T5\n", "precondition": precondition, "actor": actor,
			}), notes("%q (request name)", form, "POST /api/v1/issues/{key}/artifacts"))
		})
		r.run("T6/r2-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			name := within("capture-t6", form, "picture.png")
			r.issueImage(owner, name)
			r.keyed("T6", "r2-name-"+form.name, "PRECONDITION_FAILED", r.uploadImageExchange(owner, map[string]string{"name": name, "precondition": wrongToken}),
				notes("slot 2 %q (request name of the picture)", form, "POST /api/v1/issues/{key}/artifacts (multipart)"))
		})
		r.run("T8/r1-s3-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			name := within("capture-t8", form, "picture.png")
			r.issueImage(owner, name)
			r.keyed("T8", "r1-s3-name-"+form.name, "ARTIFACT_KIND_MISMATCH", r.uploadJSON(owner, map[string]any{"name": name, "content": "# T8\n", "actor": actor}),
				notes("slot 1 %q (request name) and slot 3 %s (the stored name it finds)", form, "POST /api/v1/issues/{key}/artifacts"))
		})
		r.run("T9/r1-s3-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			name := within("capture-t9", form, "notes.md")
			r.document(owner, name, "# T9\n\nHeld.\n")
			r.keyed("T9", "r1-s3-name-"+form.name, "ARTIFACT_INPUT", r.uploadJSON(owner, map[string]any{"name": name, "actor": actor}),
				notes("slot 1 %q (request name) and slot 3 %s (the stored name it finds)", form, "POST /api/v1/issues/{key}/artifacts"))
		})
	}
	for _, form := range sForms() {
		r.run("T8/s3-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			image := r.issueImage(owner, within("capture-t8", form, "stored.png"))
			r.keyed("T8", "s3-name-"+form.name, "ARTIFACT_KIND_MISMATCH", r.uploadJSON(owner, map[string]any{"name": image.Artifact.Slug, "content": "# T8\n", "actor": actor}),
				notes("slot 3 %s (the stored name the request's slug finds)", form, "POST /api/v1/issues/{key}/artifacts"))
		})
		r.run("T9/s3-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			document := r.document(owner, within("capture-t9", form, "stored.md"), "# T9\n\nHeld.\n")
			r.keyed("T9", "s3-name-"+form.name, "ARTIFACT_INPUT", r.uploadJSON(owner, map[string]any{"name": document.Artifact.Slug, "actor": actor}),
				notes("slot 3 %s (the stored name the request's slug finds)", form, "POST /api/v1/issues/{key}/artifacts"))
		})
		r.run("T21/s1-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			name := within("capture-t21", form, "retired.md")
			document := r.document(owner, name, "# T21\n\nRetired.\n")
			r.exec(`insert into artifact_retirements (artifact_id) values ($1::uuid)`, document.Artifact.ID)
			r.keyed("T21", "s1-name-"+form.name, "DOCUMENT_RETIRED", r.uploadJSON(owner, map[string]any{"name": name, "content": "# T21\n\nAgain.\n", "actor": actor}),
				merge(notes("slot 1 %s (the retired document's stored name)", form, "POST /api/v1/issues/{key}/artifacts"), map[string]any{"seed": "direct insert into artifact_retirements; the warning build retires a document only through a premortem conversion"}))
		})
	}
	for _, form := range crForms() {
		r.run("T7/r1-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			r.keyed("T7", "r1-name-"+form.name, "DECISIONS_ARE_NODES", r.uploadJSON(owner, map[string]any{"name": within("decisions", form, ".md"), "content": "# Decisions\n", "actor": actor}),
				notes("slot 1 %q (request name whose slug is decisions-md)", form, "POST /api/v1/issues/{key}/artifacts"))
		})
		r.run("T10/r1-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			r.keyed("T10", "r1-name-"+form.name, "ARTIFACT_ROLE_NAME", r.uploadJSON(owner, map[string]any{"name": within("Plan", form, ".md"), "actor": actor}),
				notes("%q (request name of a blank create whose slug is plan-md)", form, "POST /api/v1/issues/{key}/artifacts"))
		})
		r.run("T11/r1-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			r.keyed("T11", "r1-name-"+form.name, "ARTIFACT_ROLE_NAME", r.uploadImageExchange(owner, map[string]string{"name": within("Plan", form, ".md")}),
				notes("%q (request name of a picture whose slug is plan-md)", form, "POST /api/v1/issues/{key}/artifacts (multipart)"))
		})
	}
}

func (r *rig) rename(id, name string) exchange {
	return exchange{method: http.MethodPatch, path: "/api/v1/artifacts/" + id, credential: "person", body: jsonBody(r.t, map[string]any{"name": name})}
}

// captureRenames captures T12, T13 and T20 from PATCH /api/v1/artifacts/{id}.
func (r *rig) captureRenames() {
	for _, form := range qForms() {
		r.run("T12/r1-s3-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			name := within("capture-t12", form, "held.md")
			r.document(owner, name, "# Held\n")
			other := r.document(owner, "capture-t12-other.md", "# Other\n")
			r.keyed("T12", "r1-s3-name-"+form.name, "ARTIFACT_NAME_TAKEN", r.rename(other.Artifact.ID, name),
				notes("slot 1 %q (request name) and slot 3 %s (the stored name it finds)", form, "PATCH /api/v1/artifacts/{id}"))
		})
	}
	for _, form := range sForms() {
		r.run("T12/s3-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			held := r.document(owner, within("capture-t12", form, "stored.md"), "# Held\n")
			other := r.document(owner, "capture-t12-other.md", "# Other\n")
			r.keyed("T12", "s3-name-"+form.name, "ARTIFACT_NAME_TAKEN", r.rename(other.Artifact.ID, held.Artifact.Slug),
				notes("slot 3 %s (the stored name the request's slug finds)", form, "PATCH /api/v1/artifacts/{id}"))
		})
		r.run("T20/s2-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			image := r.issueImage(owner, within("capture-t20", form, "picture.png"))
			r.keyed("T20", "s2-name-"+form.name, "ARTIFACT_KIND_MISMATCH", r.rename(image.Artifact.ID, "capture-t20-renamed.md"),
				notes("slot 2 %s (the picture's stored name)", form, "PATCH /api/v1/artifacts/{id}"))
		})
	}
	for _, form := range crForms() {
		r.run("T13/r1-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			document := r.document(owner, "capture-t13.md", "# T13\n")
			r.keyed("T13", "r1-name-"+form.name, "ARTIFACT_ROLE_NAME", r.rename(document.Artifact.ID, within("Plan", form, ".md")),
				notes("%q (request name whose slug is plan-md)", form, "PATCH /api/v1/artifacts/{id}"))
		})
	}
}

// captureT14 captures T14 from PUT /api/v2/settings/delivery under a key. The warning build does
// not store it: the route is a row of the INFRA-979 tree (OfINFRA979), which keyedMethod does not
// key, so the answer echoes no key and its repeat runs again. Both answers are kept as that
// evidence, named unstored rather than stored and replayed.
func (r *rig) captureT14() {
	for _, form := range qForms() {
		r.run("T14/r1-job-name-"+form.name, func() {
			name := within("capture-deploy", form, "job")
			r.unstored("T14", "r1-job-name-"+form.name, "DELIVERY_SETTINGS_INPUT", exchange{
				method: http.MethodPut, path: "/api/v2/settings/delivery", credential: "person",
				body: jsonBody(r.t, map[string]any{
					"deploy_repo": "acme/widgets", "deploy_workflow_path": ".github/workflows/deploy.yaml",
					"production_job_names": []string{name, name}, "pr_checks_workflow_path": ".github/workflows/ci.yaml",
					"population_authors": []string{"octocat"}, "actor": agentActor("capture-settings-session"),
				}),
			}, notes("%q (request production job name, trimmed)", form, "PUT /api/v2/settings/delivery"))
		})
	}
	r.notCaptured("stored-refusal-T14", "the warning build stores no T14 answer: PUT /api/v2/settings/delivery is OfINFRA979, so keyedMethod (request_keys.go:349, reading v2Bound, decode_v2.go:294-308) keys it on neither version, and the template table's `v2 only` does not hold; unstored-refusal-T14-* and unstored-repeat-T14-* hold the two unkeyed answers")
}

// unstored sends e twice under one key where the warning build keys no answer, and records both as
// unstored-refusal-<id>-<variant> and unstored-repeat-<id>-<variant>. It fails unless each is the
// refusal want names with no key echoed and no replay header.
func (r *rig) unstored(id, variant, want string, e exchange, notes map[string]any) {
	r.t.Helper()
	r.counter++
	e.key = fmt.Sprintf("l3242-%s-%d-%s", strings.ToLower(id), r.counter, randomHex(r.t, 6))
	first, repeat := "unstored-refusal-"+id+"-"+variant, "unstored-repeat-"+id+"-"+variant
	requestFile := "requests/" + first + ".request"
	notes = merge(notes, map[string]any{"template": id, "variant": variant, "expected_code": want, "stored_under_key": false})
	for _, name := range []string{first, repeat} {
		a, command, substitutions := r.send(apiFixtures, name, requestFile, e)
		r.record(apiFixtures, name, command, requestFile, e, a, substitutions, notes)
		if code, _ := shape(a.status, a.header, a.body)["code"].(string); code != want || a.header.Get("Idempotency-Key") != "" || a.header.Get("Idempotency-Replayed") != "" {
			r.t.Errorf("%s answered %d %s with key echo %q and replay %q, want the unkeyed refusal %s", name, a.status, code, a.header.Get("Idempotency-Key"), a.header.Get("Idempotency-Replayed"), want)
		}
	}
}

func (r *rig) group(name string, sessions ...string) {
	r.t.Helper()
	r.seed(http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{"name": name, "sessions": sessions}, http.StatusCreated)
}

func (r *rig) groupExchange(name string, sessions ...string) exchange {
	return exchange{method: http.MethodPost, path: "/api/v1/delivery/session-groups", credential: "person",
		body: jsonBody(r.t, map[string]any{"name": name, "sessions": sessions, "actor": agentActor("capture-group-session")})}
}

// captureGroups captures T16, T18 and T19 from the session-group create.
func (r *rig) captureGroups() {
	for _, form := range sForms() {
		r.run("T18/s1-member-"+form.name, func() {
			member := within("capture-t18", form, "member-"+randomHex(r.t, 3))
			r.group("capture-t18-group-"+randomHex(r.t, 3), member)
			r.keyed("T18", "s1-member-"+form.name, "SESSION_IN_GROUP", r.groupExchange("capture-t18-other-"+randomHex(r.t, 3), member),
				notes("%s (the stored member session the request's trimmed session matches)", form, "POST /api/v1/delivery/session-groups"))
		})
		r.run("T16/s2-session-"+form.name, func() {
			session := within("capture-t16", form, "session-"+randomHex(r.t, 3))
			title := "capture-t16-title-" + randomHex(r.t, 3)
			r.seedPopulation(session, title)
			r.keyed("T16", "s2-session-"+form.name, "SESSION_GROUP_NAME_IS_SESSION_TITLE", r.groupExchange(title, "capture-t16-member-"+randomHex(r.t, 3)),
				merge(notes("slot 2 %s (the population's session whose stored title is the group name)", form, "POST /api/v1/delivery/session-groups"), map[string]any{"seed": "direct insert into delivery_pull_requests and session_titles: the population comes from GitHub's pull requests"}))
		})
	}
	for _, form := range qForms() {
		r.run("T18/s2-group-name-"+form.name, func() {
			member := "capture-t18-member-" + randomHex(r.t, 3)
			r.group(within("capture-t18", form, "group-"+randomHex(r.t, 3)), member)
			r.keyed("T18", "s2-group-name-"+form.name, "SESSION_IN_GROUP", r.groupExchange("capture-t18-other-"+randomHex(r.t, 3), member),
				notes("%q (the stored name of the group that holds the session)", form, "POST /api/v1/delivery/session-groups"))
		})
		r.run("T19/s1-group-name-"+form.name, func() {
			name := within("capture-t19", form, "group-"+randomHex(r.t, 3))
			r.group(name, "capture-t19-member-"+randomHex(r.t, 3))
			r.keyed("T19", "s1-group-name-"+form.name, "SESSION_GROUP_NAME_TAKEN", r.groupExchange(name, "capture-t19-other-"+randomHex(r.t, 3)),
				notes("%q (the stored group name the request's name matches)", form, "POST /api/v1/delivery/session-groups"))
		})
		r.run("T16/r1-group-name-"+form.name, func() {
			title := within("capture-t16", form, "title-"+randomHex(r.t, 3))
			r.seedPopulation("capture-t16-session-"+randomHex(r.t, 3), title)
			r.keyed("T16", "r1-group-name-"+form.name, "SESSION_GROUP_NAME_IS_SESSION_TITLE", r.groupExchange(title, "capture-t16-member-"+randomHex(r.t, 3)),
				merge(notes("slot 1 %q (the request group name, equal to a population session's stored title)", form, "POST /api/v1/delivery/session-groups"), map[string]any{"seed": "direct insert into delivery_pull_requests and session_titles"}))
		})
	}
}

func (r *rig) seedPopulation(session, title string) {
	r.t.Helper()
	r.prs++
	r.exec(`insert into delivery_pull_requests (repo, number, title, url, author, sessions) values ('acme/capture', $1, 'Capture pull request', $2, 'octocat', array[$3::text])`,
		r.prs, fmt.Sprintf("https://github.com/acme/capture/pull/%d", r.prs), session)
	r.exec(`insert into session_titles (session_id, title, titled_at) values ($1, $2, now())`, session, title)
}

// captureRemovals captures T22 and T23 from DELETE /api/v2/artifacts/{id}.
func (r *rig) captureRemovals() {
	for _, form := range sForms() {
		r.run("T22/s2-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			document := r.document(owner, within("capture-t22", form, "held.md"), "# T22\n\nIt holds text.\n")
			r.keyed("T22", "s2-name-"+form.name, "ARTIFACT_NOT_UNTOUCHED", exchange{method: http.MethodDelete, path: "/api/v2/artifacts/" + document.Artifact.ID, credential: "person", body: jsonBody(r.t, map[string]any{"actor": agentActor("capture-remover-session")})},
				notes("slot 2 %s (the stored name)", form, "DELETE /api/v2/artifacts/{id}"))
		})
		r.run("T23/s2-name-"+form.name, func() {
			owner := "/api/v1/projects/" + r.newProject()
			document := r.document(owner, within("capture-t23", form, "project.md"), "# T23\n")
			r.keyed("T23", "s2-name-"+form.name, "ARTIFACT_PROJECT_DOCUMENT", exchange{method: http.MethodDelete, path: "/api/v2/artifacts/" + document.Artifact.ID, credential: "person", body: jsonBody(r.t, map[string]any{"actor": agentActor("capture-remover-session")})},
				notes("slot 2 %s (the project document's stored name)", form, "DELETE /api/v2/artifacts/{id}"))
		})
	}
}

// captureReviews captures T24, T25, T26 and T28's spec_terms.go form.
func (r *rig) captureReviews() {
	for _, form := range sForms() {
		r.run("T24/s2-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			name := within("capture-t24", form, "reviewed.md")
			document := r.document(owner, name, "# T24\n\nFirst.\n")
			r.document(owner, name, "# T24\n\nSecond.\n")
			r.keyed("T24", "s2-name-"+form.name, "REVIEW_VERSION_MOVED", exchange{
				method: http.MethodPost, path: "/api/v1/artifacts/" + document.Artifact.ID + "/versions/1/reviews", credential: "person",
				body: jsonBody(r.t, map[string]any{"state": "approved"}),
			}, notes("slot 2 %s (the stored name)", form, "POST /api/v1/artifacts/{id}/versions/{number}/reviews"))
		})
		r.run("T25/s1-name-"+form.name, func() {
			created := decode[createdIssue](r.t, r.seed(http.MethodPost, "/api/v1/issues", map[string]any{"project": r.newProject(), "title": "Capture T25", "spec": "A spec\n", "force": true}, http.StatusCreated))
			owner := "/api/v1/issues/" + created.Key
			blank := decode[uploaded](r.t, r.seed(http.MethodPost, owner+"/artifacts", map[string]any{"name": within("capture-t25", form, "blank.md")}, http.StatusCreated))
			r.exec(`delete from artifact_versions where artifact_id = $1::uuid`, blank.Artifact.ID)
			r.exec(`update artifacts set slug = 'verification-md', role = 'verification' where id = $1::uuid`, blank.Artifact.ID)
			r.keyed("T25", "s1-name-"+form.name, "NO_VERSION", exchange{
				method: http.MethodPost, path: "/api/v1/artifacts/" + created.PrimaryArtifactID + "/approval-requests", credential: "agent",
				body: jsonBody(r.t, map[string]any{"include_verification": true, "actor": agentActor("capture-requester-session")}),
			}, merge(notes("%s (the Verification document's stored name)", form, "POST /api/v1/artifacts/{id}/approval-requests"), map[string]any{"seed": "a blank create through the warning build (which writes an empty version 1), then a direct delete of its versions and update of its slug and role to the Verification document's: no writer makes a Verification document with no version"}))
		})
		r.run("T26/s1-s4-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			image := r.issueImage(owner, within("capture-t26", form, "plan.png"))
			r.exec(`update artifacts set slug = 'plan-md' where id = $1::uuid`, image.Artifact.ID)
			r.keyed("T26", "s1-s4-name-"+form.name, "NOT_PLAN_DOCUMENT", exchange{
				method: http.MethodPost, path: "/api/v1/artifacts/" + image.Artifact.ID + "/plan-reviews", credential: "agent",
				body: jsonBody(r.t, map[string]any{"version": 1, "actor": agentActor("capture-reviewer-session")}),
			}, merge(notes("slots 1 and 4 %s (the stored name of a picture at the plan's slug)", form, "POST /api/v1/artifacts/{id}/plan-reviews"), map[string]any{"seed": "a picture through the warning build, then a direct update of its slug to plan-md: the upload refuses a file under a role's slug"}))
		})
	}
}

func (r *rig) captureT27() {
	for _, form := range sForms() {
		r.run("T27/s2-name-"+form.name, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			document := r.document(owner, within("capture-t27", form, "notes.md"), "# T27\n\nA paragraph that holds no decision.\n")
			blockID := r.firstBlock(document.Artifact.ID)
			r.keyed("T27", "s2-name-"+form.name, "TARGET_NOT_FOUND", exchange{
				method: http.MethodPost, path: "/api/v1/artifacts/" + document.Artifact.ID + "/blocks/" + blockID + "/keep", credential: "person",
				body: jsonBody(r.t, map[string]any{"text_sha256": strings.Repeat("0", 64)}),
			}, notes("slot 2 %s (the document's stored name)", form, "POST /api/v1/artifacts/{id}/blocks/{block_id}/keep"))
		})
	}
}

// firstBlock answers the id of the first block the document's block read lists.
func (r *rig) firstBlock(artifactID string) string {
	r.t.Helper()
	raw := r.seed(http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, http.StatusOK)
	var read struct {
		Blocks []struct {
			ID string `json:"id"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(raw, &read); err != nil || len(read.Blocks) == 0 {
		var list []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &list); err != nil || len(list) == 0 {
			r.t.Fatalf("no block in %s", raw)
		}
		return list[len(list)-1].ID
	}
	return read.Blocks[len(read.Blocks)-1].ID
}

// captureT29 captures ISSUE_CLAIMED: a session whose body id holds the form claims through the
// shared agent token, then a person's token claims without force while the registry stand-in
// answers the holder live.
func (r *rig) captureT29() {
	for _, form := range sForms() {
		r.run("T29/s1-holder-"+form.name, func() {
			key := r.newIssue(nil)
			holder := within("holder-capture-t29", form, "session")
			r.seedAgent(http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{"actor": agentActor(holder)}, 0)
			r.keyed("T29", "s1-holder-"+form.name, "ISSUE_CLAIMED", exchange{
				method: http.MethodPost, path: "/api/v1/issues/" + key + "/claim", credential: "person",
				body: jsonBody(r.t, map[string]any{"actor": agentActor("capture-claimant-session")}),
			}, merge(notes("claimHolder's session id (the stored claim actor, written from the claimant's untrimmed body id)", form, "POST /api/v1/issues/{key}/claim"), map[string]any{"listener": "the in-test registry stand-in answers the holder live, titled `capture holder`"}))
		})
	}
}

func (r *rig) captureT31() {
	for _, form := range crForms() {
		r.run("T31/r1-path-session-"+form.name, func() {
			r.keyed("T31", "r1-path-session-"+form.name, "INVALID_SESSION_ID", exchange{
				method: http.MethodPost, path: "/api/v1/agents/" + pathValue(within("capture-agent", form, "session")) + "/artifacts", credential: "person",
				body: jsonBody(r.t, map[string]any{"name": "capture.md", "content": "# T31\n"}),
			}, notes("%q (the request path's session_id)", form, "POST /api/v1/agents/{session_id}/artifacts"))
		})
	}
	r.notCaptured("stored-refusal-T31-r1-path-session-backslash-r", "text.IsSessionID takes a backslash, so the warning build reads a path session holding a literal backslash and r as a session id and goes on (here ACTOR_KIND for the body) rather than INVALID_SESSION_ID")
}

func (r *rig) edits(key, slug string) exchange {
	return exchange{method: http.MethodPost, path: "/api/v1/issues/" + key + "/artifacts/" + slug + "/edits", credential: "person",
		body: jsonBody(r.t, map[string]any{"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}}, "actor": agentActor("capture-editor-session")})}
}

// captureSlugReferences captures T33, T34 and T39 from the v1 routes that read a document by slug.
func (r *rig) captureSlugReferences() {
	for _, form := range qForms() {
		r.run("T33/r1-path-slug-"+form.name, func() {
			key := r.newIssue(nil)
			r.keyed("T33", "r1-path-slug-"+form.name, "ARTIFACT_NOT_FOUND", r.edits(key, pathValue(within("capture-missing", form, "doc"))),
				notes("%q (the request path's slug)", form, "POST /api/v1/issues/{key}/artifacts/{slug}/edits"))
		})
		r.run("T34/r1-s5-name-"+form.name, func() {
			key := r.newIssue(nil)
			owner := "/api/v1/issues/" + key
			name := within("capture-t34", form, "twin.md")
			first := r.document(owner, "capture-t34-a.md", "# A\n\nbefore\n")
			second := r.document(owner, "capture-t34-b.md", "# B\n\nbefore\n")
			r.exec(`update artifacts set name = $1 where id in ($2::uuid, $3::uuid)`, name, first.Artifact.ID, second.Artifact.ID)
			r.keyed("T34", "r1-s5-name-"+form.name, "ARTIFACT_REFERENCE_AMBIGUOUS", r.edits(key, pathValue(name)),
				merge(notes("%q (the request path's filename) and each label's %s stored name", form, "POST /api/v1/issues/{key}/artifacts/{slug}/edits"), map[string]any{"seed": "two documents through the warning build, then a direct update giving both one name: no writer gives two documents of an owner one name"}))
		})
		r.run("T39/r1-path-slug-"+form.name, func() {
			key := r.newIssue(nil)
			r.keyed("T39", "r1-path-slug-"+form.name, "ARTIFACT_NOT_FOUND", exchange{
				method: http.MethodPost, path: "/api/v1/issues/" + key + "/artifacts/" + pathValue(within("capture-missing", form, "premortem")) + "/premortem-convert", credential: "person",
				body: jsonBody(r.t, map[string]any{"prevented_by": []any{}, "actor": agentActor("capture-converter-session")}),
			}, notes("%q (the request path's slug)", form, "POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert"))
		})
	}
	for _, form := range sForms() {
		r.run("T33/s3-label-"+form.name, func() {
			key := r.newIssue(nil)
			r.document("/api/v1/issues/"+key, within("capture-t33", form, "listed.md"), "# T33\n")
			r.keyed("T33", "s3-label-"+form.name, "ARTIFACT_NOT_FOUND", r.edits(key, "capture-missing-doc"),
				notes("a `<slug> (<name>)` label's %s stored name (documentReferenceLabels)", form, "POST /api/v1/issues/{key}/artifacts/{slug}/edits"))
		})
	}
}

// captureT35 captures APPROVAL_WAITS_ON_HUMAN's seven stored questions. A document name reaches
// the question through the warning build's own request; a summary holding a CR is seeded directly,
// since the route reads a sent summary with line feeds alone.
func (r *rig) captureT35() {
	rows := []struct {
		variant, name, summary, seeded, note string
	}{
		{"name-lone-cr", "capture\rt35.md", "Approve it.", "", "a lone CR in a document name"},
		{"summary-lone-cr", "capture-t35.md", "Approve it.", "Approve\rit.", "a lone CR in the summary, seeded"},
		{"ordinary", "capture-t35.md", "Approve it.", "", "an ordinary question with no CR"},
		{"name-crlf", "capture\r\nt35.md", "Approve it.", "", "a CR LF in a document name"},
		{"name-backslash-r", `capture\rt35.md`, "Approve it.", "", "a literal backslash and r in a document name"},
		{"name-lone-cr-summary-crlf", "capture\rt35.md", "Approve it.", "Approve\r\nit.", "a lone CR in the name and a CR LF in the seeded summary"},
		{"name-lone-cr-summary-backslash-r", "capture\rt35.md", `Approve \r it.`, "", "a lone CR in the name and a literal backslash and r in the summary"},
	}
	for _, row := range rows {
		r.run("T35/s1-question-"+row.variant, func() {
			owner := "/api/v1/issues/" + r.newIssue(nil)
			document := r.document(owner, row.name, "# T35\n\nApprove this.\n")
			opened := decode[struct {
				Ask struct {
					ID       string `json:"id"`
					Question string `json:"question"`
				} `json:"ask"`
			}](r.t, r.seedAgent(http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/approval-requests",
				map[string]any{"summary": row.summary, "actor": agentActor("capture-requester-session")}, http.StatusCreated))
			if row.seeded != "" {
				question := strings.TrimSuffix(opened.Ask.Question, row.summary) + row.seeded
				r.exec(`update asks set question = $2 where id = $1::uuid`, opened.Ask.ID, question)
			}
			r.keyed("T35", "s1-question-"+row.variant, "APPROVAL_WAITS_ON_HUMAN", exchange{
				method: http.MethodPost, path: "/api/v1/artifacts/" + document.Artifact.ID + "/approval-requests", credential: "agent",
				body: jsonBody(r.t, map[string]any{"summary": "A different summary.", "actor": agentActor("capture-requester-session")}),
			}, map[string]any{"slot": "%q (the open request's stored question)", "form": row.note, "route": "POST /api/v1/artifacts/{id}/approval-requests", "seed": map[bool]string{true: "the question's summary updated directly in asks", false: "opened through the warning build"}[row.seeded != ""]})
		})
	}
}

// captureSpecForm captures the SPEC_FORM rows under the root SPEC-1 (DISPATCH_SPEC_ROOTS): a
// Verification document whose name holds each form and whose check's run breaks the form (T36),
// the same with more than 20 findings (T37), and a requirement whose text holds &#13; (free text
// that must stay). A Verification document keeps its slug and role through a rename, which is how
// its name takes a literal r. T28's spec_terms.go form is an approved review naming a version the
// document does not have.
func (r *rig) captureSpecForm() {
	r.run("SPEC_FORM/root", func() {
		r.project("SPEC")
		root := r.issue("SPEC", "The root of the written account", "# The Spec\n\nThe design of the written account.\n")
		if root.Key != "SPEC-1" {
			r.t.Fatalf("the first issue of SPEC is %s, want SPEC-1, the root DISPATCH_SPEC_ROOTS names", root.Key)
		}
	})
	child := func(title, spec string) createdIssue {
		return decode[createdIssue](r.t, r.seed(http.MethodPost, "/api/v1/issues", map[string]any{"project": "SPEC", "parent": "SPEC-1", "title": title + " " + randomHex(r.t, 3), "spec": spec, "force": true}, http.StatusCreated))
	}
	brokenCheck := func(id string) string {
		return fmt.Sprintf(":::check{#%s run=%q}\nDispatch keeps each record.\n:::\n", id, "Run the merge test against a fixture server that holds two approved specs of the same issue and three open requests.")
	}
	request := func(artifactID string) exchange {
		return exchange{method: http.MethodPost, path: "/api/v1/artifacts/" + artifactID + "/approval-requests", credential: "agent",
			body: jsonBody(r.t, map[string]any{"actor": agentActor("capture-requester-session")})}
	}
	verification := func(key, name, content string) string {
		owner := "/api/v1/issues/" + key
		document := r.document(owner, "verification.md", content)
		r.seed(http.MethodPatch, "/api/v1/artifacts/"+document.Artifact.ID, map[string]any{"name": name}, http.StatusOK)
		return document.Artifact.ID
	}
	for _, form := range sForms() {
		r.run("SPEC_FORM/verification-name-"+form.name, func() {
			issue := child("Judged Verification", "# Spec\n\nThe judged spec.\n")
			id := verification(issue.Key, within("Verifi", form, "cation.md"), brokenCheck("run-merge"))
			r.keyed("SPEC_FORM", "verification-name-"+form.name, "SPEC_FORM", request(id),
				merge(notes("findings[].document, where, node and the finding lines' %s: the Verification document's stored name (T36)", form, "POST /api/v1/artifacts/{id}/approval-requests"), map[string]any{"spec_roots": "SPEC-1", "name_by": "upload of verification.md, then a rename, which keeps its slug and role"}))
		})
		r.run("T37/s1-more-name-"+form.name, func() {
			issue := child("Many findings", "# Spec\n\nThe judged spec.\n")
			var checks strings.Builder
			for index := range 21 {
				checks.WriteString(brokenCheck(fmt.Sprintf("run-merge-%d", index)))
				checks.WriteString("\n")
			}
			id := verification(issue.Key, within("Verifi", form, "cation.md"), checks.String())
			r.keyed("T37", "s1-more-name-"+form.name, "SPEC_FORM", request(id),
				merge(notes("refusal.more's `--artifact %s`: the first finding's stored document name, past 20 findings", form, "POST /api/v1/artifacts/{id}/approval-requests"), map[string]any{"spec_roots": "SPEC-1"}))
		})
	}
	r.run("SPEC_FORM/free-text-entity", func() {
		issue := child("Free text", "# Spec\n\n:::requirement{#store-comment}\nDispatch stores each comment.&#13;Dispatch indexes each comment. Dispatch shows each comment.\n:::\n")
		r.keyed("SPEC_FORM", "free-text-entity-lone-cr", "SPEC_FORM", request(issue.PrimaryArtifactID),
			map[string]any{"slot": "findings[].excerpt: free text whose &#13; decodes to a lone CR, which stays", "form": "a requirement whose text holds &#13; and breaks the form", "route": "POST /api/v1/artifacts/{id}/approval-requests", "spec_roots": "SPEC-1"})
	})
	for _, form := range sForms() {
		r.run("T28/s1-spec-terms-name-"+form.name, func() {
			approved := child("Approved", "# Spec\n\nAn approved spec.\n")
			id := verification(approved.Key, within("Approved", form, "verification.md"), "# Verification\n\n:::check{#keeps}\nDispatch keeps each record.\n:::\n")
			r.seed(http.MethodPost, "/api/v1/artifacts/"+id+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
			r.exec(`update artifact_reviews set version = 99 where artifact_id = $1::uuid`, id)
			// The broken review would answer every later judgment under the root, so it is put back.
			defer r.exec(`update artifact_reviews set version = 1 where artifact_id = $1::uuid`, id)
			judged := child("Judged", "# Spec\n\nThe judged spec.\n")
			r.keyed("T28", "s1-spec-terms-name-"+form.name, "VERSION_NOT_FOUND", request(judged.PrimaryArtifactID),
				merge(notes("slot 1 %s (the stored name of an approved document under the root, spec_terms.go)", form, "POST /api/v1/artifacts/{id}/approval-requests"), map[string]any{"seed": "a person's approval through the warning build, then a direct update of the review's version to one the document does not have", "spec_roots": "SPEC-1"}))
		})
	}
	for _, form := range sForms() {
		r.run("T38/s1-unread-name-"+form.name, func() {
			approved := child("Unreadable", "# Spec\n\nAn approved spec.\n")
			id := verification(approved.Key, within("Unread", form, "verification.md"), "# Verification\n\n:::check{#keeps}\nDispatch keeps each record.\n:::\n")
			r.seed(http.MethodPost, "/api/v1/artifacts/"+id+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
			var stored string
			if err := r.db.QueryRow(r.ctx, `select markdown from artifact_versions where artifact_id = $1::uuid and number = 1`, id).Scan(&stored); err != nil {
				r.t.Fatalf("read the approved version: %v", err)
			}
			r.exec(`update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, id, strings.Repeat("> ", pmdocMaxNesting+1)+"deep\n")
			// The unreadable version would answer every later judgment under the root, so it is put back.
			defer r.exec(`update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`, id, stored)
			judged := child("Judged unread", "# Spec\n\nThe judged spec.\n")
			judgedID := verification(judged.Key, "verification.md", brokenCheck("run-merge"))
			r.keyed("T38", "s1-unread-name-"+form.name, "SPEC_FORM", request(judgedID),
				merge(notes("slot 1 %s of `Dispatch cannot read %s version %d of %s` (the stored name of an approved document under the root whose version the form's parser refuses, spec_terms.go:340-342)", form, "POST /api/v1/artifacts/{id}/approval-requests"),
					map[string]any{"seed": "a person's approval through the warning build, then a direct update of that version's markdown to blockquotes nested past pmdoc's maxNesting, which ParseRendering refuses (specform.UnreadableError)", "spec_roots": "SPEC-1"}))
		})
	}
}

// pmdocMaxNesting is pmdoc's maxNesting at the warning build (pmdoc/nesting.go:21): markdown that
// opens a block inside more blocks than this is refused by every parse but a display read.
const pmdocMaxNesting = 100

// captureMarks captures T40, T41 and T44 from the v2 mark routes.
func (r *rig) captureMarks() {
	for _, form := range sForms() {
		r.run("T40/r2-session-"+form.name, func() {
			r.keyed("T40", "r2-session-"+form.name, "INVALID_JSON", exchange{
				method: http.MethodPatch, path: "/api/v2/me/marks", credential: "person",
				body: jsonBody(r.t, map[string]any{"items": []map[string]any{{"kind": "agent", "id": within("capture-t40", form, "session"), "pinned": "yes"}}}),
			}, notes("slot 2 %s (an agent item's session id, untrimmed)", form, "PATCH /api/v2/me/marks"))
		})
		r.run("T41/r2-session-"+form.name, func() {
			item := map[string]any{"kind": "agent", "id": within("capture-t41", form, "session"), "pinned": true}
			r.keyed("T41", "r2-session-"+form.name, "INVALID_QUERY", exchange{
				method: http.MethodPatch, path: "/api/v2/me/marks", credential: "person",
				body: jsonBody(r.t, map[string]any{"items": []map[string]any{item, item}}),
			}, notes("slot 2 %s (an agent item's session id, named twice)", form, "PATCH /api/v2/me/marks"))
		})
	}
	for _, form := range qForms() {
		r.run("T44/r1-path-session-"+form.name, func() {
			r.keyed("T44", "r1-path-session-"+form.name, "INVALID_STATE", exchange{
				method: http.MethodPatch, path: "/api/v2/me/marks/agent/" + pathValue(within("capture-t44", form, "session")), credential: "person",
				body: jsonBody(r.t, map[string]any{"pinned": true}),
			}, notes("%q (the request path's session id)", form, "PATCH /api/v2/me/marks/agent/{id}"))
		})
		r.run("T44/r1-item-session-"+form.name, func() {
			r.keyed("T44", "r1-item-session-"+form.name, "INVALID_STATE", exchange{
				method: http.MethodPatch, path: "/api/v2/me/marks", credential: "person",
				body: jsonBody(r.t, map[string]any{"items": []map[string]any{{"kind": "agent", "id": within("capture-t44", form, "item"), "pinned": true}}}),
			}, notes("%q (an agent item's session id)", form, "PATCH /api/v2/me/marks"))
		})
	}
}

// captureDaemonWrites captures T45 and T46: the shared agent token naming the session of the
// issue's project's Legion daemon, as a daemon's writes are made with
// DISPATCH_LEGION_STATUS_SCOPE off.
func (r *rig) captureDaemonWrites() {
	for _, form := range crForms() {
		r.run("T45/r1-session-"+form.name, func() {
			key := r.newIssue(nil)
			daemon := agentActor("legion-daemon:" + strings.Split(key, "-")[0])
			r.keyed("T45", "r1-session-"+form.name, "STEP_INPUT", exchange{
				method: http.MethodPut, path: "/api/v2/issues/" + key + "/steps/" + uuid.NewString(), credential: "agent",
				body: jsonBody(r.t, map[string]any{
					"actor": daemon, "task": "default", "step": 2, "kind": "step", "role": "implementer", "type": "implementation", "generation": 1,
					"agent": "legion-capture-implementer", "started_at": time.Now().UTC().Format(time.RFC3339), "session": within("capture-t45", form, "session"),
				}),
			}, notes("%q (the request's session)", form, "PUT /api/v2/issues/{key}/steps/{id}"))
		})
	}
	r.notCaptured("stored-refusal-T45-r1-session-backslash-r", "the step's agent text rule (printable ASCII with no space) takes a backslash, so the warning build stores a session holding a literal backslash and r (200) rather than STEP_INPUT")
	for _, form := range sForms() {
		r.run("T46/r1-role-"+form.name, func() {
			key := r.newIssue(nil)
			daemon := agentActor("legion-daemon:" + strings.Split(key, "-")[0])
			r.keyed("T46", "r1-role-"+form.name, "INVALID_ROLE_HOLDER", exchange{
				method: http.MethodPut, path: "/api/v2/issues/" + key + "/role-holder-set", credential: "agent",
				body: jsonBody(r.t, map[string]any{"holders": []map[string]string{{"role": within("imple", form, "menter"), "session": "capture-holder-session"}}, "actor": daemon}),
			}, notes("%s (the request's role)", form, "PUT /api/v2/issues/{key}/role-holder-set"))
		})
		r.run("T46/r1-claim-"+form.name, func() {
			key := r.newIssue(nil)
			daemon := agentActor("legion-daemon:" + strings.Split(key, "-")[0])
			r.keyed("T46", "r1-claim-"+form.name, "INVALID_ROLE_HOLDER", exchange{
				method: http.MethodPut, path: "/api/v2/issues/" + key + "/role-holder-session-set", credential: "agent",
				body: jsonBody(r.t, map[string]any{"holders": []map[string]any{{"role": "implementer", "session": "capture-holder-session", "claim": within("capture-t46", form, "claim")}}, "actor": daemon}),
			}, notes("%s (the request's claim)", form, "PUT /api/v2/issues/{key}/role-holder-session-set"))
		})
	}
}
