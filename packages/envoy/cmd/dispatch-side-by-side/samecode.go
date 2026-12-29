package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
)

// builtPackage is what go list says of a package the server is built from: its directory and the files
// compiled or embedded, none of them a test's.
type builtPackage struct {
	ImportPath, Dir                                       string
	Standard                                              bool
	GoFiles, CgoFiles, CFiles, HFiles, SFiles, EmbedFiles []string
}

// oneServer answers whether the base and the head build one server.
func oneServer(ctx context.Context, opts options, oneTree bool) (bool, error) {
	if oneTree {
		return true, nil
	}
	left, err := serverCode(ctx, opts.base)
	if err != nil {
		return false, err
	}
	right, err := serverCode(ctx, opts.head)
	return left == right, err
}

// serverCode answers a digest of the code of the server at root. The binary the run builds cannot tell:
// it is package api's test binary, so a changed test changes it and leaves the server as it was.
func serverCode(ctx context.Context, root string) (string, error) {
	list := exec.CommandContext(ctx, "go", "list", hooksTag, "-deps", "-json=ImportPath,Dir,Standard,GoFiles,CgoFiles,CFiles,HFiles,SFiles,EmbedFiles", apiPackage)
	list.Dir = filepath.Join(root, "packages", "envoy")
	packages, err := list.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			err = fmt.Errorf("%w: %s", err, exit.Stderr)
		}
		return "", fmt.Errorf("list the packages of the server at %s: %w", root, err)
	}
	return digestServer(packages)
}

// digestServer digests the files of each package of list. A package of the standard library counts by
// its directory, which names the toolchain.
func digestServer(list []byte) (string, error) {
	sum := sha256.New()
	for decoder := json.NewDecoder(bytes.NewReader(list)); ; {
		var built builtPackage
		if err := decoder.Decode(&built); errors.Is(err, io.EOF) {
			return hex.EncodeToString(sum.Sum(nil)), nil
		} else if err != nil {
			return "", fmt.Errorf("read the packages of the server: %w", err)
		}
		if built.Standard {
			fmt.Fprintf(sum, "%q %q\n", built.ImportPath, built.Dir)
			continue
		}
		for _, name := range slices.Concat(built.GoFiles, built.CgoFiles, built.CFiles, built.HFiles, built.SFiles, built.EmbedFiles) {
			text, err := os.ReadFile(filepath.Join(built.Dir, name))
			if err != nil {
				return "", fmt.Errorf("read the server's code: %w", err)
			}
			fmt.Fprintf(sum, "%q %q %x\n", built.ImportPath, name, sha256.Sum256(text))
		}
	}
}
