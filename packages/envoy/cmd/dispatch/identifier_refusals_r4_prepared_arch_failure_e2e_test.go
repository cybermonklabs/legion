//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func init() {
	for _, name := range []string{
		"null", "repeat", "legacy-raw", "cr-lf-equivalent", "different", "crlf-lf",
		"single-source-object", "plural-preferred", "v2-page", "bare-array", "keyed", "shared-flight", "other-source-event",
		"leased-loop", "line-cap", "shown-cut", "ordinary", "lf", "mixed", "literal",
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

// r4PreparedJoinMargin is how long shared-flight holds the flight past both callers' written
// requests, and r4PreparedJoinAttempts how many fresh stacks it tries before it reports that no
// attempt joined.
const (
	r4PreparedJoinMargin   = 2 * time.Second
	r4PreparedJoinAttempts = 5
)

// r4PreparedArchSyncRequest is the v1 single-source sync of source A as s.call sends it, built on
// the test's goroutine so another goroutine only sends it; wrote is closed once it is written.
func r4PreparedArchSyncRequest(t *testing.T, s *r4PreparedStack, wrote chan struct{}) *http.Request {
	t.Helper()
	path := "/api/v1/projects/" + r4PreparedArchFailProject + "/architecture-sources/acme/arch-a/sync"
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

// r4PreparedArchFailRepo is the failing source repository a case reads. Most cases fail its tree
// read with errBody; line-cap instead lists notes whose names notes.Parse refuses, one line each,
// so the failure's text is over capFailureMessage's 4 KiB and is cut to whole lines.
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
		// githubapp.ShownBody keeps 512 runes of an answer's body: the CRLF straddles that cut, so
		// the error's text ends its kept body in a CR the cut made lone.
		repo.treeErrBody = strings.Repeat("s", 511) + "\r\n" + strings.Repeat("t", 64)
	case "line-cap":
		repo.treeErrCode = 0
		repo.files = map[string][]byte{"bad\rname.md": []byte("---\ntitle: x\n---\n")}
		for index := range 120 {
			repo.files[fmt.Sprintf("bad_name_%03d.md", index)] = []byte("---\ntitle: x\n---\n")
		}
	default:
		repo.treeErrBody = "R4AFERR1\rR4AFERR2"
	}
	return repo
}

// r4PreparedArchFailPrior is the last_error a case seeds on source A, from raw: B's own failure
// text for the same answer, which the cases that seed a prior derived from it read first.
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

// r4PreparedArchFailSuppressed names the cases where B appends a sync_failed event for source A
// that H does not: H judges a change on the LF view of the prior (spec v9 P12), and these priors
// differ from B's new text only where that view writes a lone CR as LF.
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
	path := "/api/v1/projects/" + r4PreparedArchFailProject + "/architecture-sources/acme/arch-a/sync"
	switch shape {
	case "plural":
		path = "/api/v1/projects/" + r4PreparedArchFailProject + "/architecture-sources/sync"
	case "page":
		path = "/api/v2/projects/" + r4PreparedArchFailProject + "/architecture-syncs"
	}
	win := identifierTimeWindow{Start: time.Now()}
	ans := s.call(t, credPersonalPerson, http.MethodPost, path, "", header)
	win.End = time.Now()
	r4PreparedObserveAnswer(obs, answer, http.MethodPost, ans, win)
	return ans
}

// r4PreparedObserveArchFailure adds to obs what the failure left: both sources' rows, every event
// appended after lastEvent, the source reads the API answers, and where the leased loop ran its
// attempt's record.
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
	for _, read := range []string{
		"/api/v1/projects/" + r4PreparedArchFailProject + "/architecture-sources",
		"/api/v2/projects/" + r4PreparedArchFailProject + "/architecture-sources",
	} {
		win := identifierTimeWindow{Start: time.Now()}
		ans := s.call(t, credPersonalPerson, http.MethodGet, read, "", nil)
		win.End = time.Now()
		if ans.status != http.StatusOK {
			t.Errorf("%s GET %s status=%d code=%s", s.Role, read, ans.status, ans.code())
		}
		r4PreparedObserveAnswer(obs, "read "+read, http.MethodGet, ans, win)
	}
}

