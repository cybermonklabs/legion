//go:build !cgo

package sqlcheck

func parseJSON(string) (string, error) {
	return "", errNoParser
}
