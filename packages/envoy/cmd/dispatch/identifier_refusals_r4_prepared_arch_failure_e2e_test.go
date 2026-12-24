//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/testwait"
)

func init() {
	for _, name := range []string{
		"null", "repeat", "legacy-raw", "cr-lf-equivalent", "different", "crlf-lf",
		"single-source-object", "plural-preferred", "v2-page", "bare-array", "keyed", "shared-flight", "other-source-event",
		"leased-loop", "line-cap", "rune-cap", "shown-cut", "ordinary", "lf", "mixed", "literal",
	} {
		registerR4Case(r4Case{
			Name: "architecture-failure/" + name, PRow: "P12", DRows: []string{"D21", "D38"},
			Run: func(t *testing.T, h *identifierRefusalsHarness) { r4PreparedArchFailure(t, h, name) },
		})
	}
}

const (
	r4PreparedArchFailProject = "R4AF"
	r4PreparedArchFailRepoA   = "acme/arch-a"
	r4PreparedArchFailRepoB   = "acme/arch-b"
)

const (
	r4PreparedJoinMargin   = 2 * time.Second
	r4PreparedJoinAttempts = 5
)

func r4PreparedArchSyncRoute(shape string) (path, pattern string) {
	switch shape {
	case "plural":
		return "/api/v1/projects/" + r4PreparedArchFailProject + "/architecture-sources/sync", "/api/v1/projects/{key}/architecture-sources/sync"
	case "page":
		return "/api/v2/projects/" + r4PreparedArchFailProject + "/architecture-syncs", "/api/v2/projects/{key}/architecture-syncs"
	}
	return "/api/v1/projects/" + r4PreparedArchFailProject + "/architecture-sources/acme/arch-a/sync", "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync"
}

func r4PreparedArchSyncRequest(t *testing.T, s *r4PreparedStack, wrote chan struct{}) *http.Request {
	t.Helper()
	path, _ := r4PreparedArchSyncRoute("")
	header := s.credentialHeaders(t, credPersonalPerson, http.MethodPost, path)
	header.Set("User-Agent", s.harness.nextUserAgent("r4p-"+s.Role))
	request, err := http.NewRequest(http.MethodPost, s.Process.url(path), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header = header
	request.Host = idRefCanonicalHost
	var once sync.Once
	return request.WithContext(httptrace.WithClientTrace(request.Context(), &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) { once.Do(func() { close(wrote) }) },
	}))
}

type r4PreparedSent struct {
	answer httpAnswer
	win    identifierTimeWindow
	err    error
}

func r4PreparedSend(client *http.Client, request *http.Request) r4PreparedSent {
	identifierRecordPresentation(request.URL.String(), request.Header)
	win := identifierTimeWindow{Start: time.Now()}
	response, err := client.Do(request)
	if err != nil {
		return r4PreparedSent{err: err}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	win.End = time.Now()
	return r4PreparedSent{answer: httpAnswer{status: response.StatusCode, header: response.Header, body: body}, win: win, err: err}
}

func r4PreparedArchFailRepo(name string) *r4PreparedArchRepo {
	repo := &r4PreparedArchRepo{commit: idRefGitHubCommit, treeSHA: "cccccccccccccccccccccccccccccccccccccccc", treeErrCode: http.StatusInternalServerError}
	switch name {
	case "crlf-lf":
		repo.treeErrBody = "R4AFCRLF1\r\nR4AFCRLF2"
	case "ordinary":
		repo.treeErrBody = "R4AFPLAIN1-R4AFPLAIN2"
	case "lf":
		repo.treeErrBody = "R4AFLF1\nR4AFLF2"
	case "mixed":
		repo.treeErrBody = "R4AFMIX1\r\r\nR4AFMIX2"
	case "literal":
		repo.treeErrBody = `R4AFLIT1\rR4AFLIT2`
	case "shown-cut":
		repo.treeErrBody = strings.Repeat("s", 511) + "\r\n" + strings.Repeat("t", 64)
	case "line-cap":
		repo.treeErrCode = 0
		repo.files = map[string][]byte{"bad\rname.md": []byte("---\ntitle: x\n---\n")}
		for index := range 120 {
			repo.files[fmt.Sprintf("bad_name_%03d.md", index)] = []byte("---\ntitle: x\n---\n")
		}
	case "rune-cap":
		repo.treeErrCode = 0
		repo.files = map[string][]byte{"bad\r" + strings.Repeat("€", 1400) + ".md": []byte("---\ntitle: x\n---\n")}
	default:
		repo.treeErrBody = "R4AFERR1\rR4AFERR2"
	}
	return repo
}

func r4PreparedArchFailPrior(name, raw string) *string {
	var prior string
	switch name {
	case "legacy-raw":
		prior = raw
	case "cr-lf-equivalent", "other-source-event":
		prior = r4PreparedLineFeeds(raw)
	case "different":
		prior = "an unrelated prior failure"
	case "crlf-lf":
		prior = strings.ReplaceAll(raw, "\r\n", "\n")
	default:
		return nil
	}
	return &prior
}

func r4PreparedArchFailSuppressed(name string) bool {
	return name == "cr-lf-equivalent" || name == "other-source-event"
}

func r4PreparedSendArchSync(t *testing.T, obs *r4Observation, answer string, s *r4PreparedStack, shape, key, prefer string) httpAnswer {
	t.Helper()
	header := http.Header{}
	if key != "" {
		header.Set("Idempotency-Key", key)
	}
	if prefer != "" {
		header.Set("Prefer", prefer)
	}
	path, pattern := r4PreparedArchSyncRoute(shape)
	before := r4PreparedArchCatalog(t, s, "architecture_sources")
	win := identifierTimeWindow{Start: time.Now()}
	ans, transferEncoding, effects := s.windowedCallFramed(t, credPersonalPerson, http.MethodPost, path, "", header)
	win.End = time.Now()
	r4PreparedObserveFramedAnswer(obs, answer, http.MethodPost, ans, transferEncoding, win)
	r4PreparedObserveSent(obs, answer, s, identifierBuiltRequest{Method: http.MethodPost, Path: path, Headers: header, Credential: credPersonalPerson}, pattern)
	r4ObserveWindow(obs, answer, effects)
	r4PreparedArchRememberWrites(t, obs, s, answer, win, before, r4PreparedArchWatch{
		table: "architecture_sources", selectors: map[string]any{"project_key": r4PreparedArchFailProject}, columns: []string{"last_sync_at"},
	})
	r4PreparedObserveSources(t, obs, s)
	return ans
}

// TestR4PreparedArchSyncKeepsItsFraming holds the sync answer's capture to the framing check of an
// answer whose body WB-1 explains (verifyWrittenFramings): an answer past net/http's buffer comes
// chunked with no Content-Length, which the check takes only from the Transfer-Encoding the capture
// kept (r4PreparedObserveFramedAnswer). An observation that drops it, as r4PreparedObserveAnswer
// does, fails by name, as both sides of census 22's architecture-failure/line-cap and rune-cap did
// at 4,818 and 4,879 bytes; a short answer with its Content-Length passes either way.
func TestR4PreparedArchSyncKeepsItsFraming(t *testing.T) {
	t.Parallel()
	win := identifierTimeWindow{Start: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)}
	win.End = win.Start.Add(time.Second)
	answer := func(n int) httpAnswer {
		body := []byte(`{"value":"` + strings.Repeat("a", n-len(`{"value":""}`+"\n")) + `"}` + "\n")
		header := http.Header{"Content-Type": {"application/json"}}
		if len(body) <= identifierBufferBeforeChunkingLength {
			header.Set("Content-Length", strconv.Itoa(len(body)))
		}
		return httpAnswer{status: http.StatusOK, header: header, body: body}
	}
	framed := func(name string, observe func(obs *r4Observation, ans httpAnswer)) identifierComparisonResult {
		left, right := r4PreparedNewObservation("W"), r4PreparedNewObservation("B")
		observe(left, answer(4818))
		observe(right, answer(4879))
		var res identifierComparisonResult
		verifyWrittenFramings(left.Answers[name], right.Answers[name], &res)
		return res
	}
	kept := framed("sync", func(obs *r4Observation, ans httpAnswer) {
		r4PreparedObserveFramedAnswer(obs, "sync", http.MethodPost, ans, []string{"chunked"}, win)
	})
	if len(kept.Differences) != 0 {
		t.Fatalf("chunked answers whose capture kept their Transfer-Encoding must frame as their bytes give them: %v", kept.Differences)
	}
	for _, side := range []string{"left", "right"} {
		if !slices.ContainsFunc(kept.Bindings, func(b identifierBindingRecord) bool {
			return b.Kind == "derived-written-framing" && strings.HasPrefix(b.Source, side+" ")
		}) {
			t.Errorf("the %s side's framing must be bound as derived from its written bytes: %+v", side, kept.Bindings)
		}
	}
	dropped := framed("sync", func(obs *r4Observation, ans httpAnswer) {
		r4PreparedObserveAnswer(obs, "sync", http.MethodPost, ans, win)
	})
	for _, side := range []string{"left", "right"} {
		want := side + ` framing Content-Encoding="" Content-Length="" Transfer-Encoding="" is not the ""/""/"chunked"`
		if !slices.ContainsFunc(dropped.Differences, func(d string) bool { return strings.HasPrefix(d, want) }) {
			t.Errorf("a capture that drops the Transfer-Encoding must fail naming %q: %v", want, dropped.Differences)
		}
	}
	short := func(obs *r4Observation, _ httpAnswer) {
		r4PreparedObserveFramedAnswer(obs, "sync", http.MethodPost, answer(600), nil, win)
	}
	if res := framed("sync", short); len(res.Differences) != 0 {
		t.Errorf("a short answer with its Content-Length must frame as its bytes give it: %v", res.Differences)
	}
}

