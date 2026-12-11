package main

import (
	"archive/zip"
	"encoding/json"
	"net/http"
	"testing"
)

func zipCacheInvocation(t *testing.T, w http.ResponseWriter, invocation cacheInvocation) {
	t.Helper()
	archive := zip.NewWriter(w)
	file, err := archive.Create("group-0000/bep.json")
	if err != nil {
		t.Fatal(err)
	}
	encoder := json.NewEncoder(file)
	if err := encoder.Encode(map[string]any{"started": map[string]string{"uuid": invocation.ID, "command": invocation.Command}}); err != nil {
		t.Fatal(err)
	}
	var options []map[string]string
	for name, value := range invocation.Options {
		options = append(options, map[string]string{"optionName": name, "optionValue": value})
	}
	if err := encoder.Encode(map[string]any{"structuredCommandLine": map[string]any{"commandLineLabel": "canonical", "sections": []any{map[string]any{"sectionLabel": "command options", "optionList": map[string]any{"option": options}}}}}); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
}
