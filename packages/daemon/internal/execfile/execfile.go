package execfile

import (
	"bytes"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/programfile"
)

func Write(path string, body []byte, mode os.FileMode) error {
	return programfile.Write(path, os.O_TRUNC, mode, bytes.NewReader(body))
}

func Append(path string, body []byte) error {
	return programfile.Append(path, bytes.NewReader(body))
}
