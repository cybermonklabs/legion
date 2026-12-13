//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

func init() {
	for _, name := range []string{
		"null", "repeat", "legacy-raw", "cr-lf-equivalent", "different", "crlf-lf",
		"single-source-object", "plural-preferred", "v2-page", "bare-array", "keyed", "shared-flight", "other-source-event",
	} {
		registerR4Case(r4Case{
			Name: "architecture-failure/" + name, PRow: "P12", DRows: []string{"D21", "D38"},
			Run: func(t *testing.T, h *identifierRefusalsHarness) { r4PreparedArchFailure(t, h, name) },
		})
	}
	for _, name := range []string{
		"new-facts", "null-digest", "raw-digest", "reprojection", "cr-lf-equivalent", "same-commit", "same-tree",
		"api-tree", "reference-head", "delivery-live", "exact-paths",
	} {
		registerR4Case(r4Case{
			Name: "architecture-title/" + name, PRow: "P13", DRows: []string{"D22", "D38"},
			Run: func(t *testing.T, h *identifierRefusalsHarness) { r4PreparedArchTitle(t, h, name) },
		})
	}
}

type r4PreparedArchRepo struct {
	commit      string
	treeSHA     string
	files       map[string][]byte
	treeErrCode int
	treeErrBody string
}

type r4PreparedArchGitHub struct {
	server *httptest.Server
	mu     sync.Mutex
	repos  map[string]*r4PreparedArchRepo
}

func r4PreparedNewArchGitHub(t *testing.T) *r4PreparedArchGitHub {
	t.Helper()
	g := &r4PreparedArchGitHub{repos: map[string]*r4PreparedArchRepo{}}
	g.server = githubtest.Serve(t, githubtest.Spec{Handle: g.serve})
	return g
}

func (g *r4PreparedArchGitHub) setRepo(full string, state *r4PreparedArchRepo) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.repos[full] = state
}

