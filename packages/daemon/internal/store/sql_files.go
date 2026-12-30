package store

import (
	"embed"
	"io/fs"
)

//go:embed *.sql
var sqlFiles embed.FS

// SQLFiles returns each .sql file of this package by name: the procedures a rollback runs
// (*_way_back.sql, "The SQL that belongs to no migration" in
// docs/kubernetes/the-ways-back-a-rollback-runs.md) and the checks an operator runs by hand.
func SQLFiles() map[string]string {
	entries, err := fs.ReadDir(sqlFiles, ".")
	if err != nil {
		panic("store: list the embedded SQL files: " + err.Error())
	}
	files := make(map[string]string, len(entries))
	for _, entry := range entries {
		text, err := sqlFiles.ReadFile(entry.Name())
		if err != nil {
			panic("store: read the embedded " + entry.Name() + ": " + err.Error())
		}
		files[entry.Name()] = string(text)
	}
	return files
}
