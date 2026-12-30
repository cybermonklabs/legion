//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"
)

type CascadeFamily struct{ Own, Secret, Far string }

type CascadeTitles struct{ Secret, Far string }

func CascadeChanged(t *testing.T, response string) []string {
	t.Helper()
	var answer struct {
		Changed []struct {
			Key string `json:"key"`
		} `json:"changed"`
	}
	if err := json.Unmarshal([]byte(response), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", response, err)
	}
	keys := []string{}
	for _, entry := range answer.Changed {
		keys = append(keys, entry.Key)
	}
	return keys
}
