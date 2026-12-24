//go:build !cgo

package sqlcheck

func plpgsqlQueries(string) (queries, writes []string, err error) {
	return nil, nil, errNoParser
}
