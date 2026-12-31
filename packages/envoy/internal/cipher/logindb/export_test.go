package logindb

import (
	"io/fs"
	"testing/fstest"
)

func (d *Database) AddMigration(name, text string) error {
	set := fstest.MapFS{"migrations/" + name: {Data: []byte(text)}}
	names, err := fs.Glob(d.migrations.Files, "migrations/*")
	if err != nil {
		return err
	}
	for _, name := range names {
		text, err := fs.ReadFile(d.migrations.Files, name)
		if err != nil {
			return err
		}
		set[name] = &fstest.MapFile{Data: text}
	}
	d.migrations.Files = set
	return nil
}

func (w *Writes) Waiting() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.next == nil {
		return 0
	}
	return len(w.next.writes)
}