func r4PreparedObserveArchFailure(t *testing.T, obs *r4Observation, s *r4PreparedStack, lastEvent int64) {
	t.Helper()
	r4PreparedObserveRows(t, obs, "architecture_sources", []string{"repo"}, s, `
		select row_to_json(r)::text from (
			select repo, branch, enabled, last_error, last_commit, last_tree_sha, last_sync_at
			from architecture_sources where project_key = $1 order by repo
		) r`, r4PreparedArchFailProject)
	r4PreparedObserveRows(t, obs, "events", []string{"id"}, s, `
		select row_to_json(r)::text from (
			select id, type, actor, payload, notify, seq, project_key from events where id > $1 order by id
		) r`, lastEvent)
	r4PreparedObserveRows(t, obs, "project_sequence", []string{"key"}, s, `
		select row_to_json(r)::text from (
			select key, last_seq from projects where key=$1
		) r`, r4PreparedArchFailProject)
	for _, read := range []struct{ path, pattern string }{
		{"/api/v1/projects/" + r4PreparedArchFailProject + "/architecture-sources", "/api/v1/projects/{key}/architecture-sources"},
		{"/api/v2/projects/" + r4PreparedArchFailProject + "/architecture-sources", "/api/v2/projects/{key}/architecture-sources"},
	} {
		win := identifierTimeWindow{Start: time.Now()}
		ans, effects := s.windowedCall(t, credPersonalPerson, http.MethodGet, read.path, "", nil)
		win.End = time.Now()
		if ans.status != http.StatusOK {
			t.Errorf("%s GET %s status=%d code=%s", s.Role, read.path, ans.status, ans.code())
		}
		r4PreparedObserveAnswer(obs, "read "+read.path, http.MethodGet, ans, win)
		r4PreparedObserveSent(obs, "read "+read.path, s, identifierBuiltRequest{Method: http.MethodGet, Path: read.path, Credential: credPersonalPerson}, read.pattern)
		r4ObserveWindow(obs, "read "+read.path, effects)
	}
}

