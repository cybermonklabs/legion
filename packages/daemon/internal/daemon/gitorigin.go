package daemon

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// The CA bytes must fit in the launcher's start frame. Validate each PEM opening because
// pem.Decode can skip a malformed block that Git's TLS library would reject.
func readGitOriginCA(path string) (string, error) {
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("git_ca_file %s "+format, append([]any{path}, args...)...)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", refuse("could not be read: %v", err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, shimwire.MaxFrameBytes+1))
	if err != nil {
		return "", refuse("could not be read: %v", err)
	}
	if len(data) > shimwire.MaxFrameBytes {
		return "", refuse("holds more than %d bytes, the most a launcher reads in one frame", shimwire.MaxFrameBytes)
	}
	certificates := 0
	for rest, block := data, 1; ; block++ {
		start := bytes.Index(rest, pemBegin)
		if start < 0 {
			break
		}
		rest = rest[start:]
		end := len(rest)
		if next := bytes.Index(rest[len(pemBegin):], pemBegin); next >= 0 {
			end = len(pemBegin) + next
		}
		decoded, _ := pem.Decode(rest[:end])
		rest = rest[end:]
		if decoded == nil {
			return "", refuse("holds PEM block %d, which does not decode", block)
		}
		if decoded.Type != "CERTIFICATE" {
			return "", refuse("holds a PEM block of type %q: it must hold certificates alone", decoded.Type)
		}
		if _, err := x509.ParseCertificate(decoded.Bytes); err != nil {
			return "", refuse("holds certificate %d, which does not parse: %v", certificates+1, err)
		}
		certificates++
	}
	if certificates == 0 {
		return "", refuse("holds no PEM certificate")
	}
	return string(data), nil
}

// pemBegin opens every PEM block, and is what readGitOriginCA reads a bundle's blocks by.
var pemBegin = []byte("-----BEGIN")