// r4PreparedArchFailView is B's observation as H's contract expects it where H appends no event
// for source A: the event B appended for it and its id in every answer's write_recipients are
// left out, and nothing else changes. It is a comparison-only view; B's stored rows are not
// touched.
func r4PreparedArchFailView(t *testing.T, base *r4Observation) *r4Observation {
	t.Helper()
	view := *base
	view.Tables = map[string][]r4TableRow{}
	dropped := map[string]bool{}
	for table, rows := range base.Tables {
		for _, row := range rows {
			if table == "events" && row.Columns["type"] == "architecture.sync_failed" {
				if payload, _ := row.Columns["payload"].(map[string]any); payload["repo"] == r4PreparedArchFailRepoA {
					dropped[fmt.Sprint(row.Columns["id"])] = true
					continue
				}
			}
			view.Tables[table] = append(view.Tables[table], row)
		}
	}
	if len(dropped) != 1 {
		t.Fatalf("B appended %d sync_failed events for source A, want 1", len(dropped))
	}
	view.Answers = map[string]identifierObservedAnswer{}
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
		for _, id := range ids {
			if !dropped[fmt.Sprint(id)] {
				kept = append(kept, id)
			}
		}
		recipients["event_ids"] = kept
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
	return &view
}

func r4PreparedArchFailure(t *testing.T, h *identifierRefusalsHarness, name string) {
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewArchGitHub(t)
	gh.setRepo(r4PreparedArchFailRepoA, r4PreparedArchFailRepo(name))
	gh.setRepo(r4PreparedArchFailRepoB, &r4PreparedArchRepo{commit: idRefGitHubCommit, treeErrCode: http.StatusInternalServerError, treeErrBody: "R4AFOTHER-CLEAN"})

	// A prior derived from the failure's own text is B's text for the same answer, read on a
	// process of its own first.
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
		// A listener answers the interests read that names the sync event's audience; without one
		// write_recipients reads unknown (api/write_recipients.go, writeRecipients).
		opts := r4PreparedStackOptions{GitHubURL: gh.server.URL, Label: "archfail-" + name, Listener: true}
		if name == "leased-loop" {
			opts.Env = map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START": "1"}
		}
		s := r4PreparedStart(t, h, role, opts)
		defer s.stop(t)
		r4PreparedSeedArchSource(t, s, r4PreparedArchFailProject, r4PreparedArchFailRepoA, r4PreparedArchFailPrior(name, raw))
		if name == "other-source-event" {
			r4PreparedSeedArchSource(t, s, r4PreparedArchFailProject, r4PreparedArchFailRepoB, nil)
		}
		if name == "repeat" {
			r4PreparedSendArchSync(t, obs, "first", s, "", "", "")
		}
		s.quiesce(t, role.Name+" before the failing sync")
		var lastEvent int64
		if err := s.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&lastEvent); err != nil {
			t.Fatal(err)
		}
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
			// Both callers ask while the flight is held at its token read, before it stamps its
			// head lookup, so a caller that asked by the release takes the flight's answer. The
			// stand-in's tree reads tell whether both did: one read is one flight.
			gh.resetTreeReads()
			release := gh.holdTokens()
			firstWrote, secondWrote := make(chan struct{}), make(chan struct{})
			firstReq := r4PreparedArchSyncRequest(t, s, firstWrote)
			secondReq := r4PreparedArchSyncRequest(t, s, secondWrote)
			first, second := make(chan r4PreparedSent, 1), make(chan r4PreparedSent, 1)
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
			// Each caller stamps its call and joins inside the process with nothing the test can
			// see (importer.go syncAfter, between calledAt and DoChan); this margin past both
			// written requests is the time they get to reach it, and the tree reads below say
			// afterwards whether they did.
			time.Sleep(r4PreparedJoinMargin)
			release()
			named := map[string]bool{}
			for _, sent := range []struct {
				name   string
				answer chan r4PreparedSent
			}{{"sync-a", first}, {"sync-b", second}} {
				got := <-sent.answer
				if got.err != nil {
					t.Fatalf("%s architecture-failure/shared-flight %s: %v", role.Name, sent.name, got.err)
				}
				r4PreparedObserveAnswer(obs, sent.name, http.MethodPost, got.answer, got.win)
				recipients, _ := r4PreparedDecodeMember(got.answer.body, "write_recipients").(map[string]any)
				ids, _ := recipients["event_ids"].([]any)
				for _, id := range ids {
					named[fmt.Sprint(id)] = true
				}
			}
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
			if joined && (len(appended) != 1 || len(named) != 1 || !named[appended[0]]) {
				t.Errorf("%s architecture-failure/shared-flight: the answers named %d event ids for %d appended sync_failed events", role.Name, len(named), len(appended))
			}
		case "leased-loop":
			if _, err := s.Pool.Exec(context.Background(), `delete from duty_passes where lease like 'architecture-import%'`); err != nil {
				t.Fatal(err)
			}
			s.restart(t, nil)
			r4PreparedPoll(t, role.Name+" leased import's failed attempt", r4PreparedWait, func() (string, bool) {
				_, _, cause, found := r4PreparedReadCause(t, s, "architecture_import")
				return fmt.Sprintf("found=%t cause=%s", found, r4PreparedShape(cause)), found && cause != ""
			})
			at, succeeded, cause, _ := r4PreparedReadCause(t, s, "architecture_import")
			r4PreparedObserveRow(obs, "github_read_attempts", "read=architecture_import", map[string]any{
				"at": at.UTC().Format(time.RFC3339Nano), "succeeded": succeeded, "cause": cause,
			})
			lines := s.Process.logLines("level=", `msg="dispatch architecture: sync failed"`)
			if len(lines) == 0 {
				t.Errorf("%s architecture-failure/leased-loop: the loop logged no failed sync", role.Name)
			} else {
				r4PreparedObserveLog(obs, "sync-failed", lines[len(lines)-1:])
			}
		default:
			r4PreparedSendArchSync(t, obs, "sync", s, "", "", "")
		}
		for answerName, answer := range obs.Answers {
			if answer.Status != http.StatusOK {
				t.Errorf("%s architecture-failure/%s %s: status=%d", role.Name, name, answerName, answer.Status)
			}
		}
		s.quiesce(t, role.Name+" after the failing sync")
		r4PreparedObserveArchFailure(t, obs, s, lastEvent)
		var lastError string
		for _, row := range obs.Tables["architecture_sources"] {
			if row.Columns["repo"] == r4PreparedArchFailRepoA {
				lastError, _ = row.Columns["last_error"].(string)
			}
		}
		if lastError == "" {
			t.Errorf("%s architecture-failure/%s: source A recorded no last_error", role.Name, name)
		}
		r4PreparedEvidence(t, []string{"D21", "D38"}, fmt.Sprintf("role=%s case=%s events=%d", role.Name, name, len(obs.Tables["events"])), r4PreparedShape(lastError))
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
	var bLastError string
	if roles.Warning != nil && r4PreparedArchFailWShapes[name] {
		wObs, _ = run(*roles.Warning)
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
	case "shown-cut":
		if bObs != nil && !strings.Contains(bLastError, "\r… (") {
			t.Fatalf("architecture-failure/shown-cut: the fixture's CRLF does not straddle ShownBody's cut on B (%s)", r4PreparedShape(bLastError))
		}
	}
	if bObs == nil {
		if r4PreparedHoldsLoneCR(hLastError) {
			t.Errorf("architecture-failure/%s: P last_error holds a raw lone CR", name)
		}
		return
	}

	baseline := bObs
	if r4PreparedArchFailSuppressed(name) {
		baseline = r4PreparedArchFailView(t, bObs)
	}
	bToH := r4ComparisonConfig{Permitted: r4PreparedPermitCopies("P12-last-error", baseline, bLastError)}
	if name == "leased-loop" {
		if cause, _ := baseline.Tables["github_read_attempts"][0].Columns["cause"].(string); cause != bLastError {
			bToH.Permitted = append(bToH.Permitted, r4PreparedPermitCopies("P09-cause", baseline, cause)...)
		}
	}
	var wToB r4ComparisonConfig
	if wObs != nil {
		wToB = r4PreparedArchFailWToB(name, bObs)
		if name == "plural-preferred" {
			// WB-3 compares W's bare array with B's value member, so the times each program stamped
			// pair at those locations, not at the two bodies' own paths.
			wBody, wErr := decodeStrictJSON(wObs.Answers["sync"].Body)
			bValue := r4PreparedDecodeMember(bObs.Answers["sync"].Body, "value")
			if wErr != nil || bValue == nil {
				t.Fatalf("architecture-failure/plural-preferred: W array or B value undecodable (err=%v)", wErr)
			}
			wToB.IDBinder = newIdentifierIDBinder()
			answerCfg := wToB.AnswerConfigs["sync"]
			answerCfg.IDPaths, answerCfg.TimestampPaths = map[string]string{}, map[string]identifierTimestampBinding{}
			if err := r4PreparedBindGenerated(wToB.IDBinder, "$", wBody, bValue, answerCfg.IDPaths, answerCfg.TimestampPaths); err != nil {
				t.Errorf("architecture-failure/plural-preferred: W-to-B generated values do not pair: %v", err)
			}
			wToB.AnswerConfigs["sync"] = answerCfg
		}
	}
	r4PreparedCompare(t, "architecture-failure/"+name, wObs, nil, baseline, hObs, wToB, bToH)
}