func r4PreparedArchFailView(t *testing.T, base *r4Observation) *r4Observation {
	t.Helper()
	view := *base
	view.Role = base.Role + "|without source A's event"
	view.Tables = map[string][]r4TableRow{}
	dropped := map[string]bool{}
	var droppedSequences []int64
	for _, row := range base.Tables["events"] {
		if row.Columns["type"] == "architecture.sync_failed" {
			if payload, _ := row.Columns["payload"].(map[string]any); payload["repo"] == r4PreparedArchFailRepoA {
				dropped[fmt.Sprint(row.Columns["id"])] = true
				seq, err := row.Columns["seq"].(json.Number).Int64()
				if err != nil {
					t.Fatal(err)
				}
				droppedSequences = append(droppedSequences, seq)
			}
		}
	}
	if len(dropped) != 1 {
		t.Fatalf("%s appended %d sync_failed events for source A, want 1", base.Role, len(dropped))
	}
	for table, rows := range base.Tables {
		for _, row := range rows {
			if table == "events" && dropped[fmt.Sprint(row.Columns["id"])] ||
				table == "published" && dropped[strings.TrimPrefix(row.Key, "event_id=")] {
				continue
			}
			if table == "project_sequence" {
				columns := maps.Clone(row.Columns)
				seq, err := columns["last_seq"].(json.Number).Int64()
				if err != nil {
					t.Fatal(err)
				}
				columns["last_seq"] = json.Number(strconv.FormatInt(seq-int64(len(dropped)), 10))
				row.Columns = columns
			}
			adjust := func(columns map[string]any) map[string]any {
				out := maps.Clone(columns)
				if raw, ok := out["seq"].(json.Number); ok {
					seq, err := raw.Int64()
					if err != nil {
						t.Fatal(err)
					}
					before := int64(0)
					for _, droppedSeq := range droppedSequences {
						if droppedSeq < seq {
							before++
						}
					}
					out["seq"] = json.Number(strconv.FormatInt(seq-before, 10))
				}
				return out
			}
			if table == "events" {
				row.Columns = adjust(row.Columns)
			}
			if table == "published" {
				columns := maps.Clone(row.Columns)
				if event, ok := columns["event"].(map[string]any); ok {
					columns["event"] = adjust(event)
				}
				row.Columns = columns
			}
			view.Tables[table] = append(view.Tables[table], row)
		}
	}
	view.Answers = map[string]identifierObservedAnswer{}
	movedIDs := map[string]map[int]int{}
	for name, answer := range base.Answers {
		decoded, err := decodeStrictJSON(answer.Body)
		object, _ := decoded.(map[string]any)
		recipients, _ := object["write_recipients"].(map[string]any)
		ids, _ := recipients["event_ids"].([]any)
		if err != nil || ids == nil {
			view.Answers[name] = answer
			continue
		}
		kept := []any{}
		moved := map[int]int{}
		for index, id := range ids {
			if !dropped[fmt.Sprint(id)] {
				moved[index] = len(kept)
				kept = append(kept, id)
			}
		}
		recipients["event_ids"] = kept
		movedIDs["answer:"+name+":$.write_recipients.event_ids["] = moved
		body, err := json.Marshal(object)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(string(answer.Body), "\n") {
			body = append(body, '\n')
		}
		answer.Header = answer.Header.Clone()
		if answer.Header.Get("Content-Length") != "" {
			answer.Header.Set("Content-Length", strconv.Itoa(len(body)))
		}
		answer.Body = body
		view.Answers[name] = answer
	}
	for name, answer := range view.Answers {
		if answer.RequestEffects != nil && answer.RequestEffects.Tables != nil {
			answer.RequestEffects = r4PreparedArchFailEffectsView(t, answer.RequestEffects, dropped, droppedSequences)
			view.Answers[name] = answer
		}
	}

	r4PreparedCopyFacts(t, base, &view, func(path string) (string, bool) {
		for prefix, moved := range movedIDs {
			rest, ok := strings.CutPrefix(path, prefix)
			if !ok {
				continue
			}
			index, tail, _ := strings.Cut(rest, "]")
			at, err := strconv.Atoi(index)
			if err != nil {
				return "", false
			}
			to, kept := moved[at]
			if !kept {
				return "", false
			}
			return prefix + strconv.Itoa(to) + "]" + tail, true
		}
		return path, true
	})
	return &view
}

func r4PreparedArchFailEffectsView(t *testing.T, delta *identifierRequestEffectDelta, dropped map[string]bool, droppedSequences []int64) *identifierRequestEffectDelta {
	t.Helper()
	numberOf := func(image map[string]any, column string) (int64, bool) {
		raw, ok := image[column].(json.Number)
		if !ok {
			return 0, false
		}
		n, err := raw.Int64()
		if err != nil {
			t.Fatal(err)
		}
		return n, true
	}
	droppedBelow := func(seq int64) int64 {
		var n int64
		for _, droppedSeq := range droppedSequences {
			if droppedSeq <= seq {
				n++
			}
		}
		return n
	}
	view := *delta
	view.Tables = map[string][]r4TableRow{}
	for table, rows := range delta.Tables {
		for _, row := range rows {
			columns := maps.Clone(row.Columns)
			for _, side := range []string{"before", "after"} {
				image, ok := columns[side].(map[string]any)
				if !ok {
					continue
				}
				image = maps.Clone(image)
				switch {
				case table == "events" && dropped[fmt.Sprint(image["id"])]:
					columns = nil
				case table == "events":
					if seq, ok := numberOf(image, "seq"); ok {
						image["seq"] = json.Number(strconv.FormatInt(seq-droppedBelow(seq-1), 10))
					}
				case table == "projects" && image["key"] == r4PreparedArchFailProject:
					if seq, ok := numberOf(image, "last_seq"); ok {
						image["last_seq"] = json.Number(strconv.FormatInt(seq-droppedBelow(seq), 10))
					}
				}
				if columns == nil {
					break
				}
				columns[side] = image
			}
			if columns == nil || table == "projects" && jsonEqualExact(columns["before"], columns["after"]) {
				continue
			}
			view.Tables[table] = append(view.Tables[table], r4TableRow{Key: row.Key, Columns: columns})
		}
	}
	var events []int64
	for _, row := range delta.Tables["events"] {
		after, _ := row.Columns["after"].(map[string]any)
		if id, ok := numberOf(after, "id"); ok {
			events = append(events, id)
		}
	}
	slices.Sort(events)
	var droppedAt []int
	for index, id := range events {
		if dropped[strconv.FormatInt(id, 10)] {
			droppedAt = append(droppedAt, index)
		}
	}
	if len(droppedAt) == 0 {
		return &view
	}
	view.Calls, view.Probes = maps.Clone(delta.Calls), maps.Clone(delta.Probes)
	if calls, ok := delta.Calls["nats"]; ok {
		var removed []int64
		kept := []map[string]any{}
		for _, call := range calls {
			data, _ := call["data"].(map[string]any)
			envelope, _ := data["json"].(map[string]any)
			if source, _ := envelope["source_event_id"].(string); dropped[source] {
				if seq, ok := numberOf(call, "sequence"); ok {
					removed = append(removed, seq)
				}
				continue
			}
			kept = append(kept, call)
		}
		for index, call := range kept {
			kept[index] = r4PreparedArchFailCallView(t, call, removed, droppedBelow)
		}
		view.Calls["nats"] = kept
		if n, ok := view.Probes["nats_stream_head"]; ok {
			view.Probes["nats_stream_head"] = n - int64(len(removed))
		}
	}
	if calls, ok := delta.Calls["listener"]; ok {
		var reads []int
		for index, call := range calls {
			if path, _ := call["path"].(string); strings.HasPrefix(path, "/v1/interests/") {
				reads = append(reads, index)
			}
		}
		if len(reads)%len(events) != 0 {
			t.Fatalf("B's window made %d interests reads for %d events, not the same reads for each", len(reads), len(events))
		}
		share := len(reads) / len(events)
		removed := map[int]bool{}
		for _, index := range droppedAt {
			for _, read := range reads[index*share : (index+1)*share] {
				removed[read] = true
			}
		}
		kept := []map[string]any{}
		for index, call := range calls {
			if !removed[index] {
				kept = append(kept, call)
			}
		}
		view.Calls["listener"] = kept
		if n, ok := view.Probes["listener_requests"]; ok {
			view.Probes["listener_requests"] = n - int64(len(removed))
		}
	}
	return &view
}

