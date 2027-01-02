//go:build e2e

package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
)

var startReplacesRepository = ghrepo.MustParse("octocat/Hello-World")

const (
	startReplacesRepositoryHead   = "7fd1a60b01f91b314f59955a4e4d4e80d8edf11d"
	startReplacesRepositoryBranch = "master"
)

type startReplacesTask struct {
	ID    string   `json:"id"`
	Agent string   `json:"agent"`
	Needs []string `json:"needs"`
	Text  string   `json:"text"`
}

type startReplacesDocument struct {
	ID       string                `json:"id"`
	Issue    string                `json:"issue"`
	Slug     string                `json:"slug"`
	Primary  bool                  `json:"primary"`
	Approved bool                  `json:"approved"`
	Versions [][]startReplacesTask `json:"versions"`
}

type startReplacesBoard struct {
	board *liveDispatch

	mu        sync.Mutex
	documents map[string]startReplacesDocument
	works     map[string]*startReplacesWork
	publish   func(subject, id, payload string)
	refused   []string
}

func startReplacesID(name string) string {
	sum := sha256.Sum256([]byte(name))
	h := hex.EncodeToString(sum[:16])
	return h[:8] + "-" + h[8:12] + "-4" + h[13:16] + "-8" + h[17:20] + "-" + h[20:32]
}

func (b *startReplacesBoard) put(document startReplacesDocument) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.documents == nil {
		b.documents = map[string]startReplacesDocument{}
	}
	b.documents[document.ID] = document
}

func (b *startReplacesBoard) document(id string) (startReplacesDocument, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	document, held := b.documents[id]
	return document, held
}

func (b *startReplacesBoard) held() []startReplacesDocument {
	b.mu.Lock()
	defer b.mu.Unlock()
	documents := make([]startReplacesDocument, 0, len(b.documents))
	for _, document := range b.documents {
		documents = append(documents, document)
	}
	slices.SortFunc(documents, func(a, b startReplacesDocument) int { return strings.Compare(a.ID, b.ID) })
	return documents
}

func (b *startReplacesBoard) giveIssue(issue string) {
	spec := startReplacesID("spec of " + issue)
	b.put(startReplacesDocument{ID: spec, Issue: issue, Slug: "spec", Primary: true, Approved: true, Versions: [][]startReplacesTask{nil}})
	b.board.placeParked(issue, "in_progress", spec)
}

func (b *startReplacesBoard) givePlan(issue string, tasks []startReplacesTask) (id string, version int) {
	id = startReplacesID("plan of " + issue)
	document, held := b.document(id)
	if !held {
		document = startReplacesDocument{ID: id, Issue: issue, Slug: "plan-md"}
	}
	document.Versions = append(slices.Clone(document.Versions), tasks)
	b.put(document)
	return id, len(document.Versions)
}

func (d startReplacesDocument) shown() map[string]any {
	latest := len(d.Versions)
	approval := map[string]any{"state": "draft", "latest_version": latest}
	if d.Approved {
		approval = map[string]any{"state": "approved", "version": latest, "latest_version": latest, "seq": 1, "at": "2026-12-01T00:00:00Z",
			"kind": "person", "carries_version": nil, "by": map[string]string{"kind": "user", "id": liveApprover}}
	}
	return map[string]any{"id": d.ID, "issue_key": d.Issue, "slug": d.Slug, "primary": d.Primary, "approval": approval}
}

func (d startReplacesDocument) version(number int) map[string]any {
	var markdown strings.Builder
	blocks := []map[string]any{}
	for _, task := range d.Versions[number-1] {
		var needs []string
		for _, need := range task.Needs {
			needs = append(needs, dispatch.DocumentRef(d.Issue, d.Primary, d.Slug)+"#b-"+need)
		}
		attributes := []map[string]string{{"name": "role", "value": string(claim.RoleImplementer)}, {"name": "agent", "value": task.Agent}, {"name": "merges", "value": "false"}}
		if len(needs) > 0 {
			attributes = append(attributes, map[string]string{"name": "needs", "value": strings.Join(needs, " ")})
		}
		from := markdown.Len()
		fmt.Fprintf(&markdown, ":::%s{#%s role=%q agent=%q merges=\"false\"}\n%s\n:::", stepplan.TaskBlockType, task.ID, claim.RoleImplementer, task.Agent, task.Text)
		blocks = append(blocks, map[string]any{"id": task.ID, "block_id": startReplacesID("block " + task.ID + " of " + d.ID),
			"type": stepplan.TaskBlockType, "from": from, "to": markdown.Len(), "attributes": attributes})
		markdown.WriteString("\n\n")
	}
	return map[string]any{"markdown": markdown.String(), "number": number, "blocks": blocks}
}

var startReplacesModelled = regexp.MustCompile(`^(GET|PATCH) /api/v2/issues/[^/]+$|^GET /api/v2/issues$|^GET /healthz$|^GET /api/v2/events$|^GET /api/v2/openapi$|` +
	`^GET /api/v2/issues/[^/]+/(events|workflow|close)$|^POST /api/v2/issues/[^/]+/(comments|notice-comments|close|role-failures)$|` +
	`^PUT /api/v2/issues/[^/]+/(steps|plans|attestations)/.+$|^PUT /api/v2/issues/[^/]+/role-holder-session-set$|^PUT /api/v1/issues/[^/]+/design-gates$|` +
	`^(GET|PUT|DELETE) /api/v2/issues/[^/]+/runs/.+$|^GET /api/v2/artifacts/[^/]+(/changes|/reviews)?$|^GET /api/v2/projects$|^PATCH /api/v2/projects/[^/]+$|` +
	`^GET /api/v2/repositories/[^/]+/[^/]+/app-installation$|^POST /api/v2/projects/[^/]+/delivery-rank$|^GET /api/v2/projects/[^/]+/(rank-order|outside-task-grants)$|` +
	`^GET /api/v2/me$|^(GET|PUT|DELETE) /api/v2/projects/[^/]+/legion/daemon$|^PUT /api/v2/projects/[^/]+/controller$`)

