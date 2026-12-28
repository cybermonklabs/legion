package api

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const lateWriter = "carol@example.com"

// lateBody runs arrives before its first byte is read, which is after every gate in front of the body.
type lateBody struct {
	*bytes.Reader
	arrives func()
}

func (b *lateBody) Read(into []byte) (int, error) {
	if b.arrives != nil {
		b.arrives()
		b.arrives = nil
	}
	return b.Reader.Read(into)
}

func (b *lateBody) WriteTo(w io.Writer) (int64, error) {
	return io.Copy(w, struct{ io.Reader }{b})
}

func TestAWriteWithALateBodyIsJudgedByThePresentAccess(t *testing.T) {
	t.Parallel()
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	owned := func(rig *privateProjectRig, tx pgx.Tx) error {
		_, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, privateTestProject, brokerTestPerson, by)
		return err
	}
	list := func(rig *privateProjectRig, tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, lateWriter, by)
		return err
	}
	unlist := func(rig *privateProjectRig, tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, lateWriter, by)
		return err
	}
	show := func(visibility string) func(*privateProjectRig, pgx.Tx) error {
		return func(rig *privateProjectRig, tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, privateTestProject, visibility, by, noWaitRestriction)
			return err
		}
	}
	listOther := func(rig *privateProjectRig, tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, "erin@example.com", by)
		return err
	}
	unlistOther := func(rig *privateProjectRig, tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, "erin@example.com", by)
		return err
	}
	for _, change := range []struct {
		name          string
		begin         []func(*privateProjectRig, pgx.Tx) error
		give, take    func(*privateProjectRig, pgx.Tx) error
		taken         bool
		readsOfAccess int
	}{
		{"the writer leaves the list", []func(*privateProjectRig, pgx.Tx) error{owned, show(model.ProjectPrivate)}, list, unlist, true, 2},
		{"the project turns private", []func(*privateProjectRig, pgx.Tx) error{owned}, show(model.ProjectPublic), show(model.ProjectPrivate), true, 2},
		{"another person joins the list", []func(*privateProjectRig, pgx.Tx) error{owned, show(model.ProjectPrivate), list}, unlistOther, listOther, false, 2},
		{"nothing changes", []func(*privateProjectRig, pgx.Tx) error{owned, show(model.ProjectPrivate), list}, nil, nil, false, 1},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			counter := &statementCounter{}
			rig := newPrivateProjectRig(t, testServerOptions{tracer: counter})
			seedMember(t, rig.database, rig.deps, lateWriter, "full", "")
			issue := rig.issue(t, privateTestProject, "The issue that the late write names", nil)
			move := func(what string, write func(*privateProjectRig, pgx.Tx) error) {
				t.Helper()
				if write != nil {
					accessWrite(t, rig.database, what, func(tx pgx.Tx) error { return write(rig, tx) })
					rig.served.socketAccess.Invalidate()
				}
			}
			for _, write := range change.begin {
				move("prepare the project", write)
			}
			for _, write := range []struct {
				name, method, path, key string
				body                    map[string]any
				form                    bool
			}{
				{name: "a comment", method: http.MethodPost, path: "/comments", body: map[string]any{"body": "Sent late."}},
				{name: "a comment under a key", method: http.MethodPost, path: "/comments", key: "late-comment", body: map[string]any{"body": "Sent late, once."}},
				{name: "a title", method: http.MethodPatch, body: map[string]any{"title": "Written late"}},
				{name: "a document", method: http.MethodPost, path: "/artifacts", body: map[string]any{"name": "late.md", "content": "# Late\n"}},
				{name: "an uploaded file", method: http.MethodPost, path: "/artifacts", form: true},
				{name: "an uploaded file under a key", method: http.MethodPost, path: "/artifacts", form: true, key: "late-file"},
			} {
				move("give the writer the project", change.give)
				send := func(key string, arrives func()) *httptest.ResponseRecorder {
					encoded, format := lateContent(t, write.name, write.body, write.form)
					request := httptest.NewRequest(write.method, "/api/v1/issues/"+issue+write.path, &lateBody{Reader: bytes.NewReader(encoded), arrives: arrives})
					request.ContentLength = int64(len(encoded))
					request.Header.Set("Content-Type", format)
					request.Header.Set("X-Dispatch-User", lateWriter)
					if key != "" {
						request.Header.Set(contracts.IdempotencyKeyHeader, key)
					}
					response := httptest.NewRecorder()
					rig.handler.ServeHTTP(response, request)
					return response
				}
				before, since, arrived := rig.written(t, issue), counter.mark(), false
				response := send(write.key, func() { move("change the access", change.take); arrived = true })
				reads := counter.countResolves(since)
				if !arrived {
					t.Fatalf("%s: the request read no body: status=%d body=%s", write.name, response.Code, response.Body.String())
				}
				want := change.readsOfAccess
				if !change.taken {
					want++ // the write reads its answer back in a snapshot, which reads the access again
				}
				if reads != want {
					t.Errorf("%s read the writer's access %d times, want %d", write.name, reads, want)
				}
				after := rig.written(t, issue)
				if !change.taken {
					if response.Code >= http.StatusBadRequest || after == before {
						t.Errorf("%s by a writer who still sees the project: status=%d body=%s, wrote %t", write.name, response.Code, response.Body.String(), after != before)
					}
					continue
				}
				if after != before {
					t.Errorf("%s changed %s to %s, want nothing written", write.name, before, after)
				}
				again := ""
				if write.key != "" {
					again = write.key + "-sent-after"
				}
				if missing := send(again, nil); response.Code != http.StatusNotFound || response.Code != missing.Code || response.Body.String() != missing.Body.String() {
					t.Errorf("%s answers %d %s, and the same write sent after the change answers %d %s, want one 404",
						write.name, response.Code, response.Body.String(), missing.Code, missing.Body.String())
				}
			}
		})
	}
}

