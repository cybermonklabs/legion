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

// Ruling 208: the create path writes the index only if it does not exist. A precondition failure of
// that write is a refusal: no further request, and the other writer's index stays as it left it.
func TestUpdateIndexRefusesAfterLostCreate(t *testing.T) {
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
			if arm != "first_open_404" {
				wantLive := winnerGeneration
				if arm == "create_winner_disappears" {
					wantLive = 0
				}
				if !slices.Equal(requests, []storageTestRequest{read, create}) ||
					!slices.Equal(actualStatuses, []int{http.StatusNotFound, http.StatusPreconditionFailed}) ||
					!slices.Equal(editedEntries, []int{0}) || live != wantLive || !errors.Is(err, ErrIndexCreateLost) || !storePreconditionFailed(err) {
					t.Fatalf("UpdateIndex did not refuse after its create lost: err=%v requests=%v statuses=%v edits=%v live=%d, want live %d",
						err, requests, actualStatuses, editedEntries, live, wantLive)
				}
				checkIndexCreateLost(t, err, objectTestBucket, name)
				t.Logf("UpdateIndex refused after its create lost: statuses=%v requests=%v err=%v", actualStatuses, requests, err)
				return
			}

			if err != nil || !slices.Equal(requests, []storageTestRequest{read, create}) ||
				!slices.Equal(actualStatuses, []int{http.StatusNotFound, http.StatusOK}) || !slices.Equal(editedEntries, []int{0}) || live <= 0 {
				t.Fatalf("UpdateIndex rejected a permitted write: err=%v requests=%v statuses=%v edits=%v live=%d",
					err, requests, actualStatuses, editedEntries, live)
			}
			var installed Index
			if err := jsonv2.Unmarshal(liveBytes, &installed); err != nil || installed.Engine.Hash != engine.Hash || len(installed.Entries) != 0 {
				t.Fatalf("live index did not preserve the selected engine and entries: %s, %v", liveBytes, err)
			}
			t.Logf("UpdateIndex wrote the selected live index: statuses=%v requests=%v generation=%d", actualStatuses, requests, live)
		})
	}
}

// Ruling 104: the create path can find an index at its read, lose its update write to another writer,
// and then find the index missing. It refuses with ErrObjectIntegrity and creates no new index.
func TestUpdateIndexRefusesAbsenceAfterUpdateConflict(t *testing.T) {
	fake, store := newObjectTestStore(t)
	engine, name := objectTestEngine(), objectTestIndexName()
	seededBytes := readObjectGolden(t, "index")
	var seeded Index
	if err := jsonv2.Unmarshal(seededBytes, &seeded); err != nil || len(seeded.Entries) == 0 {
		t.Fatalf("invalid seeded index fixture: %+v, %v", seeded, err)
	}
	first := fake.put(name, seededBytes)
	fake.beforeUpload = func(key string) {
		if key == name && fake.live[key] == first {
			fake.putLocked(name, seededBytes)
		}
	}
	var statuses []int
	fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		response := httptest.NewRecorder()
		fake.mu.Lock()
		fake.serveLocked(response, r)
		statuses = append(statuses, response.Code)
		if r.Method == http.MethodPost && response.Code == http.StatusPreconditionFailed {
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
	live, requests, actualStatuses := fake.live[name], slices.Clone(fake.requests), slices.Clone(statuses)
	fake.mu.Unlock()
	read := storageTestRequest{kind: "media", name: name}
	update := storageTestRequest{kind: "upload", name: name, generation: strconv.FormatInt(first, 10)}
	if !slices.Equal(requests, []storageTestRequest{read, update, read}) ||
		!slices.Equal(actualStatuses, []int{http.StatusOK, http.StatusPreconditionFailed, http.StatusNotFound}) ||
		!slices.Equal(editedEntries, []int{len(seeded.Entries)}) || live != 0 || !errors.Is(err, ErrObjectIntegrity) || errors.Is(err, storage.ErrObjectNotExist) {
		t.Fatalf("create path after an update conflict and a missing index: err=%v requests=%v statuses=%v edits=%v live=%d",
			err, requests, actualStatuses, editedEntries, live)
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
