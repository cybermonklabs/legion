package lintbaseline

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type knipItem struct {
	Namespace, Name string
	Line            int
}

func knipParse(r report) ([]finding, error) {
	var doc struct{ Issues *[]map[string]json.RawMessage }
	if err := reportJSON(r.body, &doc); err != nil {
		return nil, fmt.Errorf("Knip JSON: %w", err)
	}
	if doc.Issues == nil {
		return nil, fmt.Errorf("Knip JSON holds no issues list")
	}
	var findings []finding
	for _, issue := range *doc.Issues {
		var file string
		if err := json.Unmarshal(issue["file"], &file); err != nil || file == "" {
			return nil, fmt.Errorf("Knip reported an issue with no file")
		}
		for _, category := range slices.Sorted(maps.Keys(issue)) {
			if category == "file" || category == "owners" {
				continue
			}
			var items []json.RawMessage
			if err := reportJSON(issue[category], &items); err != nil {
				return nil, fmt.Errorf("Knip's %s of %s is not a list: %w", category, file, err)
			}
			for _, raw := range items {
				name, line, err := knipName(raw)
				if err != nil {
					return nil, fmt.Errorf("Knip's %s of %s: %w", category, file, err)
				}
				findings = append(findings, newFinding(file, category, line, name, ""))
			}
		}
	}
	return findings, nil
}

func knipName(raw json.RawMessage) (string, int, error) {
	var group []knipItem
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		if err := json.Unmarshal(raw, &group); err != nil {
			return "", 0, err
		}
	} else {
		var one knipItem
		if err := json.Unmarshal(raw, &one); err != nil {
			return "", 0, err
		}
		group = []knipItem{one}
	}
	if len(group) == 0 {
		return "", 0, fmt.Errorf("empty group")
	}
	var names strings.Builder
	for i, item := range group {
		if item.Name == "" {
			return "", 0, fmt.Errorf("item with no name")
		}
		if i > 0 {
			names.WriteString(", ")
		}
		if item.Namespace != "" {
			names.WriteString(item.Namespace)
			names.WriteByte('.')
		}
		names.WriteString(item.Name)
	}
	return names.String(), group[0].Line, nil
}