func lateContent(t *testing.T, name string, body map[string]any, form bool) (encoded []byte, format string) {
	t.Helper()
	if !form {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return encoded, "application/json"
	}
	var content bytes.Buffer
	writer := multipart.NewWriter(&content)
	file := strings.ReplaceAll(name, " ", "-") + ".txt"
	if err := writer.WriteField("name", file); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("file", file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, "The file that arrives late.\n"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return content.Bytes(), writer.FormDataContentType()
}

// TestALateWriteNamesNoParentThatTurnedPrivate holds the body of a write to a visible issue while nothing is private, and
// the project of its parent turns private before the body arrives. The answer and the stored event are those of the same
// write to a twin that begins after the change.
func TestALateWriteNamesNoParentThatTurnedPrivate(t *testing.T) {
	t.Parallel()
	for _, reader := range []struct {
		name   string
		listed bool
	}{{"a writer outside the project", false}, {"a writer on its list", true}} {
		for _, version := range []string{"v1", "v2"} {
			t.Run(version+"/"+reader.name, func(t *testing.T) {
				t.Parallel()
				rig := newPrivateProjectRig(t, testServerOptions{})
				seedMember(t, rig.database, rig.deps, lateWriter, "full", "")
				parent := rig.issue(t, privateTestProject, "The parent that turns private", map[string]any{"priority": 1})
				child := func() string {
					return rig.issue(t, brokerTestProject, "A child", map[string]any{"parent": parent})
				}
				late, twin := child(), child()
				if reader.listed {
					accessWrite(t, rig.database, "list the writer", func(tx pgx.Tx) error {
						_, _, err := access.AddPrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, lateWriter, model.Actor{Kind: "user", ID: brokerTestPerson})
						return err
					})
				}
				write := func(issue string, arrives func()) (answer, event string) {
					t.Helper()
					encoded, err := json.Marshal(map[string]any{"title": "Written late"})
					if err != nil {
						t.Fatal(err)
					}
					request := httptest.NewRequest(http.MethodPatch, "/api/"+version+"/issues/"+issue, &lateBody{Reader: bytes.NewReader(encoded), arrives: arrives})
					request.ContentLength = int64(len(encoded))
					request.Header.Set("Content-Type", "application/json")
					request.Header.Set("X-Dispatch-User", lateWriter)
					response := httptest.NewRecorder()
					rig.handler.ServeHTTP(response, request)
					if response.Code != http.StatusOK {
						t.Fatalf("write %s: status=%d body=%s", issue, response.Code, response.Body.String())
					}
					if err := rig.database.Pool.QueryRow(t.Context(), `select type || ' ' || payload::text from events where issue_key = $1 order by id desc limit 1`, issue).Scan(&event); err != nil {
						t.Fatal(err)
					}
					return response.Body.String(), event
				}
				lateAnswer, lateEvent := write(late, func() {
					by := model.Actor{Kind: "user", ID: brokerTestPerson}
					accessWrite(t, rig.database, "switch the parent's project to private", func(tx pgx.Tx) error {
						if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, privateTestProject, brokerTestPerson, by); err != nil {
							return err
						}
						if _, err := tx.Exec(t.Context(), `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
							values ($1, 1, 'preparing', $2, now())`, privateTestProject, brokerTestPerson); err != nil {
							return err
						}
						_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, privateTestProject, model.ProjectPrivate, by, noWaitRestriction)
						return err
					})
					rig.served.socketAccess.Invalidate()
				})
				twinAnswer, twinEvent := write(twin, nil)
				if got, want := lateIssueFacts(t, lateAnswer), lateIssueFacts(t, twinAnswer); got != want {
					t.Errorf("the late write answers %s, and the one after the change %s", got, want)
				}
				if got, want := lateIssueFacts(t, strings.TrimPrefix(lateEvent, "issue.updated ")), lateIssueFacts(t, strings.TrimPrefix(twinEvent, "issue.updated ")); got != want {
					t.Errorf("the late write stores the event of %s, and the one after the change of %s", got, want)
				}
				if named := strings.Contains(lateAnswer, privateTestProject); named != reader.listed {
					t.Errorf("the late write names the parent's project: %t, want %t: %s", named, reader.listed, lateAnswer)
				}
			})
		}
	}
}

// lateIssueFacts are the members of an issue that an ancestor decides.
func lateIssueFacts(t *testing.T, encoded string) string {
	t.Helper()
	var issue map[string]json.RawMessage
	if err := json.Unmarshal([]byte(encoded), &issue); err != nil {
		t.Fatalf("decode %s: %v", encoded, err)
	}
	facts := map[string]json.RawMessage{}
	for _, member := range []string{"title", "parent", "ancestors", "priority", "resolved_priority", "priority_from", "changed"} {
		if value, found := issue[member]; found {
			facts[member] = value
		}
	}
	out, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
