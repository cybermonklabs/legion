//go:build cgo

package main

// The databases whose schema_version records the previous release's embedded migrations.
const (
	storeDatabase   = "store"
	harnessDatabase = "harness"
)

// migrationFile names an embedded migration of the previous release: the database whose
// schema_version records it, and its version.
type migrationFile struct {
	Database string `json:",omitempty"`
	Version  int64  `json:",omitempty"`
}

// embeddedMigration is an embedded migration of the previous release.
type embeddedMigration struct {
	migrationFile
	Path   string
	SHA256 string
	SQL    string `json:"-"`
}