func (g *r4PreparedArchGitHub) serve(w http.ResponseWriter, r *http.Request) {
	writeJSON := func(status int, payload any) {
		body, _ := json.Marshal(payload)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/installation"):
		writeJSON(http.StatusOK, map[string]any{
			"id": 1, "app_slug": "r4p-arch",
			"permissions": map[string]string{"contents": "read"},
		})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		writeJSON(http.StatusCreated, map[string]any{
			"token":      "ghs_r4p_arch",
			"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/"):
		rest := strings.TrimPrefix(r.URL.Path, "/repos/")
		parts := strings.SplitN(rest, "/", 3)
		if len(parts) < 3 {
			writeJSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		full, tail := parts[0]+"/"+parts[1], parts[2]
		g.mu.Lock()
		state := g.repos[full]
		g.mu.Unlock()
		if state == nil {
			writeJSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		switch {
		case strings.HasPrefix(tail, "commits/"):
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(state.commit))
		case strings.HasPrefix(tail, "git/trees/"):
			if state.treeErrCode != 0 {
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(state.treeErrCode)
				_, _ = w.Write([]byte(state.treeErrBody))
				return
			}
			entries := make([]map[string]any, 0, len(state.files))
			for name, content := range state.files {
				sum := sha256.Sum256(content)
				entries = append(entries, map[string]any{
					"path": name, "mode": "100644", "type": "blob",
					"sha": hex.EncodeToString(sum[:20]), "size": len(content),
				})
			}
			writeJSON(http.StatusOK, map[string]any{"sha": state.treeSHA, "truncated": false, "tree": entries})
		case strings.HasPrefix(tail, "git/blobs/"):
			wantSHA := strings.TrimPrefix(tail, "git/blobs/")
			for _, content := range state.files {
				sum := sha256.Sum256(content)
				if hex.EncodeToString(sum[:20]) == wantSHA {
					writeJSON(http.StatusOK, map[string]any{
						"encoding": "base64",
						"content":  base64.StdEncoding.EncodeToString(content),
					})
					return
				}
			}
			writeJSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
		default:
			writeJSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
		}
	default:
		writeJSON(http.StatusNotFound, map[string]any{"message": "Not Found"})
	}
}

func r4PreparedSeedArchSource(t *testing.T, s *r4PreparedStack, project, repo string, priorError *string) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'ada@example.test') on conflict (key) do nothing`, project); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pool.Exec(ctx, `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by, last_error)
		values ($1, $2, 'main', 1, '{"kind":"session","id":"0195d1a0-3242-7000-8000-00000000e2e1"}', $3)
		on conflict (project_key, repo) do update set last_error = excluded.last_error`,
		project, repo, priorError); err != nil {
		t.Fatalf("%s seed architecture_sources: %v", s.Role, err)
	}
}

// r4PreparedSeedDeliveryIssue makes project's components part of the delivery timeline: the
// timeline names the components of each project whose issue a pull request in its window names.
func r4PreparedSeedDeliveryIssue(t *testing.T, s *r4PreparedStack, project string) {
	t.Helper()
	ans := s.call(t, credPersonalPerson, http.MethodPost, "/api/v1/issues", r4PreparedJSON(t, map[string]any{
		"project": project, "title": "R4 delivery issue",
		"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	}), nil)
	var created struct {
		Key string `json:"key"`
	}
	if ans.status != http.StatusCreated || json.Unmarshal(ans.body, &created) != nil || created.Key == "" {
		t.Fatalf("%s create delivery issue status=%d code=%s", s.Role, ans.status, ans.code())
	}
	if _, err := s.Pool.Exec(context.Background(), `
		insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, issue_key)
		values ('acme/widgets', 1, 'feat: R4 delivery', 'https://github.com/acme/widgets/pull/1', 'octocat',
			now() - interval '2 hours', now() - interval '1 hour', $1)`, created.Key); err != nil {
		t.Fatalf("%s seed delivery pull request: %v", s.Role, err)
	}
}

type r4PreparedArchFailShot struct {
	lastError  string
	eventCount int
	eventError string
	eventIDs   []int64
	hasRecip   bool
	status     int
	body       []byte
}

func r4PreparedReadArchFailure(t *testing.T, s *r4PreparedStack, project, repo string, beforeEvents int) (lastError string, newEvents int, lastEventErr string) {
	t.Helper()
	ctx := context.Background()
	var le *string
	if err := s.Pool.QueryRow(ctx, `select last_error from architecture_sources where project_key = $1 and repo = $2`, project, repo).Scan(&le); err != nil {
		t.Fatal(err)
	}
	if le != nil {
		lastError = *le
	}
	rows, err := s.Pool.Query(ctx, `select payload->>'error' from events where project_key = $1 and type = 'architecture.sync_failed' order by id`, project)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var errors []string
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatal(err)
		}
		errors = append(errors, text)
	}
	newEvents = len(errors) - beforeEvents
	if len(errors) > 0 {
		lastEventErr = errors[len(errors)-1]
	}
	return lastError, newEvents, lastEventErr
}

func r4PreparedArchSyncCall(t *testing.T, s *r4PreparedStack, project, owner, repo, shape, idemKey string) httpAnswer {
	t.Helper()
	header := http.Header{}
	if idemKey != "" {
		header.Set("Idempotency-Key", idemKey)
	}
	switch shape {
	case "plural-preferred":
		header.Set("Prefer", r4NativePreferRecip)
		return s.call(t, credPersonalPerson, http.MethodPost, "/api/v1/projects/"+project+"/architecture-sources/sync", "", header)
	case "bare-array":
		return s.call(t, credPersonalPerson, http.MethodPost, "/api/v1/projects/"+project+"/architecture-sources/sync", "", header)
	case "v2-page":
		return s.call(t, credPersonalPerson, http.MethodPost, "/api/v2/projects/"+project+"/architecture-syncs", "", header)
	default:
		return s.call(t, credPersonalPerson, http.MethodPost, "/api/v1/projects/"+project+"/architecture-sources/"+owner+"/"+repo+"/sync", "", header)
	}
}

func r4PreparedRecipientsOf(body []byte) (has bool, ids []int64) {
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return false, nil
	}
	raw, ok := top["write_recipients"]
	if !ok {
		return false, nil
	}
	var recip struct {
		EventIDs []int64 `json:"event_ids"`
	}
	_ = json.Unmarshal(raw, &recip)
	return true, recip.EventIDs
}

func r4PreparedArchFailure(t *testing.T, h *identifierRefusalsHarness, name string) {
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewArchGitHub(t)
	const (
		project = "R4AF"
		repoA   = "acme/arch-a"
		repoB   = "acme/arch-b"
	)
	errBody := "R4AFERR1\rR4AFERR2"
	if name == "crlf-lf" {
		errBody = "R4AFCRLF1\r\nR4AFCRLF2"
	}
	gh.setRepo(repoA, &r4PreparedArchRepo{commit: idRefGitHubCommit, treeErrCode: http.StatusInternalServerError, treeErrBody: errBody})
	gh.setRepo(repoB, &r4PreparedArchRepo{commit: idRefGitHubCommit, treeErrCode: http.StatusInternalServerError, treeErrBody: "R4AFOTHER-CLEAN"})

	// Observe the exact raw error text on one role first when a case needs a seeded prior derived
	// from it (legacy-raw, cr-lf-equivalent, crlf-lf).
	var rawMessage string
	run := func(role r4PreparedRole) r4PreparedArchFailShot {
		s := r4PreparedStart(t, h, role, r4PreparedStackOptions{GitHubURL: gh.server.URL, Label: "archfail-" + name})
		defer s.stop(t)
		var prior *string
		switch name {
		case "legacy-raw":
			p := rawMessage
			prior = &p
		case "cr-lf-equivalent":
			p := r4PreparedLineFeeds(rawMessage)
			prior = &p
		case "different":
			p := "an unrelated prior failure"
			prior = &p
		case "crlf-lf":
			p := strings.ReplaceAll(rawMessage, "\r\n", "\n")
			prior = &p
		}
		r4PreparedSeedArchSource(t, s, project, repoA, prior)
		if name == "other-source-event" {
			// Source A carries an already-matching normalized prior (suppressed on H); source B
			// has a null prior and must keep its own sync_failed event.
			p := r4PreparedLineFeeds(rawMessage)
			r4PreparedSeedArchSource(t, s, project, repoA, &p)
			r4PreparedSeedArchSource(t, s, project, repoB, nil)
		}
		beforeEvents := countRows(t, context.Background(), s.storeOf(t).Pool,
			`select count(*) from events where project_key = $1 and type = 'architecture.sync_failed'`, project)

		var ans httpAnswer
		switch name {
		case "repeat":
			r4PreparedArchSyncCall(t, s, project, "acme", "arch-a", "single-source-object", "")
			beforeEvents = countRows(t, context.Background(), s.storeOf(t).Pool,
				`select count(*) from events where project_key = $1 and type = 'architecture.sync_failed'`, project)
			ans = r4PreparedArchSyncCall(t, s, project, "acme", "arch-a", "single-source-object", "")
		case "plural-preferred", "bare-array", "v2-page", "single-source-object":
			ans = r4PreparedArchSyncCall(t, s, project, "acme", "arch-a", name, "")
		case "keyed":
			key := "r4p-arch-fail-key"
			ans = r4PreparedArchSyncCall(t, s, project, "acme", "arch-a", "v2-page", key)
			for _, prefer := range []string{"", r4NativePreferRecip} {
				hdr := http.Header{"Idempotency-Key": {key}}
				if prefer != "" {
					hdr.Set("Prefer", prefer)
				}
				replay := s.call(t, credPersonalPerson, http.MethodPost, "/api/v2/projects/"+project+"/architecture-syncs", "", hdr)
				if replay.status != ans.status {
					t.Errorf("%s keyed replay status=%d want %d", role.Name, replay.status, ans.status)
				}
			}
		case "shared-flight":
			answers := make(chan httpAnswer, 2)
			for range 2 {
				go func() {
					answers <- r4PreparedArchSyncCall(t, s, project, "acme", "arch-a", "single-source-object", "")
				}()
			}
			ans = <-answers
			other := <-answers
			if ans.status != http.StatusOK || other.status != http.StatusOK {
				t.Fatalf("%s shared-flight statuses=%d,%d", role.Name, ans.status, other.status)
			}
			_, idsA := r4PreparedRecipientsOf(ans.body)
			_, idsB := r4PreparedRecipientsOf(other.body)
			union := map[int64]bool{}
			for _, id := range append(slices.Clone(idsA), idsB...) {
				union[id] = true
			}
			if events := countRows(t, context.Background(), s.storeOf(t).Pool,
				`select count(*) from events where project_key = $1 and type = 'architecture.sync_failed'`, project) - beforeEvents; len(union) != events {
				t.Errorf("%s shared-flight: answers named %d distinct event ids for %d appended events", role.Name, len(union), events)
			}
		case "other-source-event":
			ans = r4PreparedArchSyncCall(t, s, project, "acme", "arch-a", "v2-page", "")
		default:
			ans = r4PreparedArchSyncCall(t, s, project, "acme", "arch-a", "single-source-object", "")
		}
		if ans.status != http.StatusOK {
			t.Fatalf("%s arch sync status=%d", role.Name, ans.status)
		}
		lastErr, newEv, evErr := r4PreparedReadArchFailure(t, s, project, repoA, beforeEvents)
		hasRecip, ids := r4PreparedRecipientsOf(ans.body)
		r4PreparedEvidence(t, []string{"D21"}, fmt.Sprintf("role=%s case=%s events=%d has_recip=%t ids=%d", role.Name, name, newEv, hasRecip, len(ids)), r4PreparedShape(lastErr))
		return r4PreparedArchFailShot{
			lastError: lastErr, eventCount: newEv, eventError: evErr,
			eventIDs: ids, hasRecip: hasRecip, status: ans.status, body: ans.body,
		}
	}

	// Capture B's exact raw error first whenever a case seeds a prior from it.
	if name == "legacy-raw" || name == "cr-lf-equivalent" || name == "crlf-lf" || name == "other-source-event" {
		probeRole := roles.Head
		if roles.Base != nil {
			probeRole = *roles.Base
		}
		probe := r4PreparedStart(t, h, probeRole, r4PreparedStackOptions{GitHubURL: gh.server.URL, Label: "archfail-probe"})
		r4PreparedSeedArchSource(t, probe, project, repoA, nil)
		r4PreparedArchSyncCall(t, probe, project, "acme", "arch-a", "single-source-object", "")
		rawMessage, _, _ = r4PreparedReadArchFailure(t, probe, project, repoA, 0)
		probe.stop(t)
	}

	if roles.Warning != nil && name == "null" {
		run(*roles.Warning)
	}
	var base *r4PreparedArchFailShot
	if roles.Base != nil {
		shot := run(*roles.Base)
		base = &shot
	}
	head := run(roles.Head)

	if base != nil {
		if name == "crlf-lf" {
			r4PreparedRequireSame(t, "architecture-failure/crlf-lf", base.lastError, head.lastError)
		} else {
			r4PreparedRequirePrepared(t, "architecture-failure/"+name, base.lastError, head.lastError)
		}
	} else if name != "crlf-lf" && r4PreparedHoldsLoneCR(head.lastError) {
		t.Errorf("architecture-failure/%s: last_error holds a lone CR", name)
	}
	switch name {
	case "null", "different", "crlf-lf", "single-source-object", "plural-preferred", "v2-page", "bare-array", "keyed", "shared-flight":
		if head.eventCount != 1 {
			t.Errorf("architecture-failure/%s: emitted %d sync_failed events, want 1", name, head.eventCount)
		}
		if head.eventError != head.lastError {
			t.Errorf("architecture-failure/%s: event payload.error differs from source last_error", name)
		}
	case "repeat", "legacy-raw", "cr-lf-equivalent":
		if name == "cr-lf-equivalent" && base != nil && base.eventCount != 1 {
			t.Errorf("architecture-failure/cr-lf-equivalent: B emitted %d events for a raw text differing from its LF prior, want 1", base.eventCount)
		}
		if head.eventCount != 0 {
			t.Errorf("architecture-failure/%s: emitted %d sync_failed events, want 0 (normalized prior matched)", name, head.eventCount)
		}
		if len(head.eventIDs) != 0 {
			t.Errorf("architecture-failure/%s: suppressed event still reported event_ids %v", name, head.eventIDs)
		}
	case "other-source-event":
		if head.eventCount != 1 {
			t.Errorf("architecture-failure/other-source-event: emitted %d events, want 1 (source B survives source A suppression)", head.eventCount)
		}
	}
	if name == "bare-array" && head.hasRecip {
		t.Error("architecture-failure/bare-array: unpreferred unkeyed plural answer must carry no write_recipients")
	}
	if (name == "plural-preferred" || name == "v2-page" || name == "single-source-object") && !head.hasRecip {
		t.Errorf("architecture-failure/%s: answer lacked write_recipients", name)
	}
}

func r4PreparedArchNote(titleYAML string, paths []string, prose string) []byte {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "title: %s\n", titleYAML)
	if len(paths) > 0 {
		b.WriteString("paths:\n")
		for _, p := range paths {
			fmt.Fprintf(&b, "  - %q\n", p)
		}
	}
	b.WriteString("---\n\n")
	b.WriteString(prose)
	b.WriteByte('\n')
	return []byte(b.String())
}

func r4PreparedComponentDigest(title, prose string, paths []string) string {
	if paths == nil {
		paths = []string{}
	}
	encoded, _ := json.Marshal(struct {
		Title     string   `json:"title"`
		Prose     string   `json:"prose"`
		Parent    string   `json:"parent"`
		External  bool     `json:"external"`
		Paths     []string `json:"paths"`
		DependsOn []string `json:"depends_on"`
	}{title, prose, "", false, paths, []string{}})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

type r4PreparedArchTitleShot struct {
	title          string
	prose          string
	paths          []string
	digest         string
	madeAt         time.Time
	changedAt      time.Time
	snapshotFile   string
	treeTitle      string
	deliveryTitle  string
	referenceTitle string
	syncedEvents   int
}

func r4PreparedReadComponent(t *testing.T, s *r4PreparedStack, project, id string) r4PreparedArchTitleShot {
	t.Helper()
	ctx := context.Background()
	var shot r4PreparedArchTitleShot
	if err := s.Pool.QueryRow(ctx, `select title, prose, paths from components where project_key = $1 and id = $2`, project, id).Scan(&shot.title, &shot.prose, &shot.paths); err != nil {
		var lastError *string
		_ = s.Pool.QueryRow(ctx, `select last_error from architecture_sources where project_key = $1 order by id limit 1`, project).Scan(&lastError)
		detail := "none"
		if lastError != nil {
			detail = *lastError
		}
		t.Fatalf("%s read component: %v (source last_error: %s)", s.Role, err, detail)
	}
	if err := s.Pool.QueryRow(ctx, `select digest, made_at, changed_at from component_facts where project_key = $1 and id = $2`, project, id).Scan(&shot.digest, &shot.madeAt, &shot.changedAt); err != nil {
		t.Fatalf("%s read component_facts: %v", s.Role, err)
	}
	var files map[string]string
	var rawFiles []byte
	if err := s.Pool.QueryRow(ctx, `select files from architecture_snapshots where project_key = $1 order by id desc limit 1`, project).Scan(&rawFiles); err != nil {
		t.Fatalf("%s read snapshot: %v", s.Role, err)
	}
	_ = json.Unmarshal(rawFiles, &files)
	shot.snapshotFile = files[id+".md"]
	shot.syncedEvents = countRows(t, ctx, s.storeOf(t).Pool,
		`select count(*) from events where project_key = $1 and type = 'architecture.synced'`, project)
	ans := s.call(t, credPersonalPerson, http.MethodGet, "/api/v2/projects/"+project+"/architecture", "", nil)
	if ans.status == http.StatusOK {
		var resp struct {
			Components []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			} `json:"components"`
		}
		if json.Unmarshal(ans.body, &resp) == nil {
			for _, c := range resp.Components {
				if c.ID == id {
					shot.treeTitle = c.Title
				}
			}
		}
	}
	if timeline := s.call(t, credPersonalPerson, http.MethodGet, "/api/v2/delivery/timeline", "", nil); timeline.status == http.StatusOK {
		var resp struct {
			Components map[string]struct {
				Title string `json:"title"`
			} `json:"components"`
		}
		if json.Unmarshal(timeline.body, &resp) == nil {
			shot.deliveryTitle = resp.Components[project+"/"+id].Title
		}
	}
	return shot
}

// r4PreparedComponentReferenceHead is the head of the component's title a reference to it shows:
// a component node answers no text of its own (refs.loadComponentNodes sets no whole text), so the
// head is the excerpt of the component at the far end of a comment's mention edge.
func r4PreparedComponentReferenceHead(t *testing.T, s *r4PreparedStack, project, id string) string {
	t.Helper()
	issueKey := r4PreparedCreateIssue(t, s, "R4 component reference")
	commented := s.call(t, credPersonalPerson, http.MethodPost, "/api/v1/issues/"+url.PathEscape(issueKey)+"/comments",
		r4PreparedJSON(t, map[string]any{
			"body":  "See dispatch://" + project + "/component/" + id + " for the engine.",
			"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		}), nil)
	if commented.status/100 != 2 {
		t.Fatalf("%s comment naming the component status=%d code=%s", s.Role, commented.status, commented.code())
	}
	from := "dispatch://" + issueKey + "/comment/" + r4PreparedFindID(t, commented.body)
	var head string
	r4PreparedPoll(t, s.Role+" mention edge from the comment to the component", r4PreparedWait, func() (string, bool) {
		refs := s.call(t, credPersonalPerson, http.MethodGet, "/api/v1/references?from="+url.QueryEscape(from), "", nil)
		if refs.status != http.StatusOK {
			return fmt.Sprintf("status=%d code=%s", refs.status, refs.code()), false
		}
		var resp struct {
			Edges []struct {
				Node struct {
					Kind string `json:"kind"`
					ID   string `json:"id"`
				} `json:"node"`
				Excerpt *struct {
					Text string `json:"text"`
				} `json:"excerpt"`
			} `json:"edges"`
		}
		if err := json.Unmarshal(refs.body, &resp); err != nil {
			return "decode: " + err.Error(), false
		}
		for _, edge := range resp.Edges {
			if edge.Node.Kind == "component" && edge.Node.ID == project+"/"+id && edge.Excerpt != nil {
				head = edge.Excerpt.Text
				return "", true
			}
		}
		return fmt.Sprintf("edges=%d, none to the component with an excerpt", len(resp.Edges)), false
	})
	return head
}

func r4PreparedArchTitle(t *testing.T, h *identifierRefusalsHarness, name string) {
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewArchGitHub(t)
	const (
		project = "R4AT"
		repo    = "acme/arch-title"
		compID  = "engine"
		prose   = "Component summary."
	)
	rawTitle := "R4ATTITLEA\rR4ATTITLEB"
	escapedTitleYAML := `"R4ATTITLEA\rR4ATTITLEB"`
	exactPaths := []string{
		"pkg/exact\rfile.go",
		"pkg/dir\rowner",
		"pkg/glob\r*.go",
	}
	noteCR := r4PreparedArchNote(escapedTitleYAML, exactPaths, prose)
	noteLF := r4PreparedArchNote(`"R4ATTITLEA\nR4ATTITLEB"`, exactPaths, prose)

	run := func(role r4PreparedRole) r4PreparedArchTitleShot {
		gh.setRepo(repo, &r4PreparedArchRepo{
			commit:  idRefGitHubCommit,
			treeSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			files:   map[string][]byte{compID + ".md": noteCR},
		})
		s := r4PreparedStart(t, h, role, r4PreparedStackOptions{GitHubURL: gh.server.URL, Label: "archtitle-" + name})
		defer s.stop(t)
		r4PreparedSeedArchSource(t, s, project, repo, nil)
		if name == "delivery-live" {
			r4PreparedSeedCauseFamily(t, s, "delivery_reconcile")
		}
		if name == "null-digest" || name == "raw-digest" {
			oldTime := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
			var seedDigest *string
			if name == "raw-digest" {
				d := r4PreparedComponentDigest(rawTitle, "\n"+prose+"\n", exactPaths)
				seedDigest = &d
			}
			if _, err := s.Pool.Exec(context.Background(), `
				insert into component_facts (project_key, id, made_at, changed_at, digest)
				values ($1, $2, $3, $3, $4)`, project, compID, oldTime, seedDigest); err != nil {
				t.Fatalf("seed component_facts: %v", err)
			}
		}

		ans := r4PreparedArchSyncCall(t, s, project, "acme", "arch-title", "single-source-object", "")
		if ans.status != http.StatusOK {
			t.Fatalf("%s arch title first sync status=%d", role.Name, ans.status)
		}
		if name == "delivery-live" {
			r4PreparedSeedDeliveryIssue(t, s, project)
		}
		first := r4PreparedReadComponent(t, s, project, compID)

		switch name {
		case "reprojection":
			gh.setRepo(repo, &r4PreparedArchRepo{
				commit:  idRefGitHubRollbackCommit,
				treeSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				files:   map[string][]byte{compID + ".md": r4PreparedArchNote(`"R4ATNEW\rTITLE"`, exactPaths, prose)},
			})
			r4PreparedArchSyncCall(t, s, project, "acme", "arch-title", "single-source-object", "")
		case "cr-lf-equivalent":
			gh.setRepo(repo, &r4PreparedArchRepo{
				commit:  idRefGitHubRollbackCommit,
				treeSHA: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				files:   map[string][]byte{compID + ".md": noteLF},
			})
			r4PreparedArchSyncCall(t, s, project, "acme", "arch-title", "single-source-object", "")
		case "same-commit":
			r4PreparedArchSyncCall(t, s, project, "acme", "arch-title", "single-source-object", "")
		case "same-tree":
			gh.setRepo(repo, &r4PreparedArchRepo{
				commit:  idRefGitHubRollbackCommit,
				treeSHA: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				files:   map[string][]byte{compID + ".md": noteCR},
			})
			r4PreparedArchSyncCall(t, s, project, "acme", "arch-title", "single-source-object", "")
		}
		second := r4PreparedReadComponent(t, s, project, compID)
		if name == "reference-head" {
			second.referenceTitle = r4PreparedComponentReferenceHead(t, s, project, compID)
		}
		if name == "null-digest" && !second.changedAt.Equal(time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)) {
			t.Errorf("%s null-digest: changed_at moved from unrecorded seed time", role.Name)
		}
		if (name == "same-commit" || name == "same-tree") && second.syncedEvents != first.syncedEvents {
			t.Errorf("%s %s: early exit still emitted architecture.synced", role.Name, name)
		}
		if name == "cr-lf-equivalent" && role.Name != "B" && role.Name != "W" && !second.changedAt.Equal(first.changedAt) {
			t.Errorf("%s cr-lf-equivalent: digest-equivalent CR->LF title changed component_facts.changed_at", role.Name)
		}
		if name == "raw-digest" && role.Name != "B" && role.Name != "W" && second.changedAt.Equal(time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)) {
			t.Errorf("%s raw-digest: prepared digest did not replace raw digest and update changed_at", role.Name)
		}
		r4PreparedEvidence(t, []string{"D22"}, fmt.Sprintf("role=%s case=%s synced=%d digest=%s", role.Name, name, second.syncedEvents, second.digest[:12]), r4PreparedShape(second.title))
		return second
	}

	if roles.Warning != nil && name == "new-facts" {
		run(*roles.Warning)
	}
	var base *r4PreparedArchTitleShot
	if roles.Base != nil {
		shot := run(*roles.Base)
		base = &shot
	}
	head := run(roles.Head)

	if head.snapshotFile != string(noteCR) && name != "reprojection" && name != "cr-lf-equivalent" {
		t.Error("architecture snapshot file was modified from the committed YAML bytes")
	}
	if !slices.Equal(head.paths, exactPaths) {
		t.Errorf("architecture-title/%s: exact Paths[] selectors changed (got %d paths)", name, len(head.paths))
	}
	if head.prose != "\n"+prose+"\n" {
		t.Errorf("architecture-title/%s: component prose differs from the committed note body", name)
	}
	if wantDigest := r4PreparedComponentDigest(head.title, head.prose, exactPaths); head.digest != wantDigest {
		t.Errorf("architecture-title/%s: component_facts.digest %s != digest of stored title %s", name, head.digest[:12], wantDigest[:12])
	}
	if head.treeTitle != "" && head.treeTitle != head.title {
		t.Errorf("architecture-title/%s: API tree title differs from stored components.title", name)
	}
	switch name {
	case "api-tree":
		if head.treeTitle == "" {
			t.Error("architecture-title/api-tree: the API tree answer named no title for the component")
		}
	case "delivery-live":
		if head.deliveryTitle != head.title {
			t.Errorf("architecture-title/delivery-live: delivery component title differs from stored title (%s vs %s)", r4PreparedShape(head.deliveryTitle), r4PreparedShape(head.title))
		}
	case "reference-head":
		if head.referenceTitle == "" || !strings.HasPrefix(head.title, strings.TrimSuffix(head.referenceTitle, "…")) {
			t.Errorf("architecture-title/reference-head: graph reference head is not derived from stored title (%s vs %s)", r4PreparedShape(head.referenceTitle), r4PreparedShape(head.title))
		}
	}
	if base != nil && name != "cr-lf-equivalent" {
		r4PreparedRequirePrepared(t, "architecture-title/"+name, base.title, head.title)
	} else if r4PreparedHoldsLoneCR(head.title) {
		t.Errorf("architecture-title/%s: stored component title holds a raw lone CR", name)
	}
}
