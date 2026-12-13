//go:build twobuild

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// This snapshot cannot embed ReferenceTarget: a new field must remain unknown to the old reader.
type preHistoryReferenceTarget struct {
	Ref          string          `json:"ref"`
	Kind         string          `json:"kind"`
	Name         string          `json:"name"`
	Gone         bool            `json:"gone"`
	Status       string          `json:"status,omitempty"`
	Ambiguous    bool            `json:"ambiguous,omitempty"`
	EditedAt     *time.Time      `json:"edited_at,omitempty"`
	DeletedAt    *time.Time      `json:"deleted_at,omitempty"`
	DeletedBy    *model.Actor    `json:"deleted_by,omitempty"`
	Author       *model.Actor    `json:"author,omitempty"`
	AskPart      string          `json:"ask_part,omitempty"`
	DocumentName string          `json:"document_name,omitempty"`
	TextTree     json.RawMessage `json:"text_tree,omitempty"`
	NameTree     json.RawMessage `json:"name_tree,omitempty"`
}

func readPreHistoryReferenceTargets(version string, body []byte) ([]preHistoryReferenceTarget, error) {
	reader := json.NewDecoder(bytes.NewReader(body))
	reader.DisallowUnknownFields()
	if version == "v1" {
		var answer struct {
			Targets []preHistoryReferenceTarget `json:"targets"`
		}
		err := reader.Decode(&answer)
		return answer.Targets, err
	}
	var answer struct {
		Items  []preHistoryReferenceTarget `json:"items"`
		Total  int                         `json:"total"`
		Limit  int                         `json:"limit"`
		Offset int                         `json:"offset"`
	}
	err := reader.Decode(&answer)
	return answer.Items, err
}

func readPreparedHistoryTargets(t *testing.T, process *dispatchProcess, version, reference, login, history, etag string) httpAnswer {
	t.Helper()
	header := asTreeReader(login)
	if history != "" {
		header.Set("Dispatch-Reference-History", history)
	}
	if etag != "" {
		header.Set("If-None-Match", etag)
	}
	return process.send(t, http.MethodGet, "/api/"+version+"/reference-targets?"+url.Values{"ref": {reference}}.Encode(), "", header)
}

