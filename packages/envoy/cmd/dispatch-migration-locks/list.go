package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

// everyPageTablesJSON is the committed list of the tables that every page of Dispatch's web shell
// reads, each with its source. The browser suite's every-page row (packages/dispatch/e2e) holds the
// tables the shell's every-page requests read to it, so the list may be conservative but never
// short of them.
//
//go:embed every_page_tables.json
var everyPageTablesJSON []byte

// everyPageEntry is one relation of the list and why it is there.
type everyPageEntry struct {
	Relation string `json:"relation"`
	Source   string `json:"source"`
}

// everyPageList is the list by relation name.
type everyPageList map[string]everyPageEntry

// readEveryPageList reads the list, refusing an entry without a relation or a source and a
// relation listed twice, so every entry says why it is there once.
func readEveryPageList(data []byte) (everyPageList, error) {
	var file struct {
		Relations []everyPageEntry `json:"relations"`
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("read every_page_tables.json: %w", err)
	}
	list := everyPageList{}
	for i, entry := range file.Relations {
		if strings.TrimSpace(entry.Relation) == "" || strings.TrimSpace(entry.Source) == "" {
			return nil, fmt.Errorf("read every_page_tables.json: entry %d needs both a relation and its source", i)
		}
		if _, ok := list[entry.Relation]; ok {
			return nil, fmt.Errorf("read every_page_tables.json: %s is listed twice; join its sources in one entry", entry.Relation)
		}
		list[entry.Relation] = entry
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("read every_page_tables.json: the list holds no relation")
	}
	return list, nil
}