func (b *startReplacesBoard) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	path := req.URL.Path
	if rest, ok := strings.CutPrefix(path, "/api/v2/artifacts/"); ok && req.Method == http.MethodGet {
		id, below, _ := strings.Cut(rest, "/")
		if document, held := b.document(id); held && b.showDocument(w, req, document, below) {
			return
		}
	}
	if issue, ok := strings.CutPrefix(path, "/api/v2/issues/"); ok && req.Method == http.MethodGet {
		if key, documents := strings.CutSuffix(issue, "/artifacts"); documents {
			b.listDocuments(w, req, key)
			return
		}
		if _, pulls := strings.CutSuffix(issue, "/pull-requests"); pulls {
			startReplacesAnswerJSON(w, http.StatusOK, map[string]any{"items": []any{}, "total": 0, "revision": "0"})
			return
		}
	}
	if b.serveWork(w, req) {
		return
	}
	if !startReplacesModelled.MatchString(req.Method + " " + path) {
		b.mu.Lock()
		b.refused = append(b.refused, req.Method+" "+req.URL.String())
		b.mu.Unlock()
		answerRefusal(w, http.StatusNotFound, "NOT_FOUND", "the stand-in Dispatch does not serve "+path)
		return
	}
	recorder := httptest.NewRecorder()
	b.board.ServeHTTP(recorder, req)
	for key, values := range recorder.Header() {
		w.Header()[key] = values
	}
	w.WriteHeader(recorder.Code)
	_, _ = w.Write(bytes.ReplaceAll(recorder.Body.Bytes(), []byte(liveRepo), []byte(startReplacesRepository.String())))
}

func (b *startReplacesBoard) showDocument(w http.ResponseWriter, req *http.Request, document startReplacesDocument, below string) bool {
	var body any
	switch number, versioned := strings.CutPrefix(below, "versions/"); {
	case below == "":
		body = document.shown()
	case below == "reviews":
		body = dispatchtest.Page(req.URL.Query(), []any{})
	case versioned:
		version, err := strconv.Atoi(number)
		if err != nil || version < 1 || version > len(document.Versions) {
			answerRefusal(w, http.StatusNotFound, dispatch.ArtifactNotFound, "no such version")
			return true
		}
		body = document.version(version)
	default:
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
	return true
}

func (b *startReplacesBoard) listDocuments(w http.ResponseWriter, req *http.Request, issue string) {
	listed := []map[string]any{}
	for _, document := range b.held() {
		if document.Issue != issue {
			continue
		}
		listed = append(listed, map[string]any{"id": document.ID, "slug": document.Slug, "kind": "doc", "primary": document.Primary, "latest_version": len(document.Versions)})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(dispatchtest.Page(req.URL.Query(), listed))
}

func (b *startReplacesBoard) unserved() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.refused)
}

type startReplacesGitHub struct {
	leakCheck http.Handler

	mu      sync.Mutex
	refused []string
}

func (g *startReplacesGitHub) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if strings.Contains(req.URL.Path, "/tarball/") && g.leakCheck != nil {
		g.leakCheck.ServeHTTP(w, req)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	rest, ofRepository := strings.CutPrefix(req.URL.Path, "/repos/"+startReplacesRepository.String())
	if req.Method == http.MethodGet && ofRepository {
		switch {
		case rest == "":
			_ = json.NewEncoder(w).Encode(map[string]any{"full_name": startReplacesRepository.String(), "default_branch": startReplacesRepositoryBranch,
				"private": false, "visibility": "public"})
			return
		case rest == "/git/ref/heads/"+startReplacesRepositoryBranch:
			_ = json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/" + startReplacesRepositoryBranch,
				"object": map[string]string{"sha": startReplacesRepositoryHead, "type": "commit"}})
			return
		case rest == "/pulls":
			_, _ = w.Write([]byte("[]"))
			return
		}
	}
	g.mu.Lock()
	g.refused = append(g.refused, req.Method+" "+req.URL.String())
	g.mu.Unlock()
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"message":"Not Found"}`))
}

func (g *startReplacesGitHub) unserved() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.refused)
}

type startReplacesPublication struct {
	At      time.Time `json:"at"`
	Topic   string    `json:"topic"`
	Message string    `json:"message"`
	Payload string    `json:"payload"`
}

type startReplacesListener struct {
	*noticeListener

	mu           sync.Mutex
	publications []startReplacesPublication
}

func (l *startReplacesListener) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path != "/v1/messages/publish" {
		l.noticeListener.ServeHTTP(w, req)
		return
	}
	var body bytes.Buffer
	if _, err := body.ReadFrom(http.MaxBytesReader(w, req.Body, 1<<20)); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var published listenerPublish
	if json.Unmarshal(body.Bytes(), &published) == nil {
		l.mu.Lock()
		l.publications = append(l.publications, startReplacesPublication{At: time.Now().UTC(), Topic: published.Topic, Message: published.Message, Payload: published.Payload})
		l.mu.Unlock()
	}
	forwarded := req.Clone(req.Context())
	forwarded.Body = io.NopCloser(&body)
	l.noticeListener.ServeHTTP(w, forwarded)
}

func (l *startReplacesListener) published() []startReplacesPublication {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.publications)
}
