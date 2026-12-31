package codegraphbases

import (
	"bytes"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"cloud.google.com/go/storage"
)

func TestUpdateIndexDistinguishesAbsenceAfterCreateConflict(t *testing.T) {
	for _, arm := range []string{"first_open_404", "readable_create_winner", "create_winner_disappears"} {
		t.Run(arm, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			engine, name := objectTestEngine(), objectTestIndexName()
			winnerBytes := readObjectGolden(t, "index")
			var winner Index
			if err := jsonv2.Unmarshal(winnerBytes, &winner); err != nil || len(winner.Entries) == 0 {
				t.Fatalf("invalid concurrent winner fixture: %+v, %v", winner, err)
			}
			var winnerGeneration int64
			if arm != "first_open_404" {
				fake.beforeUpload = func(key string) {
					if key == name && winnerGeneration == 0 {
						winnerGeneration = fake.putLocked(name, winnerBytes)
					}
				}
			}
			var statuses []int
			fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
				response := httptest.NewRecorder()
				fake.mu.Lock()
				fake.serveLocked(response, r)
				statuses = append(statuses, response.Code)
				if arm == "create_winner_disappears" && r.Method == http.MethodPost && response.Code == http.StatusPreconditionFailed {
					delete(fake.live, name)
				}
				fake.mu.Unlock()
				for key, values := range response.Header() {
					w.Header()[key] = values
				}
				w.WriteHeader(response.Code)
				_, _ = response.Body.WriteTo(w)
				return true
			}

			var editedEntries []int
			err := store.updateIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine, true, func(index *Index) (bool, error) {
				editedEntries = append(editedEntries, len(index.Entries))
				return true, nil
			})
			fake.mu.Lock()
			live := fake.live[name]
			requests, actualStatuses := slices.Clone(fake.requests), slices.Clone(statuses)
			liveBytes, retainedWinner := fake.objects[name][live], fake.objects[name][winnerGeneration]
			fake.mu.Unlock()
			read := storageTestRequest{kind: "media", name: name}
			create := storageTestRequest{kind: "upload", name: name, generation: "0"}

			if arm != "first_open_404" && (winnerGeneration <= 0 || !bytes.Equal(retainedWinner, winnerBytes)) {
				t.Fatalf("fixture did not publish and retain the concurrent winner: generation=%d body=%q", winnerGeneration, retainedWinner)
			}
			if arm == "create_winner_disappears" {
				wantRequests := []storageTestRequest{read, create, read}
				wantStatuses := []int{http.StatusNotFound, http.StatusPreconditionFailed, http.StatusNotFound}
				if len(requests) < len(wantRequests) || len(actualStatuses) < len(wantStatuses) ||
					!slices.Equal(requests[:len(wantRequests)], wantRequests) || !slices.Equal(actualStatuses[:len(wantStatuses)], wantStatuses) {
					t.Fatalf("fixture missed the conditional loss and unavailable winner: requests=%v statuses=%v", requests, actualStatuses)
				}
				if !slices.Equal(requests, wantRequests) || !slices.Equal(actualStatuses, wantStatuses) || live != 0 ||
					!slices.Equal(editedEntries, []int{0}) || !errors.Is(err, ErrObjectIntegrity) || errors.Is(err, storage.ErrObjectNotExist) {
					t.Fatalf("UpdateIndex recreated an index after its create-only write lost: err=%v requests=%v statuses=%v edits=%v live=%d body=%q",
						err, requests, actualStatuses, editedEntries, live, liveBytes)
				}
				t.Logf("UpdateIndex stopped after the unavailable winner: statuses=%v writes=%v, err=%v", actualStatuses, requests, err)
				return
			}

			wantRequests := []storageTestRequest{read, create}
			wantStatuses := []int{http.StatusNotFound, http.StatusOK}
			wantEdits := []int{0}
			if arm == "readable_create_winner" {
				retry := storageTestRequest{kind: "upload", name: name, generation: strconv.FormatInt(winnerGeneration, 10)}
				wantRequests = []storageTestRequest{read, create, read, retry}
				wantStatuses = []int{http.StatusNotFound, http.StatusPreconditionFailed, http.StatusOK, http.StatusOK}
				wantEdits = append(wantEdits, len(winner.Entries))
			}
			if err != nil || !slices.Equal(requests, wantRequests) || !slices.Equal(actualStatuses, wantStatuses) ||
				!slices.Equal(editedEntries, wantEdits) || live <= winnerGeneration {
				t.Fatalf("UpdateIndex rejected a permitted write: err=%v requests=%v statuses=%v edits=%v live=%d winner=%d",
					err, requests, actualStatuses, editedEntries, live, winnerGeneration)
			}
			var installed Index
			if err := jsonv2.Unmarshal(liveBytes, &installed); err != nil || installed.Engine.Hash != engine.Hash || len(installed.Entries) != wantEdits[len(wantEdits)-1] {
				t.Fatalf("live index did not preserve the selected engine and entries: %s, %v", liveBytes, err)
			}
			for i, entry := range installed.Entries {
				if entry.Generation != winner.Entries[i].Generation || entry.Manifest != winner.Entries[i].Manifest || entry.Database != winner.Entries[i].Database {
					t.Fatalf("retry replaced an entry from the readable winner: %+v", entry)
				}
			}
			t.Logf("UpdateIndex wrote the selected live index: statuses=%v requests=%v generation=%d", actualStatuses, requests, live)
		})
	}
}

func TestUpdateIndexRefusesAbsentIndex(t *testing.T) {
	fake, store := newObjectTestStore(t)
	name := objectTestIndexName()
	edits := 0
	edit := func(*Index) (bool, error) {
		edits++
		return true, nil
	}
	err := store.UpdateIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngine(), edit)
	read := storageTestRequest{kind: "media", name: name}
	if requests := fake.history(); !errors.Is(err, storage.ErrObjectNotExist) || edits != 0 || !slices.Equal(requests, []storageTestRequest{read}) {
		t.Fatalf("UpdateIndex on an absent index = %v after %d edits and requests %v, want refusal after one read", err, edits, requests)
	}
	// Control: the create path accepts the same absent index, so the refusal above is not a fixture failure.
	if err := store.updateIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngine(), true, edit); err != nil || edits != 1 {
		t.Fatalf("create path on the same absent index = %v after %d edits", err, edits)
	}
	if _, generation, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash); err != nil || generation <= 0 {
		t.Fatalf("create path left no readable index: generation %d, error %v", generation, err)
	}
}
