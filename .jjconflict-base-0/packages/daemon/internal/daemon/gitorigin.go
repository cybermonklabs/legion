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

// readGitOriginCA is the CA bundle `git_ca_file` names, its bytes verbatim, read once at boot
// (launchSecrets): every launch carries these bytes, and a pod's workspace-init and repository
// cache read them from their provision Secret. Its bound is the transport's own: under `runtime:
// kubernetes` the bundle rides every launch's start frame as the launch secret
// workspace.GitOriginCASecret, and a launcher reads no frame longer than shimwire.MaxFrameBytes,
// so a longer bundle could reach no role. Below that bound the bundle shares the frame with the
// role's system prompt and the launch's other files, which the sandbox runtime measures whole at
// each launch (internal/runtime/sandbox's checkStartFrame). It is refused naming the key and the
// path where it cannot be read, holds more than shimwire.MaxFrameBytes bytes, or holds anything
// but PEM CERTIFICATE blocks that x509 parses, at least one of them, between which only whitespace
// or text outside the blocks stands, as git's TLS libraries read a bundle. Every `-----BEGIN` of
// the file must open a block that decodes, read up to the next one: pem.Decode passes over a block
// that does not decode to the next one that does, and git's TLS library refuses such a bundle
// whole, wherever the block stands.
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
