//go:build !unix || darwin || ios

package topology

import (
	"io"
	"os"
)

func openAcquisitionFile(path string) (*os.File, bool, error) {
	file, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return nil, false, err
	}
	return file, false, nil
}

func readAcquisitionContents(file *os.File, _ bool) ([]byte, error) {
	return io.ReadAll(file)
}
