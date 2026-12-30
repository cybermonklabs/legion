//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"
	"time"
)

type NewestVersionFacts struct {
	Number *int
	At     *time.Time
	Size   *int
	Count  *int
}

func NewestVersionFactsOf(t *testing.T, row map[string]json.RawMessage) NewestVersionFacts {
	t.Helper()
	var facts NewestVersionFacts
	for member, into := range map[string]any{
		"latest_version": &facts.Number, "latest_version_at": &facts.At, "latest_version_size": &facts.Size, "version_count": &facts.Count,
	} {
		raw, held := row[member]
		if !held {
			t.Fatalf("the row %s carries no %s", row["id"], member)
		}
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatalf("read %s of the row %s: %v", member, row["id"], err)
		}
	}
	if facts.Count == nil {
		t.Fatalf("the row %s answers version_count null", row["id"])
	}
	return facts
}
