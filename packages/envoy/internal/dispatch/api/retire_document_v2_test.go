package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// requireRetirementHeader holds both successful reads and refusals to the retirement signal.
func requireRetirementHeader(t *testing.T, response *httptest.ResponseRecorder, retired bool) {
	t.Helper()
	want := ""
	if retired {
		want = contracts.DispatchDocumentRetiredValue
	}
	if got := response.Header().Get(contracts.DispatchDocumentRetiredHeader); got != want {
		t.Errorf("status %d carries %s %q, want %q", response.Code, contracts.DispatchDocumentRetiredHeader, got, want)
	}
}

// requireRetiredMember checks presence as well as value: false and null are not standing rows.
func requireRetiredMember(t *testing.T, row map[string]json.RawMessage, retired bool) {
	t.Helper()
	value, present := row["retired"]
	if retired {
		if !present || string(value) != "true" {
			t.Errorf("retired row carries retired %s (present %t), want true", value, present)
		}
	} else if present {
		t.Errorf("standing row carries retired %s, want the member absent", value)
	}
}

func TestV2RetiredDocumentReadsUseTheRetirementStateAtTheCut(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, handler, "RDR")
	issue := createSpecIssue(t, handler, "RDR", "The spec.\n")
	documents := []model.Artifact{
		uploadIssueDocument(t, handler, issue.Key, "notes.md", "The issue's saved notes.\n"),
		createProjectDocument(t, handler, "RDR", "design.md", "The project's saved design.\n"),
	}
	citing := uploadIssueDocument(t, handler, issue.Key, "citations.md",
		"See dispatch://"+issue.Key+"/artifact/"+documents[0].Slug+" for the saved notes and dispatch://"+issue.Key+"/spec for the standing spec.\n")
	settlePendingDocuments(t, database, served)
	settleServed(t, served)

	v1ReferencesPath := "/api/v1/artifacts/" + citing.ID + "/references"
	v1References := dispatchRequest(t, handler, http.MethodGet, v1ReferencesPath, nil, "alice")
	if v1References.Code != http.StatusOK {
		t.Fatalf("read the standing documents' v1 outgoing references: %d %s", v1References.Code, v1References.Body.String())
	}
	beforeReferences := bytes.Clone(v1References.Body.Bytes())

	beforeTags := make([][2]string, len(documents))
	versions := make([][2][]byte, len(documents))
	for index, document := range documents {
		for coding, gzip := range []bool{false, true} {
			response := listRead(t, handler, "/api/v2/artifacts/"+document.ID, listReadOptions{gzip: gzip})
			beforeTags[index][coding] = listETagOf(t, response, "the standing document")
			requireRetirementHeader(t, response, false)
		}
		for versionIndex, version := range []string{"v1", "v2"} {
			response := dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/artifacts/"+document.ID+"/versions/1", nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read the standing document's %s version: %d %s", version, response.Code, response.Body.String())
			}
			versions[index][versionIndex] = bytes.Clone(response.Body.Bytes())
		}
	}
	before := databaseCut(t, database)
	awaitDatabasePast(t, database, before.Time())
	for _, document := range documents {
		retireTestDocument(t, database, document.ID)
	}
	settleServed(t, served)
	after := databaseCut(t, database)

	for index, document := range documents {
		t.Run(document.RefKey, func(t *testing.T) {
			for _, version := range []string{"v1", "v2"} {
				target := "/api/" + version + "/artifacts/" + document.ID
				for _, read := range []struct {
					name, target string
					retired      bool
				}{
					{name: "current", target: target, retired: true},
					{name: "before retirement", target: withAsOf(t, target, before)},
					{name: "after retirement", target: withAsOf(t, target, after), retired: true},
				} {
					response := dispatchRequest(t, handler, http.MethodGet, read.target, nil, "alice")
					if response.Code != http.StatusOK {
						t.Fatalf("%s %s: %d %s", version, read.name, response.Code, response.Body.String())
					}
					requireRetirementHeader(t, response, read.retired)
					requireRetiredMember(t, decodeBody[map[string]json.RawMessage](t, response), version == "v2" && read.retired)
					if read.name != "current" && response.Header().Get(contracts.DispatchAsOfHeader) == "" {
						t.Errorf("%s %s names no cut", version, read.name)
					}
				}
			}
			for coding, gzip := range []bool{false, true} {
				target := "/api/v2/artifacts/" + document.ID
				moved := listRead(t, handler, target, listReadOptions{gzip: gzip, etag: beforeTags[index][coding]})
				if moved.Code != http.StatusOK && moved.Code != http.StatusNotModified {
					t.Fatalf("post-retirement conditional read: %d %s", moved.Code, moved.Body.String())
				}
				requireRetirementHeader(t, moved, true)
				for _, at := range []string{target, withAsOf(t, target, after)} {
					standing := listRead(t, handler, at, listReadOptions{gzip: gzip})
					tag := listETagOf(t, standing, "the retired document")
					requireRetirementHeader(t, standing, true)
					notModified := listRead(t, handler, at, listReadOptions{gzip: gzip, etag: tag})
					requireNotModified(t, notModified, tag, "the unchanged retired document with its own coding and ETag")
					requireRetirementHeader(t, notModified, true)
				}
				earlier := withAsOf(t, target, before)
				old := listRead(t, handler, earlier, listReadOptions{gzip: gzip, etag: beforeTags[index][coding]})
				if old.Code != http.StatusOK && old.Code != http.StatusNotModified {
					t.Fatalf("pre-retirement conditional read: %d %s", old.Code, old.Body.String())
				}
				requireRetirementHeader(t, old, false)
				first := listRead(t, handler, earlier, listReadOptions{gzip: gzip})
				tag := listETagOf(t, first, "the pre-retirement cut")
				again := listRead(t, handler, earlier, listReadOptions{gzip: gzip, etag: tag})
				requireNotModified(t, again, tag, "the unchanged pre-retirement cut")
				requireRetirementHeader(t, again, false)
			}
			for versionIndex, version := range []string{"v1", "v2"} {
				response := dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/artifacts/"+document.ID+"/versions/1", nil, "alice")
				if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), versions[index][versionIndex]) {
					t.Errorf("retirement changed %s document-version content: %d %s", version, response.Code, response.Body.String())
				}
				requireRetirementHeader(t, response, false)
			}
		})
	}

	t.Run("outgoing references", func(t *testing.T) {
		type citedReference struct {
			Artifact map[string]json.RawMessage `json:"artifact"`
		}
		v1References := dispatchRequest(t, handler, http.MethodGet, v1ReferencesPath, nil, "alice")
		if v1References.Code != http.StatusOK {
			t.Fatalf("read v1 outgoing references after retirement: %d %s", v1References.Code, v1References.Body.String())
		}
		if !bytes.Equal(v1References.Body.Bytes(), beforeReferences) {
			t.Errorf("retirement changed the v1 references body:\nbefore: %s\nafter: %s", beforeReferences, v1References.Body.String())
		}
		for _, reference := range decodeBody[struct {
			Outgoing []citedReference `json:"outgoing"`
		}](t, v1References).Outgoing {
			requireRetiredMember(t, reference.Artifact, false)
		}

		contract := newTourContract(t)
		route := mountedV2Route(t, http.MethodGet, "/api/v2/artifacts/{id}/references")
		target := "/api/v2/artifacts/" + citing.ID + "/references?direction=out"
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
		}
		contract.hold(t, route, response)
		requireRetirementHeader(t, response, false)
		outgoing := decodeBody[page[citedReference]](t, response)
		if outgoing.Total != 2 || len(outgoing.Items) != 2 {
			t.Fatalf("GET %s: total=%d items=%d, want the two cited documents", target, outgoing.Total, len(outgoing.Items))
		}
		cited := make(map[string]map[string]json.RawMessage, len(outgoing.Items))
		for _, reference := range outgoing.Items {
			var id string
			if err := json.Unmarshal(reference.Artifact["id"], &id); err != nil {
				t.Fatalf("decode the cited document's id: %v", err)
			}
			cited[id] = reference.Artifact
		}
		for _, want := range []struct {
			id      string
			retired bool
		}{
			{id: documents[0].ID, retired: true},
			{id: issue.PrimaryArtifactID},
		} {
			document, found := cited[want.id]
			if !found {
				t.Fatalf("GET %s omits the cited document %s", target, want.id)
			}
			requireRetiredMember(t, document, want.retired)
		}
	})
}

