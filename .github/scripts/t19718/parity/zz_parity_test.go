package main

// Tester19718's scratch parity test (round 8): the real replayPackagesFrom on each list of a corpus.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestZZParity(t *testing.T) {
	data, err := os.ReadFile(os.Getenv("PARITY_IN"))
	if err != nil {
		t.Fatal(err)
	}
	var lists []string
	if err := json.Unmarshal(data, &lists); err != nil {
		t.Fatal(err)
	}
	type result struct {
		Packages []string `json:"packages"`
		Refused  string   `json:"refused"`
	}
	results := make([]result, 0, len(lists))
	for _, encoded := range lists {
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatal(err)
		}
		results = append(results, func() (r result) {
			defer func() {
				if v := recover(); v != nil {
					r = result{Refused: fmt.Sprint(v)}
				}
			}()
			r.Packages = []string{}
			for _, p := range replayPackagesFrom(string(raw)) {
				r.Packages = append(r.Packages, strings.TrimPrefix(p, replayModule))
			}
			return r
		}())
	}
	out, err := json.Marshal(results)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("PARITY_OUT"), out, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d lists", len(results))
}
