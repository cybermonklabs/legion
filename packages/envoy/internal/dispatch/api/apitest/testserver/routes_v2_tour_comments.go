//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func init() { addTourSteps("comments", commentsTourSteps) }

func commentsTourSteps() []TourStep {
	alice := TourPerson("alice")
	return []TourStep{
		{
			Method: http.MethodPost, Pattern: "/comments", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"issue": tour.Issue(t).Key, "body": "A comment the tour writes to an issue."}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/comments", Name: "on a document", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"artifact": tour.Document(t), "body": "A comment the tour writes to a document."}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/comments", Name: "to an agent", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"agent": apitest.TourRecipient, "body": "A text the tour writes to an agent.", "delivery": "btw"}, As: alice}
			},
		},
	}
}
