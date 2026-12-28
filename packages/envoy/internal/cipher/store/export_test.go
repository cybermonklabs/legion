package store

import (
	"context"
	"io/fs"
)

// MigrationFiles and VersionTable are what a test outside this package needs to build a database
// the way a release left it: the files this build would apply, and the table it records them in.
var (
	MigrationFiles fs.FS = migrationFiles
	VersionTable         = versionTable
)

// MigrateWith migrates this store with the files in fsys rather than the ones this build embeds,
// so a test can meet a database as an image whose files stop earlier meets it. It exists only in
// a test binary of this package: no deployment has a way to migrate a database with files of
// somebody's choosing.
func (s *Store) MigrateWith(ctx context.Context, fsys fs.FS) error {
	return s.migrateWith(ctx, fsys, earlierTexts)
}
