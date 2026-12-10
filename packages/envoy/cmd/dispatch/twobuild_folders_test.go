//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"testing"
)

type twoBuildFolder struct {
	ID       string  `json:"id"`
	IssueKey string  `json:"issue_key"`
	Name     string  `json:"name"`
	ParentID *string `json:"parent_id"`
}

type twoBuildPlacement struct {
	ArtifactID string  `json:"artifact_id"`
	FolderID   *string `json:"folder_id"`
}

type twoBuildRemoved struct {
	MovedFolders   []string `json:"moved_folders"`
	MovedArtifacts []string `json:"moved_artifacts"`
}

type twoBuildEntriesPage struct {
	Total int `json:"total"`
	Items []struct {
		Kind string `json:"kind"`
	} `json:"items"`
}

func createTwoBuildFolder(t *testing.T, p *dispatchProcess, issueKey, name string) twoBuildFolder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"name": name})
	if err != nil {
		t.Fatal(err)
	}
	answer := p.call(t, http.MethodPost, "/api/v2/issues/"+issueKey+"/folders", string(body), http.StatusCreated)
	var folder twoBuildFolder
	if err := json.Unmarshal(answer, &folder); err != nil {
		t.Fatalf("decode folder create: %v: %s", err, answer)
	}
	return folder
}

func placeTwoBuildDocument(t *testing.T, p *dispatchProcess, artifactID string, folderID *string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"folder_id": folderID})
	if err != nil {
		t.Fatal(err)
	}
	p.call(t, http.MethodPut, "/api/v2/artifacts/"+artifactID+"/folder", string(body), http.StatusOK)
}

func readTwoBuildPlacement(t *testing.T, p *dispatchProcess, artifactID string) twoBuildPlacement {
	t.Helper()
	var placed twoBuildPlacement
	getJSON(t, p, "/api/v2/artifacts/"+artifactID+"/folder", &placed)
	return placed
}