func r4PreparedArchFailCallView(t *testing.T, call map[string]any, removed []int64, droppedBelow func(int64) int64) map[string]any {
	t.Helper()
	call = maps.Clone(call)
	if raw, ok := call["sequence"].(json.Number); ok {
		seq, err := raw.Int64()
		if err != nil {
			t.Fatal(err)
		}
		below := int64(0)
		for _, removedSeq := range removed {
			if removedSeq < seq {
				below++
			}
		}
		call["sequence"] = json.Number(strconv.FormatInt(seq-below, 10))
	}
	data, _ := call["data"].(map[string]any)
	envelope, _ := data["json"].(map[string]any)
	text, _ := envelope["payload"].(string)
	event, err := decodeStrictJSON([]byte(text))
	object, _ := event.(map[string]any)
	number, isNumber := object["seq"].(json.Number)
	if err != nil || object["project"] != r4PreparedArchFailProject || !isNumber {
		return call
	}
	seq, err := number.Int64()
	if err != nil {
		t.Fatal(err)
	}
	moved := seq - droppedBelow(seq-1)
	if moved == seq {
		return call
	}
	from, to := fmt.Sprintf(`"seq":%d,`, seq), fmt.Sprintf(`"seq":%d,`, moved)
	raw, _ := data["raw"].(identifierRawJSONBytes)
	rawFrom, rawTo := strings.ReplaceAll(from, `"`, `\"`), strings.ReplaceAll(to, `"`, `\"`)
	if strings.Count(text, from) != 1 || strings.Count(string(raw), rawFrom) != 1 {
		t.Fatalf("B's notification of event seq %d does not carry that seq once in its event and its bytes", seq)
	}
	envelope = maps.Clone(envelope)
	envelope["payload"] = strings.Replace(text, from, to, 1)
	data = maps.Clone(data)
	data["json"] = envelope
	data["raw"] = identifierRawJSONBytes(strings.Replace(string(raw), rawFrom, rawTo, 1))
	call["data"] = data
	return call
}

