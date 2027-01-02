//go:build testhooks

package testserver

import (
	"net/http"
	"testing"
)

func init() { addTourSteps("settings", settingsTourSteps) }

func settingsTourSteps() []TourStep {
	alice := TourPerson("alice")
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "/settings", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest { return TourRequest{As: alice} },
		},
		{
			Method: http.MethodPatch, Pattern: "/settings", Status: http.StatusOK,
			Setup: func(*testing.T, *RouteTour) TourRequest {
				return TourRequest{Body: map[string]any{"new_issue": map[string]any{"label": "tour", "session": ""}}, As: alice}
			},
		},
	}
}
