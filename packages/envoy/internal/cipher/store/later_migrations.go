//go:build cipher_test_time_unit

package store

import (
	"io/fs"
	"os"
	"testing/fstest"
)

// LaterMigrations is files with the migrations of a later release, for a test of a rollout: the files of the
// directory list in the directory that CIPHER_TEST_LATER_MIGRATIONS names, where it names one.
func LaterMigrations(files fs.FS, list string) fs.FS {
	later := os.Getenv("CIPHER_TEST_LATER_MIGRATIONS")
	if later == "" {
		return files
	}
	set := fstest.MapFS{}
	add := func(from fs.FS, dir string) {
		names, err := fs.Glob(from, dir+"/*")
		if err != nil {
			panic(err)
		}
		for _, name := range names {
			text, err := fs.ReadFile(from, name)
			if err != nil {
				panic(err)
			}
			set["migrations"+name[len(dir):]] = &fstest.MapFile{Data: text}
		}
	}
	add(files, "migrations")
	add(os.DirFS(later), list)
	return set
}

func init() { ownMigrations.Files = LaterMigrations(ownMigrations.Files, "broker") }
