//go:build !cgo

package record

import "errors"

// isProjectRead needs PostgreSQL's parser, which a build without cgo lacks (pg_query_go). The walk
// it classes needs cgo too (claimwalk's relation_nocgo.go), so a build without cgo runs no walk.
func isProjectRead(string) (bool, error) {
	return false, errors.New("classing a statement needs PostgreSQL's parser, which a build without cgo lacks")
}