func r4PreparedArchFailure(t *testing.T, h *identifierRefusalsHarness, name string) {
	roles := r4PreparedRolesOf(h)
	expectsRaw := r4ExpectsRaw(h)
	gh := r4PreparedNewArchGitHub(t)
	gh.setRepo(r4PreparedArchFailRepoA, r4PreparedArchFailRepo(name))
	gh.setRepo(r4PreparedArchFailRepoB, &r4PreparedArchRepo{commit: idRefGitHubCommit, treeErrCode: http.StatusInternalServerError, treeErrBody: "R4AFOTHER-CLEAN"})

	var raw string
	if r4PreparedArchFailPrior(name, "x") != nil && name != "different" {
		probeRole := roles.Head
		if roles.Base != nil {
			probeRole = *roles.Base
		}
		probe := r4PreparedStart(t, h, probeRole, r4PreparedStackOptions{GitHubURL: gh.server.URL, Label: "archfail-probe"})
		r4PreparedSeedArchSource(t, probe, r4PreparedArchFailProject, r4PreparedArchFailRepoA, nil)
		r4PreparedSendArchSync(t, r4PreparedNewObservation(probeRole.Name), "probe", probe, "", "", "")
		if err := probe.Pool.QueryRow(context.Background(), `select coalesce(last_error, '') from architecture_sources where project_key = $1 and repo = $2`,
			r4PreparedArchFailProject, r4PreparedArchFailRepoA).Scan(&raw); err != nil || raw == "" {
			t.Fatalf("probe architecture failure text: %v", err)
		}
		probe.stop(t)
	}

	runOnce := func(role r4PreparedRole) (*r4Observation, string, bool) {
		joined := true
		obs := r4PreparedNewObservation(role.Name)
		opts := r4PreparedStackOptions{GitHubURL: gh.server.URL, Label: "archfail-" + name, Listener: true}
		if name == "leased-loop" {
			opts.Env = map[string]string{"DISPATCH_TEST_HOOKS": "1"}
		}
		s := r4PreparedStart(t, h, role, opts)
		defer s.stop(t)
		sources := r4PreparedArchCatalog(t, s, "architecture_sources")
		seeded := identifierTimeWindow{Start: time.Now()}
		r4PreparedSeedArchSource(t, s, r4PreparedArchFailProject, r4PreparedArchFailRepoA, r4PreparedArchFailPrior(name, raw))
		if name == "other-source-event" {
			r4PreparedSeedArchSource(t, s, r4PreparedArchFailProject, r4PreparedArchFailRepoB, nil)
		}
		seeded.End = time.Now()
		r4PreparedArchRememberWrites(t, obs, s, "the sources' seed", seeded, sources, r4PreparedArchWatch{
			table: "architecture_sources", selectors: map[string]any{"project_key": r4PreparedArchFailProject}, columns: []string{"created_at"},
		})
		r4PreparedAwaitRankCutover(t, s)
		if name == "repeat" {
			before := r4PreparedLastEventID(t, s)
			r4PreparedSendArchSync(t, obs, "first", s, "", "", "")
			s.quiesce(t, role.Name+" after the first sync")
			r4PreparedObserveRows(t, obs, "first|events", []string{"id"}, s, `
				select row_to_json(r)::text from (
					select id, type, actor, payload, notify, seq, project_key from events where id > $1 order by id
				) r`, before)
		}
		s.quiesce(t, role.Name+" before the failing sync")
		lastEvent := r4PreparedLastEventID(t, s)
		streamHead := r4PreparedStreamHead(t, s)
		interestsBefore := r4PreparedListenerCalls(s, "/v1/interests/")
		switch name {
		case "plural-preferred":
			r4PreparedSendArchSync(t, obs, "sync", s, "plural", "", r4NativePreferRecip)
		case "bare-array":
			r4PreparedSendArchSync(t, obs, "sync", s, "plural", "", "")
		case "v2-page", "other-source-event":
			r4PreparedSendArchSync(t, obs, "sync", s, "page", "", "")
		case "keyed":
			const key = "r4p-arch-fail-key"
			r4PreparedSendArchSync(t, obs, "sync", s, "page", key, "")
			for _, prefer := range []string{"", r4NativePreferRecip} {
				r4PreparedSendArchSync(t, obs, "replay|prefer="+prefer, s, "page", key, prefer)
			}
			if !r4PreparedObserveRequestKey(t, obs, "request_keys", "idempotency_key="+key, s, key) {
				t.Errorf("%s architecture-failure/keyed: the keyed sync left no request_keys row", role.Name)
			}
		case "shared-flight":
			gh.resetTreeReads()
			release := gh.holdTokens()
			firstWrote, secondWrote := make(chan struct{}), make(chan struct{})
			firstReq := r4PreparedArchSyncRequest(t, s, firstWrote)
			secondReq := r4PreparedArchSyncRequest(t, s, secondWrote)
			first, second := make(chan r4PreparedSent, 1), make(chan r4PreparedSent, 1)
			window := beginR4Window(t, s.Pool, role.Name+" shared flight")
			go func() { first <- r4PreparedSend(s.DirectHTTP, firstReq) }()
			go func() { second <- r4PreparedSend(s.DirectHTTP, secondReq) }()
			for _, wrote := range []chan struct{}{firstWrote, secondWrote} {
				select {
				case <-wrote:
				case <-time.After(r4PreparedWait):
					release()
					t.Fatalf("%s architecture-failure/shared-flight: a sync request was never written", role.Name)
				}
			}
			testwait.Span(t, r4PreparedJoinMargin, "both callers join the held flight inside the Dispatch process, which no state the test reads and no synctest bubble reaches, and the one later effect that shows a join, the tree reads, comes only once the flight is released, which this span holds off")
			release()
			named := map[string]bool{}
			recipientAnswers := 0
			for _, sent := range []struct {
				name   string
				answer chan r4PreparedSent
			}{{"sync-a", first}, {"sync-b", second}} {
				got := <-sent.answer
				if got.err != nil {
					t.Fatalf("%s architecture-failure/shared-flight %s: %v", role.Name, sent.name, got.err)
				}
				r4PreparedObserveAnswer(obs, sent.name, http.MethodPost, got.answer, got.win)
				syncPath, syncPattern := r4PreparedArchSyncRoute("")
				r4PreparedObserveSent(obs, sent.name, s, identifierBuiltRequest{Method: http.MethodPost, Path: syncPath, Credential: credPersonalPerson}, syncPattern)
				recipients, ok := r4PreparedDecodeMember(got.answer.body, "write_recipients").(map[string]any)
				if ok {
					recipientAnswers++
				}
				ids, _ := recipients["event_ids"].([]any)
				for _, id := range ids {
					named[fmt.Sprint(id)] = true
				}
			}
			r4ObserveWindow(obs, "sync-a", window.end(t))
			joined = gh.treeReads(r4PreparedArchFailRepoA) == 1
			t.Logf("%s architecture-failure/shared-flight: tree reads=%d joined=%t", role.Name, gh.treeReads(r4PreparedArchFailRepoA), joined)
			var appended []string
			rows, err := s.Pool.Query(context.Background(), `select id::text from events where id > $1 and type = 'architecture.sync_failed'`, lastEvent)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				appended = append(appended, id)
			}
			rows.Close()
			if joined && (len(appended) != 1 || recipientAnswers > 0 && (recipientAnswers != 2 || len(named) != 1 || !named[appended[0]])) {
				t.Errorf("%s architecture-failure/shared-flight: %d answers with write_recipients named %d event ids for %d appended sync_failed events",
					role.Name, recipientAnswers, len(named), len(appended))
			}
		case "leased-loop":
			r4PreparedObserveArchLog(obs, s)
			s.forgetServedPeriod(t, r4PreparedCauseLease[githubreads.ArchitectureImport])
			window := beginR4Window(t, s.Pool, role.Name+" leased import")
			s.restartForPass(t, r4PreparedCauseLease[githubreads.ArchitectureImport], map[string]string{"DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "1"})
			r4PreparedPoll(t, role.Name+" leased import's failed attempt and its line", r4PreparedWait, func() (string, bool) {
				_, _, cause, found := r4PreparedReadCause(t, s, "architecture_import")
				logged := r4PreparedLogCount(s, `msg="dispatch architecture: sync failed"`)
				return fmt.Sprintf("found=%t cause=%s lines=%d", found, r4PreparedShape(cause), logged), found && cause != "" && logged > 0
			})
			s.takeLeaseBack(t, r4PreparedCauseLease[githubreads.ArchitectureImport])
			delta := window.end(t)
			r4PreparedLogCausePass(t, s, githubreads.ArchitectureImport, name, "repo="+r4PreparedArchFailRepoA, delta.Window)
			r4ObserveWindow(obs, "leased-import", delta)
			at, succeeded, cause, _ := r4PreparedReadCause(t, s, "architecture_import")
			r4PreparedObserveRow(obs, "github_read_attempts", "read=architecture_import", map[string]any{
				"at": at.UTC().Format(time.RFC3339Nano), "succeeded": succeeded, "cause": cause,
			})
		default:
			r4PreparedSendArchSync(t, obs, "sync", s, "", "", "")
		}
		for answerName, answer := range obs.Answers {
			if !strings.HasPrefix(answerName, "window:") && answer.Status != http.StatusOK {
				t.Errorf("%s architecture-failure/%s %s: status=%d", role.Name, name, answerName, answer.Status)
			}
		}
		s.quiesce(t, role.Name+" after the failing sync")
		r4PreparedObserveArchFailure(t, obs, s, lastEvent)
		r4PreparedObserveArchLog(obs, s)
		interestReads := r4PreparedListenerCalls(s, "/v1/interests/") - interestsBefore
		published := r4PreparedObservePublished(t, obs, "published", s, streamHead, ".architecture.", "")
		appended := 0
		for _, row := range obs.Tables["events"] {
			if strings.HasPrefix(fmt.Sprint(row.Columns["type"]), "architecture.") {
				appended++
			}
		}
		if published != appended {
			t.Errorf("%s architecture-failure/%s: the outbox published %d architecture envelopes for %d appended architecture events", role.Name, name, published, appended)
		}
		var lastError string
		for _, row := range obs.Tables["architecture_sources"] {
			if row.Columns["repo"] == r4PreparedArchFailRepoA {
				lastError, _ = row.Columns["last_error"].(string)
			}
		}
		if lastError == "" {
			t.Errorf("%s architecture-failure/%s: source A recorded no last_error", role.Name, name)
		}
		r4PreparedEvidence(t, []string{"D21", "D38"}, fmt.Sprintf("role=%s case=%s events=%d published=%d interest_reads=%d", role.Name, name,
			len(obs.Tables["events"]), published, interestReads), r4PreparedShape(lastError))
		r4PreparedObserveSources(t, obs, s)
		return obs, lastError, joined
	}
	run := func(role r4PreparedRole) (*r4Observation, string) {
		for attempt := 1; ; attempt++ {
			obs, lastError, joined := runOnce(role)
			if joined {
				return obs, lastError
			}
			if attempt == r4PreparedJoinAttempts {
				t.Errorf("%s architecture-failure/shared-flight: no attempt of %d joined the two callers in one flight", role.Name, attempt)
				return obs, lastError
			}
		}
	}

	var wObs, bObs *r4Observation
	var wLastError, bLastError string
	if roles.Warning != nil {
		wObs, wLastError = run(*roles.Warning)
	}
	if roles.Base != nil {
		bObs, bLastError = run(*roles.Base)
	}
	hObs, hLastError := run(roles.Head)

	switch name {
	case "line-cap":
		if !strings.Contains(hLastError, "… and ") || !strings.HasSuffix(hLastError, " more problems") {
			t.Errorf("architecture-failure/line-cap: the text did not reach capFailureMessage's whole-line cut (%s)", r4PreparedShape(hLastError))
		}
	case "rune-cap":
		if !strings.Contains(hLastError, "… (truncated) and ") || !strings.HasSuffix(hLastError, " more problems") || !utf8.ValidString(hLastError) {
			t.Errorf("architecture-failure/rune-cap: the text did not reach capFailureMessage's rune-boundary cut (%s)", r4PreparedShape(hLastError))
		}
	case "shown-cut":
		if bObs != nil && !strings.Contains(bLastError, "\r… (") {
			t.Fatalf("architecture-failure/shown-cut: the fixture's CRLF does not straddle ShownBody's cut on B (%s)", r4PreparedShape(bLastError))
		}
	}
	if bObs == nil && r4PreparedHoldsLoneCR(hLastError) {
		t.Errorf("architecture-failure/%s: P last_error holds a raw lone CR", name)
	}

	left, leftLastError := bObs, bLastError
	if left == nil {
		left, leftLastError = wObs, wLastError
	}
	baseline := left
	if expectsRaw {
		r4RequireRaw(t, "architecture-failure/"+name+": source A's last_error", "P12-last-error", bLastError, hLastError)
	} else if r4PreparedArchFailSuppressed(name) {
		if prior := *r4PreparedArchFailPrior(name, raw); hLastError != prior {
			t.Errorf("architecture-failure/%s: %s stored %s where the case seeded the prior %s, so the case does not meet the suppression it compares",
				name, roles.Head.Name, r4PreparedShape(hLastError), r4PreparedShape(prior))
		} else {
			baseline = r4PreparedArchFailView(t, left)
		}
	}
	bToH := r4ComparisonConfig{Permitted: r4PreparedPermitCopies("P12-last-error", baseline, leftLastError)}
	if r4PreparedArchFailPrior(name, raw) != nil {
		bToH.Permitted = r4PreparedWithoutStoredImages(bToH.Permitted, "architecture_sources")
	}
	r4PermitStoredAnswerBytes(&bToH, *baseline, *hObs, "P12-last-error", "items[0].last_error", leftLastError)
	if name == "leased-loop" {
		if cause, _ := baseline.Tables["github_read_attempts"][0].Columns["cause"].(string); cause != leftLastError {
			bToH.Permitted = append(bToH.Permitted, r4PreparedPermitCopies("P09-cause", baseline, cause)...)
		}
	}
	r4AddEffectCopies(t, &bToH, *baseline, *hObs, r4PermitSources(bToH.Permitted), r4EventPayloadError)
	if bObs == nil {
		wToH := r4PreparedArchFailListCase(name, hObs, r4PreparedArchFailEvents(name, raw, true))
		if name == "plural-preferred" {
			_, wErr := decodeStrictJSON(baseline.Answers["sync"].Body)
			hValue := r4PreparedDecodeMember(hObs.Answers["sync"].Body, "value")
			if wErr != nil || hValue == nil {
				t.Fatalf("architecture-failure/plural-preferred: W array or %s value undecodable (err=%v)", hObs.Role, wErr)
			}
			if err := r4PreparedBindProjectedAnswer(&wToH, baseline, hObs, "sync", "$.value", hValue); err != nil {
				t.Errorf("architecture-failure/plural-preferred: W-to-%s source values do not pair: %v", hObs.Role, err)
			}
		}
		r4PreparedCompare(t, "architecture-failure/"+name, baseline, nil, nil, hObs, wToH, bToH)
		return
	}
	var wToB r4ComparisonConfig
	var wBase *r4Observation
	if wObs != nil {
		wToB, wBase = r4PreparedArchFailListCase(name, bObs, r4PreparedArchFailEvents(name, raw, false)), bObs
		if name == "plural-preferred" {
			_, wErr := decodeStrictJSON(wObs.Answers["sync"].Body)
			bValue := r4PreparedDecodeMember(bObs.Answers["sync"].Body, "value")
			if wErr != nil || bValue == nil {
				t.Fatalf("architecture-failure/plural-preferred: W array or B value undecodable (err=%v)", wErr)
			}
			if err := r4PreparedBindProjectedAnswer(&wToB, wObs, bObs, "sync", "$.value", bValue); err != nil {
				t.Errorf("architecture-failure/plural-preferred: W-to-B source values do not pair: %v", err)
			}
		}
	}
	r4PreparedCompareFor(t, h, "architecture-failure/"+name, wObs, wBase, baseline, hObs, wToB, bToH)
}

func r4PreparedArchFailListCase(name string, base *r4Observation, events map[string]int) r4ComparisonConfig {
	replayed := expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{}}
	for _, row := range base.Tables["events"] {
		if row.Columns["type"] != "architecture.sync_failed" {
			continue
		}
		id, _ := row.Columns["id"].(json.Number).Int64()
		replayed.EventIDs = append(replayed.EventIDs, id)
	}
	recipients := map[string]expectedWriteRecipients{}
	predicted := map[string]identifierWToBPrediction{}
	var replays []string
	for answer := range base.Answers {
		n, counted := events[answer]
		switch {
		case strings.HasPrefix(answer, "replay|"):
			replays = append(replays, answer)
			recipients[answer] = replayed
		case name == "shared-flight" && answer == "sync-b":
			recipients[answer] = r4PreparedArchFailFlightEvents(base.Answers["sync-a"].RequestEffects)
		case counted:
			predicted[answer] = wtobPredictNoEvent()
			if n > 0 {
				predicted[answer] = wtobPredictEvents(slices.Repeat([]identifierWToBPredictedEvent{wtobPredictedEventOf("architecture.sync_failed")}, n)...)
			}
		}
	}
	cfg := r4WithWToB(r4ComparisonConfig{}, func(c *identifierWToBObservationCase) {
		c.Fixture.Project = r4PreparedArchFailProject
		c.Fixture.AnswerRecipients = recipients
		c.Fixture.Predicted = predicted
		if name == "shared-flight" {
			c.Requests = r4SetRequest(c.Requests, "sync-a", identifierWToBRequest{WindowAnswers: 2})
		}
	})
	for _, answer := range replays {
		cfg = r4WToBReplay(cfg, answer, wtobReplayBCreated, wtobReplayBCreated)
	}
	return cfg
}

