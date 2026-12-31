//go:build cgo

package main

// acceptedMigration is a compiled-in record of one migration whose refusals an audit accepted.
type acceptedMigration struct {
	version    int
	path       string
	fileSHA256 string
	previous   []string
	reason     string
}

var acceptedMigrations []acceptedMigration
