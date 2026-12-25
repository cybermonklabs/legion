package delivery

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/citebody"
)

func TestSharedGitHubAddressTable(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/github-addresses.json")
	if err != nil {
		t.Fatalf("read the table: %v", err)
	}
	var rows []struct {
		Value   string `json:"value"`
		Address *struct {
			Kind   string `json:"kind"`
			Owner  string `json:"owner"`
			Name   string `json:"name"`
			Number int    `json:"number"`
		} `json:"address"`
		Cited []string `json:"cited"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rows); err != nil {
		t.Fatalf("parse the table: %v", err)
	}
	const repo = "acme/widgets"
	issues, pulls, refused := 0, 0, 0
	for _, row := range rows {
		want := []string{}
		switch {
		case row.Address == nil:
			refused++
			want = row.Cited
		case row.Address.Kind == "issue":
			issues++
			want = []string{fmt.Sprintf("https://github.com/%s/%s/issues/%d", row.Address.Owner, row.Address.Name, row.Address.Number)}
		case row.Address.Kind == "pull":
			pulls++
		default:
			t.Errorf("row %q has the kind %q, which is neither issue nor pull", row.Value, row.Address.Kind)
			continue
		}
		if got := citedIssues(repo, citebody.New(row.Value, nil)); !slices.Equal(got, want) {
			t.Errorf("citedIssues(%q, %q) = %q, want %q", repo, row.Value, got, want)
		}
	}
	if issues == 0 || pulls == 0 || refused == 0 {
		t.Fatalf("UNKNOWN: the table holds %d issue, %d pull-request and %d refused rows, and needs at least one of each", issues, pulls, refused)
	}
}