func r4PreparedArchFailEvents(name, raw string, head bool) map[string]int {
	text := raw
	if head {
		text = r4PreparedLineFeeds(raw)
	}
	a := 1
	if prior := r4PreparedArchFailPrior(name, raw); prior != nil && *prior == text {
		a = 0
	}
	switch name {
	case "repeat":
		return map[string]int{"first": 1, "sync": 0}
	case "other-source-event":
		return map[string]int{"sync": a + 1}
	case "shared-flight":
		return map[string]int{"sync-a": a}
	case "leased-loop":
		return nil
	}
	return map[string]int{"sync": a}
}

func r4PreparedArchFailFlightEvents(delta *identifierRequestEffectDelta) expectedWriteRecipients {
	want := expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{}}
	if delta == nil {
		return want
	}
	for _, row := range delta.Tables["events"] {
		after, _ := row.Columns["after"].(map[string]any)
		if after["type"] != "architecture.sync_failed" {
			continue
		}
		if id, err := after["id"].(json.Number).Int64(); err == nil {
			want.EventIDs = append(want.EventIDs, id)
		}
	}
	slices.Sort(want.EventIDs)
	return want
}

func r4PreparedReadCause(t *testing.T, s *r4PreparedStack, read string) (at time.Time, succeeded bool, cause string, found bool) {
	t.Helper()
	err := s.Pool.QueryRow(context.Background(), `select at, succeeded, coalesce(cause, '') from github_read_attempts where read = $1`, read).Scan(&at, &succeeded, &cause)
	return at, succeeded, cause, err == nil
}