// TestTwoBuildsReadEveryDocumentsFolderByItsOwnPlacement proves the incarnation rule across the
// real previous server P and this build N (folder-design.md section 4 & section 10):
//
//   - U1 filed in F by N, P removes U1 -> F holds one entry fewer and deleting F moves nothing for U1;
//   - U1 filed in F by N, N removes U1, P makes U2 at the same address -> N reads U2 top level before any cure;
//   - U1 filed in F by N, P removes U1, N makes U2 -> N reads U2 top level;
//   - U1 filed in F by N, P removes U1 and P makes U2 -> N reads U2 top level immediately, even while
//     U1's live node still stands, and again once P stops.
func TestTwoBuildsReadEveryDocumentsFolderByItsOwnPlacement(t *testing.T) {
	builds := newTwoBuilds(t)
	builds.startPrevious(t, nil)
	writesNodes := previousWritesDocumentNodes(t, builds)
	t.Logf("the %s writes document nodes: %t", builds.previousName(), writesNodes)
	builds.startCurrent(t, nil)
	previous, current := builds.previous(), builds.current()

	project := uniqueProjectKey(t, "FLTB")
	current.createProject(t, project, "Two builds folder placement")
	issue, _ := createDocument(t, current, project, "Folders across two builds", "The spec.\n")

	var verifyAfterStop []string

	t.Run("P removes U1 filed in F by N", func(t *testing.T) {
		folder := createTwoBuildFolder(t, current, issue, "Removed by P")
		u1 := makeTypedDocument(t, current, builds.currentName(), issue, "RemovedByP.md")
		placeTwoBuildDocument(t, current, u1.id, &folder.ID)

		var before twoBuildEntriesPage
		getJSON(t, current, "/api/v2/issues/"+issue+"/folder-entries?folder="+folder.ID, &before)
		if before.Total != 1 {
			t.Fatalf("entries before P removes U1 = %d, want 1", before.Total)
		}

		removeTypedDocument(t, previous, builds.previousName(), u1)

		var after twoBuildEntriesPage
		getJSON(t, current, "/api/v2/issues/"+issue+"/folder-entries?folder="+folder.ID, &after)
		if after.Total != 0 {
			t.Fatalf("entries after P removes U1 = %d, want 0", after.Total)
		}

		delBody := current.call(t, http.MethodDelete, "/api/v2/folders/"+folder.ID, "", http.StatusOK)
		var removed twoBuildRemoved
		if err := json.Unmarshal(delBody, &removed); err != nil {
			t.Fatalf("decode delete folder: %v: %s", err, delBody)
		}
		if len(removed.MovedArtifacts) != 0 {
			t.Fatalf("deleting F after P removed U1 moved %v, want none", removed.MovedArtifacts)
		}
	})

	t.Run("N removes U1 and P makes U2 at the same address", func(t *testing.T) {
		folder := createTwoBuildFolder(t, current, issue, "N removes P remakes")
		u1 := makeTypedDocument(t, current, builds.currentName(), issue, "NRemovedPMade.md")
		placeTwoBuildDocument(t, current, u1.id, &folder.ID)
		removeTypedDocument(t, current, builds.currentName(), u1)

		u2 := makeTypedDocument(t, previous, builds.previousName(), issue, "NRemovedPMade.md")
		if u2.ref != u1.ref {
			t.Fatalf("U2 ref = %s, want U1 ref %s", u2.ref, u1.ref)
		}
		if placed := readTwoBuildPlacement(t, current, u2.id); placed.FolderID != nil {
			t.Fatalf("U2 placement immediately after P created it = %v, want top-level nil", *placed.FolderID)
		}
		verifyAfterStop = append(verifyAfterStop, u2.id)
	})

	t.Run("P removes U1 and N makes U2 at the same address", func(t *testing.T) {
		folder := createTwoBuildFolder(t, current, issue, "P removes N remakes")
		u1 := makeTypedDocument(t, current, builds.currentName(), issue, "PRemovedNMade.md")
		placeTwoBuildDocument(t, current, u1.id, &folder.ID)
		removeTypedDocument(t, previous, builds.previousName(), u1)

		u2 := makeTypedDocument(t, current, builds.currentName(), issue, "PRemovedNMade.md")
		if u2.ref != u1.ref {
			t.Fatalf("U2 ref = %s, want U1 ref %s", u2.ref, u1.ref)
		}
		if placed := readTwoBuildPlacement(t, current, u2.id); placed.FolderID != nil {
			t.Fatalf("U2 placement = %v, want top-level nil", *placed.FolderID)
		}
		verifyAfterStop = append(verifyAfterStop, u2.id)
	})

	t.Run("P removes U1 and P makes U2 at the same address", func(t *testing.T) {
		folder := createTwoBuildFolder(t, current, issue, "P removes and remakes")
		u1 := makeTypedDocument(t, current, builds.currentName(), issue, "PRemovedPMade.md")
		placeTwoBuildDocument(t, current, u1.id, &folder.ID)
		removeTypedDocument(t, previous, builds.previousName(), u1)

		u2 := makeTypedDocument(t, previous, builds.previousName(), issue, "PRemovedPMade.md")
		if u2.ref != u1.ref {
			t.Fatalf("U2 ref = %s, want U1 ref %s", u2.ref, u1.ref)
		}
		if placed := readTwoBuildPlacement(t, current, u2.id); placed.FolderID != nil {
			t.Fatalf("U2 placement immediately after P removed & remade = %v, want top-level nil", *placed.FolderID)
		}
		verifyAfterStop = append(verifyAfterStop, u2.id)
	})

	t.Run("placement holds after P stops", func(t *testing.T) {
		stop(t, previous)
		for _, id := range verifyAfterStop {
			if placed := readTwoBuildPlacement(t, current, id); placed.FolderID != nil {
				t.Errorf("after P stopped, replacement %s placement = %v, want top-level nil", id, *placed.FolderID)
			}
		}
	})
}