func preparedHistoryTarget(t *testing.T, version string, answer httpAnswer) (displaymodel.ReferenceTarget, map[string]json.RawMessage) {
	t.Helper()
	if answer.status != http.StatusOK {
		t.Fatalf("%s reference targets: %s, want 200", version, answer)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(answer.body, &envelope); err != nil {
		t.Fatalf("decode %s reference targets: %v: %s", version, err, answer.body)
	}
	member := "targets"
	if version == "v2" {
		member = "items"
	}
	var targets []displaymodel.ReferenceTarget
	if err := json.Unmarshal(envelope[member], &targets); err != nil || len(targets) != 1 {
		t.Fatalf("decode %s: %v, want one target: %s", member, err, answer.body)
	}
	var fields []map[string]json.RawMessage
	if err := json.Unmarshal(envelope[member], &fields); err != nil {
		t.Fatal(err)
	}
	return targets[0], fields[0]
}

func requirePreparedHistoryTarget(t *testing.T, version string, answer httpAnswer, reference, lastHeld string) {
	t.Helper()
	target, fields := preparedHistoryTarget(t, version, answer)
	want := displaymodel.ReferenceTarget{Ref: reference, Kind: "block", Gone: true, LastHeld: lastHeld}
	if !reflect.DeepEqual(target, want) {
		t.Fatalf("%s target = %#v, want %#v", version, target, want)
	}
	wantFields := []string{"ref", "kind", "name", "gone"}
	if lastHeld != "" {
		wantFields = append(wantFields, "last_held")
	}
	if len(fields) != len(wantFields) {
		t.Fatalf("%s target discloses extra fields or omits required fields: %s", version, answer.body)
	}
	for _, field := range wantFields {
		if _, present := fields[field]; !present {
			t.Fatalf("%s target omits %s: %s", version, field, answer.body)
		}
	}
}

func requirePreparedHistoryVary(t *testing.T, answer httpAnswer, history bool) {
	t.Helper()
	want := []string{"Dispatch-Reference-History"}
	if history {
		want = append(want, "Cookie", "Authorization")
	}
	for _, field := range want {
		found := false
		for _, line := range answer.header.Values("Vary") {
			for _, named := range strings.Split(line, ",") {
				found = found || strings.EqualFold(strings.TrimSpace(named), field)
			}
		}
		if !found {
			t.Errorf("%d Vary = %q, want %s", answer.status, answer.header.Values("Vary"), field)
		}
	}
}

const firstHistoryBlock = ":::callout{#held_block kind=\"note\" title=\"\"}\nEarlier document history words.\n:::"
const latestHistoryBlock = ":::callout{#held_block kind=\"note\" title=\"\"}\nLatest document history words.\n:::"

type preparedHistoryDocument struct {
	reference            string
	first, held, removed int
	before               map[string]httpAnswer
}

func prepareTwoBuildHistoryDocument(t *testing.T, builds *twoBuilds, writer *dispatchProcess, project string) preparedHistoryDocument {
	t.Helper()
	current := builds.current()
	key, artifactID := createDocument(t, writer, project, "Document history from "+builds.buildName(writer), "A public tail.\n")
	waitForSettled(t, builds, artifactID)
	awaitReferencesSettled(t, builds, artifactID)
	document := preparedHistoryDocument{
		reference: "dispatch://" + key + "/spec#b-held%5Fblock",
		before:    make(map[string]httpAnswer),
	}
	for _, version := range []string{"v1", "v2"} {
		document.before[version] = readPreparedHistoryTargets(t, current, version, document.reference, excerptHiddenReader, "1", "")
		requirePreparedHistoryTarget(t, version, document.before[version], document.reference, "")
	}
	edit := func(process *dispatchProcess, ops []map[string]string) int {
		t.Helper()
		body := process.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", jsonBody(t, map[string]any{
			"ops": ops, "summary": "Document history compatibility edit",
		}), http.StatusOK)
		var answer struct {
			Version *model.Version `json:"version"`
		}
		if err := json.Unmarshal(body, &answer); err != nil || answer.Version == nil || answer.Version.Number < 1 {
			t.Fatalf("decode document edit: %v: %s", err, body)
		}
		waitForSettled(t, builds, artifactID)
		awaitReferencesSettled(t, builds, artifactID)
		return answer.Version.Number
	}
	document.first = edit(writer, []map[string]string{{"op": "insert", "after": "end", "markdown": firstHistoryBlock}})
	document.held = edit(current, []map[string]string{{"op": "replace", "find": "Earlier document history words.", "with": "Latest document history words."}})
	document.removed = edit(current, []map[string]string{{"op": "delete", "block": "held_block"}})
	if document.first >= document.held || document.held >= document.removed {
		t.Fatalf("document versions: first=%d held=%d removed=%d, want three successive writes", document.first, document.held, document.removed)
	}
	tx, err := builds.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := graphseedtest.SeedAuthorOnly(t.Context(), tx, graphstore.Node{
		Kind: "block", ID: key + "/spec#held_block", Supertag: "block", State: graphstore.StateGone,
		MadeAt: time.Now(), MadeBy: model.Actor{Kind: "user", ID: dispatchTestLogin, Proven: true},
		SourceEvent: graphstore.NoEvent, Project: project,
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return document
}

func TestTwoBuildsKeepDocumentReferenceHistoryOptIn(t *testing.T) {
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, referenceEnv())
	current := builds.startCurrent(t, referenceEnv())
	project := uniqueProjectKey(t, "HIST")
	current.createProject(t, project, "Document reference history compatibility")
	for _, writer := range []struct {
		name    string
		process *dispatchProcess
	}{{"previous_writer", previous}, {"current_writer", current}} {
		t.Run(writer.name, func(t *testing.T) {
			document := prepareTwoBuildHistoryDocument(t, builds, writer.process, project)
			lastHeld := document.reference + "@v" + strconv.Itoa(document.held)
			for _, version := range []string{"v1", "v2"} {
				t.Run(version, func(t *testing.T) {
					t.Run("default_strict_reader", func(t *testing.T) {
						old := readPreparedHistoryTargets(t, previous, version, document.reference, dispatchTestLogin, "", "")
						requirePreparedHistoryTarget(t, version, old, document.reference, "")
						targets, err := readPreHistoryReferenceTargets(version, old.body)
						want := []preHistoryReferenceTarget{{Ref: document.reference, Kind: "block", Gone: true}}
						if err != nil || !reflect.DeepEqual(targets, want) {
							t.Fatalf("old strict reader cannot read the previous default: %v: %s", err, old)
						}
						if old.header.Get("ETag") == "" {
							t.Fatal("the previous build returned no default ETag")
						}
						for _, history := range []string{"", "true"} {
							answer := readPreparedHistoryTargets(t, current, version, document.reference, dispatchTestLogin, history, "")
							targets, err := readPreHistoryReferenceTargets(version, answer.body)
							if err != nil || !reflect.DeepEqual(targets, want) {
								t.Fatalf("old strict reader cannot read current default (header %q): %v: %s", history, err, answer)
							}
							requirePreparedHistoryTarget(t, version, answer, document.reference, "")
							if !bytes.Equal(answer.body, old.body) || answer.header.Get("ETag") != old.header.Get("ETag") {
								t.Fatalf("default body or ETag changed across builds (header %q):\nprevious %s %s\ncurrent %s %s", history, old.header.Get("ETag"), old.body, answer.header.Get("ETag"), answer.body)
							}
							requirePreparedHistoryVary(t, answer, false)
							cached := readPreparedHistoryTargets(t, current, version, document.reference, dispatchTestLogin, history, old.header.Get("ETag"))
							if cached.status != http.StatusNotModified || len(cached.body) != 0 || cached.header.Get("ETag") != old.header.Get("ETag") {
								t.Fatalf("current build did not revalidate the previous default: %s", cached)
							}
							requirePreparedHistoryVary(t, cached, false)
						}
					})
					t.Run("new_reader_previous_server", func(t *testing.T) {
						answer := readPreparedHistoryTargets(t, previous, version, document.reference, dispatchTestLogin, "1", "")
						target, fields := preparedHistoryTarget(t, version, answer)
						_, present := fields["last_held"]
						t.Logf("previous build %s: %s opted-in last_held present=%t value=%q", builds.build.commit, version, present, target.LastHeld)
						want := ""
						if present {
							want = lastHeld
						}
						requirePreparedHistoryTarget(t, version, answer, document.reference, want)
					})
					t.Run("authorized_last_held", func(t *testing.T) {
						answer := readPreparedHistoryTargets(t, current, version, document.reference, dispatchTestLogin, "1", "")
						requirePreparedHistoryTarget(t, version, answer, document.reference, lastHeld)
						requirePreparedHistoryVary(t, answer, true)
						if _, err := readPreHistoryReferenceTargets(version, answer.body); err == nil {
							t.Fatalf("old strict reader accepted last_held: %s", answer.body)
						}
					})
					t.Run("navigation", func(t *testing.T) {
						for _, read := range []struct {
							reference, history string
							version           int
							text              string
						}{
							{lastHeld, "", document.held, latestHistoryBlock},
							{document.reference, "1", document.held, latestHistoryBlock},
							{document.reference + "@v" + strconv.Itoa(document.first), "1", document.first, firstHistoryBlock},
						} {
							header := asTreeReader(dispatchTestLogin)
							if read.history != "" {
								header.Set("Dispatch-Reference-History", read.history)
							}
							answer := current.send(t, http.MethodGet, "/api/"+version+"/references?to="+url.QueryEscape(read.reference), "", header)
							if answer.status != http.StatusOK {
								t.Fatalf("open %s: %s, want 200", read.reference, answer)
							}
							var graph model.GraphReferences
							if err := json.Unmarshal(answer.body, &graph); err != nil {
								t.Fatal(err)
							}
							want := model.BlockPin{Version: read.version, Ref: document.reference + "@v" + strconv.Itoa(read.version), Text: read.text, State: "removed", RemovedVersion: document.removed}
							if graph.Node.Pin == nil || *graph.Node.Pin != want || graph.Node.ParentVersion == nil || *graph.Node.ParentVersion != read.version {
								t.Fatalf("open %s: pin=%#v parent_version=%v, want %#v at parent version %d", read.reference, graph.Node.Pin, graph.Node.ParentVersion, want, read.version)
							}
						}
						answer := current.send(t, http.MethodGet, "/api/"+version+"/references?to="+url.QueryEscape(document.reference), "", asTreeReader(dispatchTestLogin))
						if answer.status != http.StatusNotFound || answer.code() != "NOT_FOUND" {
							t.Fatalf("default deleted-block navigation changed: %s, want 404 NOT_FOUND", answer)
						}
					})
					t.Run("hidden_history", func(t *testing.T) {
						login := excerptHiddenReader
						before := document.before[version]
						for _, process := range []*dispatchProcess{previous, current} {
							answer := readPreparedHistoryTargets(t, process, version, document.reference, login, "1", "")
							requirePreparedHistoryTarget(t, version, answer, document.reference, "")
							if !bytes.Equal(answer.body, before.body) || (process == current && answer.header.Get("ETag") != before.header.Get("ETag")) {
								t.Fatalf("%s hidden history reveals that the block existed:\nbefore %s %s\nafter %s %s", builds.buildName(process), before.header.Get("ETag"), before.body, answer.header.Get("ETag"), answer.body)
							}
						}
						for _, reference := range []string{document.reference, lastHeld} {
							header := asTreeReader(login)
							header.Set("Dispatch-Reference-History", "1")
							denied := current.send(t, http.MethodGet, "/api/"+version+"/references?to="+url.QueryEscape(reference), "", header)
							if denied.status != http.StatusNotFound || denied.code() != "NOT_FOUND" || strings.Contains(string(denied.body), "document history words.") || strings.Contains(string(denied.body), "last_held") {
								t.Fatalf("hidden navigation disclosed history: %s", denied)
							}
						}
					})
					t.Run("cache_variants", func(t *testing.T) {
						variants := []struct {
							login, history, lastHeld string
							answer                  httpAnswer
						}{
							{login: dispatchTestLogin},
							{login: dispatchTestLogin, history: "1", lastHeld: lastHeld},
							{login: excerptHiddenReader, history: "1"},
						}
						for index := range variants {
							variant := &variants[index]
							variant.answer = readPreparedHistoryTargets(t, current, version, document.reference, variant.login, variant.history, "")
							requirePreparedHistoryTarget(t, version, variant.answer, document.reference, variant.lastHeld)
							if variant.answer.header.Get("ETag") == "" {
								t.Fatal("a history cache variant has no ETag")
							}
						}
						for index, variant := range variants {
							for other, cached := range variants {
								tag := cached.answer.header.Get("ETag")
								answer := readPreparedHistoryTargets(t, current, version, document.reference, variant.login, variant.history, tag)
								if index == other {
									if answer.status != http.StatusNotModified || len(answer.body) != 0 || answer.header.Get("ETag") != tag {
										t.Fatalf("variant %d did not revalidate itself: %s", index, answer)
									}
								} else if answer.status != http.StatusOK || !bytes.Equal(answer.body, variant.answer.body) || answer.header.Get("ETag") != variant.answer.header.Get("ETag") {
									t.Fatalf("variant %d reused variant %d's cached answer: %s", index, other, answer)
								}
								requirePreparedHistoryVary(t, answer, variant.history == "1")
							}
						}
					})
				})
			}
		})
	}
}
