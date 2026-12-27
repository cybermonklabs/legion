//go:build !cgo

package sqlcheck

// plpgsqlQueries refuses every body in a build without cgo: pg_query_go builds libpg_query only
// with cgo, so such a build reads no PL/pgSQL body, and a statement that calls a PL/pgSQL function
// is reported as not classed rather than passed.
func plpgsqlQueries(string) (queries, writes []string, err error) {
	return nil, nil, errNoParser
}