// r4PreparedArchFailWShapes are the cases W runs: one for each answer shape the failure's write
// takes. Cases that seed a prior derived from B's own text have none on W.
var r4PreparedArchFailWShapes = map[string]bool{
	"null": true, "single-source-object": true, "plural-preferred": true, "bare-array": true, "v2-page": true, "keyed": true,
}

// r4PreparedArchFailWToB is compatibility list v1 for the case's answers: the project event
// reaches no session, so B's recipients follow the known-event, no-recipient pattern with the
// events B's own events table holds. An object answer takes WB-1 and its kept replays WB-5, the
// unkeyed array WB-2 without the preference and WB-3 with it, and a keyed object's stored answer
// WB-1's storage clause.
func r4PreparedArchFailWToB(name string, base *r4Observation) r4ComparisonConfig {
	want := expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: []int64{}}
	for _, row := range base.Tables["events"] {
		id, _ := row.Columns["id"].(json.Number).Int64()
		want.EventIDs = append(want.EventIDs, id)
	}
	cfg := r4ComparisonConfig{AnswerConfigs: map[string]identifierComparisonConfig{}}
	rule := func(answer string, compat identifierCompatibilityRule) {
		answerCfg := cfg.AnswerConfigs[answer]
		answerCfg.CompatRules = append(answerCfg.CompatRules, compat)
		cfg.AnswerConfigs[answer] = answerCfg
	}
	switch name {
	case "plural-preferred":
		rule("sync", wb3UnkeyedPreferEnvelope(want))
	case "bare-array":
		rule("sync", wb2UnkeyedNoPreferVary())
	case "keyed":
		rule("sync", wb1FreshObjectWriteRecipients(want))
		for _, prefer := range []string{"", r4NativePreferRecip} {
			rule("replay|prefer="+prefer, wb5KeptObjectKeyReplay(want))
		}
		cfg.TableCompatRules = append(cfg.TableCompatRules,
			wb1StoredResponseTableRule(r4TableLocation("request_keys", "idempotency_key=r4p-arch-fail-key", "response"), "$", want))
	default:
		rule("sync", wb1FreshObjectWriteRecipients(want))
	}
	return cfg
}

// r4PreparedReadCause is read's newest recorded attempt, found false where the record holds none.
func r4PreparedReadCause(t *testing.T, s *r4PreparedStack, read string) (at time.Time, succeeded bool, cause string, found bool) {
	t.Helper()
	err := s.Pool.QueryRow(context.Background(), `select at, succeeded, coalesce(cause, '') from github_read_attempts where read = $1`, read).Scan(&at, &succeeded, &cause)
	return at, succeeded, cause, err == nil
}
