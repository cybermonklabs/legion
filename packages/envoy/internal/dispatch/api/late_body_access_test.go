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
