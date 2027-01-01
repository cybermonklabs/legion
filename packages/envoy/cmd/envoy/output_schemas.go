package main

import (
	"embed"
	"encoding/json"
)

//go:embed schemas/*.json
var schemaFiles embed.FS

func outputSchema(name string) map[string]any {
	data, err := schemaFiles.ReadFile("schemas/" + name + ".json")
	if err != nil {
		panic(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		panic(err)
	}
	return schema
}