func TestPreparedArchFailViewMovesEventSources(t *testing.T) {
	t.Parallel()
	start := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	type appended struct {
		id   int64
		repo string
	}
	number := func(value int64) json.Number { return json.Number(strconv.FormatInt(value, 10)) }
	observe := func(role string, events []appended, named []int64) *r4Observation {
		obs := r4PreparedNewObservation(role)
		obs.Window = identifierTimeWindow{Start: start, End: start.Add(time.Hour)}
		catalog := r4PreparedSourceCatalog{}
		for index, event := range events {
			columns := map[string]any{"id": number(event.id), "type": "architecture.sync_failed", "project_key": r4PreparedArchFailProject,
				"seq": number(int64(index + 1)), "payload": map[string]any{"repo": event.repo, "branch": "main", "error": "the failure"}}
			r4PreparedObserveRow(obs, "events", "id="+number(event.id).String(), columns)
			catalog["events"] = append(catalog["events"], columns)
		}
		ids := []any{}
		for _, id := range named {
			ids = append(ids, number(id))
		}
		body, err := json.Marshal(map[string]any{"write_recipients": map[string]any{"known": true, "items": []any{}, "event_ids": ids}})
		if err != nil {
			t.Fatal(err)
		}
		obs.Answers["sync"] = identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: body, Window: identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(2 * time.Minute)}}
		decoded, err := decodeStrictJSON(body)
		if err != nil {
			t.Fatal(err)
		}
		catalog.observe(obs, "answer:sync:$", "", decoded, r4PreparedResource{})
		for _, row := range obs.Tables["events"] {
			catalog.observe(obs, "table:events["+row.Key+"]", "", row.Columns, r4PreparedResource{Table: "events", Row: catalog.find("events", map[string]any{"id": row.Columns["id"]})})
		}
		t.Cleanup(func() { r4PreparedSourceFacts.Delete(r4PreparedSourceKey{obs.Role, obs.Window.Start}) })
		return obs
	}
	compare := func(left, right *r4Observation) identifierComparisonResult {
		var cfg r4ComparisonConfig
		if err := r4PreparedBindObservations(&cfg, left, right); err != nil {
			return identifierComparisonResult{Differences: []string{err.Error()}}
		}
		return compareR4BToH(*left, *right, cfg)
	}
	b := observe("B arch view", []appended{{1, r4PreparedArchFailRepoA}, {2, r4PreparedArchFailRepoB}}, []int64{1, 2})
	h := observe("H arch view", []appended{{1, r4PreparedArchFailRepoB}}, []int64{1})
	view := r4PreparedArchFailView(t, b)
	if result := compare(view, h); !result.Equal {
		t.Fatalf("B's view without source A's event did not compare with H's: %v", result.Differences)
	}
	t.Run("view-reading-b-sources-unmoved", func(t *testing.T) {
		unmoved := *view
		unmoved.Role = b.Role
		if compare(&unmoved, h).Equal {
			t.Fatal("a kept event id bound to the source of the dropped event compared equal")
		}
	})
	for name, other := range map[string]*r4Observation{
		"without-the-view":        b,
		"h-event-of-source-a":     observe("H arch view source A", []appended{{1, r4PreparedArchFailRepoA}}, []int64{1}),
		"h-names-no-event":        observe("H arch view no event", []appended{{1, r4PreparedArchFailRepoB}}, []int64{9}),
		"h-names-no-event-at-all": observe("H arch view none named", []appended{{1, r4PreparedArchFailRepoB}}, nil),
	} {
		t.Run(name, func(t *testing.T) {
			left, right := view, other
			if name == "without-the-view" {
				left, right = other, h
			}
			if compare(left, right).Equal {
				t.Fatal("an observation whose events do not pair compared equal")
			}
		})
	}
}

