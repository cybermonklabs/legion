//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("folders", foldersTourSteps) }

// TourFolder makes a folder on the tour's issue and answers its id.
func TourFolder(t *testing.T, tour *RouteTour, issue, name string) string {
	t.Helper()
	answer := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/folders", map[string]any{"issue": issue, "name": name}, "alice")
	if answer.Code != http.StatusCreated {
		t.Fatalf("make the tour's folder %q: %d %s", name, answer.Code, answer.Body.String())
	}
	var folder struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &folder); err != nil {
		t.Fatal(err)
	}
	return folder.ID
}

func foldersTourSteps() []TourStep {
	alice := TourPerson("alice")
	folderMissing := []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.FolderNotFound}}
	documentMissing := []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.ArtifactNotFound}}
	onFolder := func(body any) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			issue := tour.Issue(t)
			return TourRequest{Path: map[string]string{"id": TourFolder(t, tour, issue.Key, "Tour folder "+uuid.NewString()[:8])}, Body: body, As: alice}
		}
	}
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "/folders", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Query: url.Values{"issue": {tour.Issue(t).Key}, "limit": {"10"}}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/folders", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"issue": tour.Issue(t).Key, "name": "Tour designs " + uuid.NewString()[:8]}, As: alice}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/folders/{id}", Status: http.StatusOK,
			Setup: onFolder(map[string]any{"name": "Tour renamed folder"}), Missing: folderMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/folders/{id}", Status: http.StatusOK,
			Setup: onFolder(nil), Missing: folderMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/artifacts/{id}/folder", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				folder := TourFolder(t, tour, issue.Key, "Tour filing "+uuid.NewString()[:8])
				return TourRequest{Path: map[string]string{"id": issue.Document}, Body: map[string]any{"folder_id": folder}, As: alice}
			},
			Missing: documentMissing,
		},
	}
}
