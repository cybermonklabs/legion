//go:build !unix

package topology

import (
	"io"
	"os"
)

func readAcquisitionContents(file *os.File, _ bool) ([]byte, error) {
	return io.ReadAll(file)
}
