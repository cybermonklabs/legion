// Package planted holds one finding of the quality report's golangci-lint row: an unchecked
// error (errcheck). A planted pull request adds it, and is closed without a merge.
package planted

import "os"

// Remove removes path, and drops the error it returns.
func Remove(path string) { os.Remove(path) }
