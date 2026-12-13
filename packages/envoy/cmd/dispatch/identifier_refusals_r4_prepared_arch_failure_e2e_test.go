//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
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

	run := func(role r4PreparedRole) (*r4Observation, string) {
		obs := r4PreparedNewObservation(role.Name)
		opts := r4PreparedStackOptions{GitHubURL: gh.server.URL, Label: "archfail-" + name}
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
			// Whether the second caller joins the first's flight or starts its own after it is a
			// race no hook outside the process can fix, and each answer's event_ids depend on it,
			// so the answers stay out of the comparison. Either way exactly one sync_failed event
			// is appended, and the two answers together name it and no other.
			second := r4PreparedNewObservation(role.Name)
			done := make(chan struct{})
			go func() {
				defer close(done)
				r4PreparedSendArchSync(t, second, "sync-b", s, "", "", "")
			}()
			first := r4PreparedNewObservation(role.Name)
			r4PreparedSendArchSync(t, first, "sync-a", s, "", "", "")
			<-done
			named := map[string]bool{}
			for _, answer := range []identifierObservedAnswer{first.Answers["sync-a"], second.Answers["sync-b"]} {
				if answer.Status != http.StatusOK {
					t.Errorf("%s architecture-failure/shared-flight: status=%d", role.Name, answer.Status)
				}
				recipients, _ := r4PreparedDecodeMember(answer.Body, "write_recipients").(map[string]any)
				ids, _ := recipients["event_ids"].([]any)
				for _, id := range ids {
					named[fmt.Sprint(id)] = true
				}
			}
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
			if len(appended) != 1 || len(named) != 1 || !named[appended[0]] {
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
		return obs, lastError
	}

	var wObs, bObs *r4Observation
	var bLastError string
	if roles.Warning != nil && name == "null" {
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
		wToB.AnswerConfigs = map[string]identifierComparisonConfig{}
		var eventIDs []int64
		for _, row := range bObs.Tables["events"] {
			id, _ := row.Columns["id"].(json.Number).Int64()
			eventIDs = append(eventIDs, id)
		}
		// The project event reaches no session: compatibility list v1's known-event, no-recipient
		// pattern, with the event B's own events table holds.
		wToB.AnswerConfigs["sync"] = identifierComparisonConfig{CompatRules: []identifierCompatibilityRule{{
			ID: "WB-1", Version: wToBCompatibilityListV1Version,
			ExpectWriteRecipients: &expectedWriteRecipients{Known: true, Items: []expectedRecipientItem{}, EventIDs: slices.Clip(eventIDs)},
		}}}
	}
	r4PreparedCompare(t, "architecture-failure/"+name, wObs, nil, baseline, hObs, wToB, bToH)
}

// r4PreparedReadCause is read's newest recorded attempt, found false where the record holds none.
func r4PreparedReadCause(t *testing.T, s *r4PreparedStack, read string) (at time.Time, succeeded bool, cause string, found bool) {
	t.Helper()
	err := s.Pool.QueryRow(context.Background(), `select at, succeeded, coalesce(cause, '') from github_read_attempts where read = $1`, read).Scan(&at, &succeeded, &cause)
	return at, succeeded, cause, err == nil
}