func TestPreparedArchFailEffectsViewLeavesOutTheDroppedEvent(t *testing.T) {
	t.Parallel()
	number := func(value int64) json.Number { return json.Number(strconv.FormatInt(value, 10)) }
	const subject = "notifications.dispatch.project." + r4PreparedArchFailProject + ".architecture.sync_failed"
	type event struct {
		id, seq, sequence int64
		repo              string
	}
	notification := func(e event) map[string]any {
		text := fmt.Sprintf(`{"id":%d,"issue_key":null,"artifact_id":null,"project":%q,"seq":%d,"type":"architecture.sync_failed","payload":{"repo":%q}}`,
			e.id, r4PreparedArchFailProject, e.seq, e.repo)
		envelope, err := json.Marshal(map[string]any{"source_event_id": strconv.FormatInt(e.id, 10), "payload": text})
		if err != nil {
			t.Fatal(err)
		}
		return map[string]any{"stream": "S", "sequence": number(e.sequence), "subject": subject, "data": identifierEffectPayload(envelope)}
	}
	read := map[string]any{"method": http.MethodGet, "path": "/v1/interests/" + subject, "status": http.StatusOK}
	projects := func(before, after map[string]any) r4TableRow {
		return r4TableRow{Key: "key=" + r4PreparedArchFailProject, Columns: map[string]any{"operation": "changed", "before": before, "after": after}}
	}
	project := func(lastSeq int64, extra ...any) map[string]any {
		image := map[string]any{"key": r4PreparedArchFailProject, "last_seq": number(lastSeq)}
		for index := 0; index+1 < len(extra); index += 2 {
			image[extra[index].(string)] = extra[index+1]
		}
		return image
	}
	window := func(projectRow r4TableRow, events ...event) *identifierRequestEffectDelta {
		d := &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"projects": {projectRow}},
			Probes: map[string]int64{"listener_requests": int64(len(events)), "nats_stream_head": int64(len(events))},
			Calls:  map[string][]map[string]any{"nats": {}, "listener": {}},
		}
		for _, e := range events {
			d.Tables["events"] = append(d.Tables["events"], r4TableRow{Key: "id=" + strconv.FormatInt(e.id, 10), Columns: map[string]any{
				"operation": "added", "after": map[string]any{"id": number(e.id), "seq": number(e.seq), "payload": map[string]any{"repo": e.repo}},
			}})
			d.Calls["nats"] = append(d.Calls["nats"], notification(e))
			d.Calls["listener"] = append(d.Calls["listener"], read)
		}
		return d
	}
	sourceA := event{id: 7, seq: 4, sequence: 11, repo: r4PreparedArchFailRepoA}
	dropped := map[string]bool{"7": true}

	t.Run("the-dropped-event-alone", func(t *testing.T) {
		view := r4PreparedArchFailEffectsView(t, window(projects(project(3), project(4)), sourceA), dropped, []int64{4})
		if _, held := view.Tables["events"]; held {
			t.Error("the dropped event's row stayed")
		}
		if _, held := view.Tables["projects"]; held {
			t.Error("the project's row stayed though the dropped event's append was its only change")
		}
		if len(view.Calls["nats"]) != 0 || len(view.Calls["listener"]) != 0 || view.Probes["nats_stream_head"] != 0 || view.Probes["listener_requests"] != 0 {
			t.Errorf("the dropped event's notification or interests read stayed: nats=%d listener=%d probes=%v", len(view.Calls["nats"]), len(view.Calls["listener"]), view.Probes)
		}
	})

	t.Run("an-event-after-the-dropped-one", func(t *testing.T) {
		delta := window(projects(project(3), project(5)), sourceA, event{id: 8, seq: 5, sequence: 12, repo: r4PreparedArchFailRepoB})
		view := r4PreparedArchFailEffectsView(t, delta, dropped, []int64{4})
		if rows := view.Tables["events"]; len(rows) != 1 || rows[0].Key != "id=8" || rows[0].Columns["after"].(map[string]any)["seq"] != number(4) {
			t.Errorf("the later event's row is not kept at the seq it has without the dropped one: %v", rows)
		}
		if rows := view.Tables["projects"]; len(rows) != 1 || !jsonEqualExact(rows[0].Columns["after"], project(4)) {
			t.Errorf("the project's row is not kept at the last_seq it has without the dropped event: %v", rows)
		}
		calls := view.Calls["nats"]
		if len(calls) != 1 || calls[0]["sequence"] != number(11) {
			t.Fatalf("the later notification is not kept at the stream position it has without the dropped one: %v", calls)
		}
		data := calls[0]["data"].(map[string]any)
		text, _ := data["json"].(map[string]any)["payload"].(string)
		if data["json"].(map[string]any)["source_event_id"] != "8" || !strings.Contains(text, `"seq":4,`) ||
			!strings.Contains(string(data["raw"].(identifierRawJSONBytes)), `\"seq\":4,`) {
			t.Errorf("the later notification does not carry its event's seq without the dropped one in its text and bytes: %s", text)
		}
		if len(view.Calls["listener"]) != 1 || view.Probes["nats_stream_head"] != 1 || view.Probes["listener_requests"] != 1 {
			t.Errorf("the window does not keep one notification and one interests read: listener=%d probes=%v", len(view.Calls["listener"]), view.Probes)
		}
		if len(delta.Calls["nats"]) != 2 || delta.Calls["nats"][1]["sequence"] != number(12) || len(delta.Tables["events"]) != 2 {
			t.Error("the view changed B's own delta")
		}
	})

	t.Run("a-project-row-changed-otherwise-stays", func(t *testing.T) {
		view := r4PreparedArchFailEffectsView(t, window(projects(project(3, "name", "old"), project(4, "name", "new")), sourceA), dropped, []int64{4})
		if len(view.Tables["projects"]) != 1 {
			t.Error("a project row the window changed beyond the dropped event's append left the delta")
		}
	})

	t.Run("an-event-the-case-did-not-drop-stays", func(t *testing.T) {
		view := r4PreparedArchFailEffectsView(t, window(projects(project(3), project(4)), sourceA), map[string]bool{"9": true}, []int64{9})
		if len(view.Tables["events"]) != 1 || len(view.Tables["projects"]) != 1 || len(view.Calls["nats"]) != 1 || len(view.Calls["listener"]) != 1 {
			t.Errorf("a window without the dropped event lost rows or calls: %v %v", view.Tables, view.Calls)
		}
	})
}
