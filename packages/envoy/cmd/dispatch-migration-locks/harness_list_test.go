package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

//go:embed every_page_tables.json
var everyPageTablesJSON []byte

type everyPageEntry struct {
	Relation string `json:"relation"`
	Source   string `json:"source"`
}

type everyPageList map[string]everyPageEntry

func readEveryPageList(data []byte) (everyPageList, error) {
	var file struct {
		Relations []everyPageEntry `json:"relations"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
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