func TestV2RetiredDocumentListsDistinguishExactSlugsFromStandingFilenames(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, handler, "RDL")
	issue := createSpecIssue(t, handler, "RDL", "The spec.\n")
	notes := uploadIssueDocument(t, handler, issue.Key, "notes.md", "The issue's saved notes.\n")
	design := createProjectDocument(t, handler, "RDL", "design.md", "The project's saved design.\n")
	settlePendingDocuments(t, database, served)
	settleServed(t, served)
	before := databaseCut(t, database)
	awaitDatabasePast(t, database, before.Time())
	for _, document := range []model.Artifact{notes, design} {
		if document.Slug == document.Name {
			t.Fatalf("the fixture needs a slug distinct from filename: %+v", document)
		}
		retireTestDocument(t, database, document.ID)
	}
	settleServed(t, served)
	after := databaseCut(t, database)

	// Seed equal filenames on different slugs, as legacy rows can hold them. Current uploads and
	// title corrections refuse a name another document already holds, including a retired one.
	issueReplacements := []string{}
	projectReplacements := []string{}
	for _, name := range []string{"replacement-one.md", "replacement-two.md"} {
		one := uploadIssueDocument(t, handler, issue.Key, name, "The standing issue replacement.\n")
		if _, err := database.Pool.Exec(t.Context(), `update artifacts set name = $2 where id = $1`, one.ID, notes.Name); err != nil {
			t.Fatalf("give the standing issue document the retired filename: %v", err)
		}
		issueReplacements = append(issueReplacements, one.ID)
		two := createProjectDocument(t, handler, "RDL", name, "The standing project replacement.\n")
		if _, err := database.Pool.Exec(t.Context(), `update artifacts set name = $2 where id = $1`, two.ID, design.Name); err != nil {
			t.Fatalf("give the standing project document the retired filename: %v", err)
		}
		projectReplacements = append(projectReplacements, two.ID)
	}
	settlePendingDocuments(t, database, served)
	settleServed(t, served)

	for _, owner := range []struct {
		base         string
		document     model.Artifact
		standing     []string
		replacements []string
	}{
		{base: "/api/v2/issues/" + issue.Key + "/artifacts", document: notes,
			standing: []string{issue.PrimaryArtifactID}, replacements: issueReplacements},
		{base: "/api/v2/projects/RDL/artifacts?issue=none", document: design,
			standing: []string{}, replacements: projectReplacements},
	} {
		t.Run(owner.document.RefKey, func(t *testing.T) {
			filter := func(target, key, value string) string {
				separator := "?"
				if strings.Contains(target, "?") {
					separator = "&"
				}
				return target + separator + key + "=" + url.QueryEscape(value)
			}
			slug := filter(owner.base, "slug", owner.document.Slug)
			filename := filter(owner.base, "slug", owner.document.Name)
			for _, selection := range []struct {
				target  string
				ids     []string
				retired bool
			}{
				{target: owner.base, ids: append(slices.Clone(owner.standing), owner.replacements...)},
				{target: slug, ids: []string{owner.document.ID}, retired: true},
				{target: filename, ids: owner.replacements},
				{target: withAsOf(t, owner.base, before), ids: append(slices.Clone(owner.standing), owner.document.ID)},
				{target: withAsOf(t, slug, before), ids: []string{owner.document.ID}},
				{target: withAsOf(t, filename, before), ids: []string{owner.document.ID}},
				{target: withAsOf(t, owner.base, after), ids: owner.standing},
				{target: withAsOf(t, slug, after), ids: []string{owner.document.ID}, retired: true},
				{target: withAsOf(t, filename, after), ids: []string{}},
			} {
				var ids []string
				for offset := 0; offset <= len(selection.ids)+1; offset++ {
					target := filter(filter(selection.target, "limit", "1"), "offset", strconv.Itoa(offset))
					response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
					if response.Code != http.StatusOK {
						t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
					}
					requireRetirementHeader(t, response, false)
					page := decodeBody[page[map[string]json.RawMessage]](t, response)
					if page.Total != len(selection.ids) || page.Limit != 1 || page.Offset != offset {
						t.Errorf("GET %s: total=%d limit=%d offset=%d, want %d, 1, %d", target, page.Total, page.Limit, page.Offset, len(selection.ids), offset)
					}
					wantItems := 0
					if offset < len(selection.ids) {
						wantItems = 1
					}
					if len(page.Items) != wantItems {
						t.Fatalf("GET %s: %d items, want %d", target, len(page.Items), wantItems)
					}
					for _, item := range page.Items {
						requireRetiredMember(t, item, selection.retired)
						var id string
						if err := json.Unmarshal(item["id"], &id); err != nil {
							t.Fatalf("decode artifact id: %v", err)
						}
						ids = append(ids, id)
					}
				}
				if !slices.Equal(ids, selection.ids) {
					t.Errorf("GET %s across pages: %v, want %v", selection.target, ids, selection.ids)
				}
			}
		})
	}
}

func TestV2RetiredDocumentRefusalsCarryNoRetirementHeader(t *testing.T) {
	t.Parallel()
	for _, variant := range []struct {
		name, code string
		files      bool
		status     int
	}{
		{name: "configured store", files: true, status: http.StatusInternalServerError, code: "FILE_MISSING"},
		{name: "unconfigured store", status: http.StatusServiceUnavailable, code: "FILE_STORE_UNCONFIGURED"},
	} {
		t.Run(variant.name, func(t *testing.T) {
			t.Parallel()
			options := testServerOptions{settle: time.Hour}
			if variant.files {
				options.files = filestest.NewMemory()
			}
			handler, database, _, served := newRegisteredTestServer(t, options)
			createReferenceAPIProject(t, handler, "RDF")
			issue := createSpecIssue(t, handler, "RDF", "The spec.\n")
			notes := uploadIssueDocument(t, handler, issue.Key, "notes.md", "The issue's saved notes.\n")
			design := createProjectDocument(t, handler, "RDF", "design.md", "The project's saved design.\n")
			settlePendingDocuments(t, database, served)
			settleServed(t, served)
			for _, document := range []model.Artifact{notes, design} {
				retireTestDocument(t, database, document.ID)
				if _, err := database.Pool.Exec(t.Context(), `update artifact_versions set markdown = null, content = null, sha256 = null where artifact_id = $1`, document.ID); err != nil {
					t.Fatalf("empty the retired document's stored version: %v", err)
				}
			}
			settleServed(t, served)
			cut := databaseCut(t, database)
			for _, document := range []model.Artifact{notes, design} {
				metadata := dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+document.ID, nil, "alice")
				if metadata.Code != http.StatusOK {
					t.Fatalf("read retired metadata: %d %s", metadata.Code, metadata.Body.String())
				}
				requireRetirementHeader(t, metadata, true)
				for _, include := range []string{"text", "blocks", "text,blocks"} {
					target := withAsOf(t, "/api/v2/artifacts/"+document.ID+"?include="+include, cut)
					response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
					refusal := decodeBody[refusalAnswer](t, response)
					if response.Code != variant.status || refusal.Code != variant.code {
						t.Errorf("GET %s: %d %s, want %d %s", target, response.Code, response.Body.String(), variant.status, variant.code)
					}
					requireRetirementHeader(t, response, false)
					for _, header := range []string{contracts.DispatchAsOfHeader, contracts.DispatchAsOfAbsentHeader, "ETag"} {
						if value := response.Header().Get(header); value != "" {
							t.Errorf("refused GET %s carries %s %q", target, header, value)
						}
					}
				}
			}
		})
	}
}
