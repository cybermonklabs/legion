package leakguard

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

type Setting struct {
	Repository     ghrepo.Repository
	ManifestSHA256 string
}

func (s Setting) Configured() bool { return !s.Repository.IsZero() }

const RepositoryVar = "LEGION_LEAK_CHECK_REPOSITORY"

const ManifestVar = "LEGION_LEAK_CHECK_MANIFEST_SHA256"

const CheckerVar = "LEGION_LEAK_CHECKER_MANIFEST_SHA256"

const BytecodeCheckerVar = "LEGION_LEAK_CHECKER_BYTECODE_SHA256"

func configured(env []string) bool { return value(env, CheckerVar) != "" }

const gitleaksConfig = "gitleaks.toml"

func ManifestFiles(tag string) []string {
	files := []string{checkName, checkProgram, "README.md", "must-pass-lines.txt", gitleaksConfig}
	version, named := strings.CutPrefix(tag, "leak-check-v")
	if n, err := strconv.ParseUint(version, 10, 64); named && err == nil && n >= 69 {
		return files
	}
	return files[:4]
}

func Manifest(tag string, read func(name string) ([]byte, error)) (string, error) {
	return manifestFromSHA256(ManifestFiles(tag), func(name string) ([sha256.Size]byte, error) {
		body, err := read(name)
		if err != nil {
			return [sha256.Size]byte{}, err
		}
		return sha256.Sum256(body), nil
	})
}

func manifestFromSHA256(files []string, read func(name string) ([sha256.Size]byte, error)) (string, error) {
	var lines strings.Builder
	for _, name := range files {
		sum, err := read(name)
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		lines.WriteString(sha256sumLine(sum, name))
	}
	digest := sha256.Sum256([]byte(lines.String()))
	return hex.EncodeToString(digest[:]), nil
}

const manifestFileLimit = 8 << 20

func runningCheckDir(check string) (string, error) {
	followed, err := filepath.EvalSymlinks(check)
	if err != nil {
		return "", err
	}
	if filepath.Base(followed) != checkName {
		return "", fmt.Errorf("%s runs %s, which is not the %s its manifest covers", check, followed, checkName)
	}
	return filepath.Dir(followed), nil
}

func readManifestFile(dir, name string) ([]byte, error) {
	return rolefile.Read(filepath.Join(dir, name), manifestFileLimit)
}

type heldCheck struct {
	files    map[string][]byte
	digest   string
	dir      string
	bytecode *heldBytecode
}

type heldBytecode struct {
	cacheTag  string
	pyc, sums []byte
}

const bytecodeDir = "__pycache__"

var bytecodeStem = strings.TrimSuffix(checkProgram, ".py") + "."

func bytecodeNames(tag string) (pyc, sums string) {
	stem := bytecodeStem + tag
	return stem + ".pyc", stem + ".sha256"
}

func validCacheTag(tag string) bool {
	if tag == "" || tag == "." || strings.Contains(tag, "..") {
		return false
	}
	for _, r := range tag {
		switch {
		case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9', r == '.', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

func parseBytecodeSpec(spec string) (tag, digest string, err error) {
	tag, digest, found := strings.Cut(spec, ":")
	switch {
	case !found:
		return "", "", errors.New("it is not of the shape <cache tag>:<sha256>")
	case !validCacheTag(tag):
		return "", "", fmt.Errorf("its cache tag %q names no file a pair can be", tag)
	case len(digest) != 2*sha256.Size || strings.Trim(digest, "0123456789abcdef") != "":
		return "", "", fmt.Errorf("its digest is not %d lowercase hex digits", 2*sha256.Size)
	}
	return tag, digest, nil
}

func sha256sumLine(sum [sha256.Size]byte, name string) string {
	return hex.EncodeToString(sum[:]) + "  " + name + "\n"
}

func bytecodePair(tag string, program, pyc, sums []byte) (digest string, ofProgram bool) {
	pycName, sumsName := bytecodeNames(tag)
	pycLine := sha256sumLine(sha256.Sum256(pyc), bytecodeDir+"/"+pycName)
	sum := sha256.Sum256([]byte(pycLine + sha256sumLine(sha256.Sum256(sums), bytecodeDir+"/"+sumsName)))
	return hex.EncodeToString(sum[:]), string(sums) == sha256sumLine(sha256.Sum256(program), checkProgram)+pycLine
}

func readBytecodePair(dirfd int, pycache, tag string) (pyc, sums []byte, err error) {
	pycName, sumsName := bytecodeNames(tag)
	read := func(name string) ([]byte, error) {
		path := filepath.Join(pycache, name)
		file, err := rolefile.OpenRegular(dirfd, name, path, unix.O_RDONLY, 0)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		return rolefile.ReadBounded(file, path, manifestFileLimit)
	}
	pyc, err = read(pycName)
	if err != nil {
		return nil, nil, err
	}
	sums, err = read(sumsName)
	if err != nil {
		return nil, nil, err
	}
	return pyc, sums, nil
}

func readHeldBytecode(dir, spec string, program []byte) (*heldBytecode, error) {
	tag, want, err := parseBytecodeSpec(spec)
	if err != nil {
		return nil, err
	}
	pycache := filepath.Join(dir, bytecodeDir)
	dirfd, err := rolefile.OpenDirectory(unix.AT_FDCWD, pycache, pycache)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(dirfd) }()
	pyc, sums, err := readBytecodePair(dirfd, pycache, tag)
	if err != nil {
		return nil, err
	}
	digest, ofProgram := bytecodePair(tag, program, pyc, sums)
	if digest != want {
		return nil, fmt.Errorf("the pair at %s has the digest %s", filepath.Join(dir, bytecodeDir), digest)
	}
	if !ofProgram {
		pycName, sumsName := bytecodeNames(tag)
		return nil, fmt.Errorf("%s/%s is not the sha256 of the %s beside it and of %s", bytecodeDir, sumsName, checkProgram, pycName)
	}
	return &heldBytecode{cacheTag: tag, pyc: pyc, sums: sums}, nil
}

func readHeldCheck(check, tag string) (heldCheck, error) {
	dir, err := runningCheckDir(check)
	if err != nil {
		return heldCheck{}, err
	}
	files := ManifestFiles(tag)
	if tag == "" {
		if _, err := os.Lstat(filepath.Join(dir, gitleaksConfig)); !errors.Is(err, os.ErrNotExist) {
			files = append(files, gitleaksConfig)
		}
	}
	held := heldCheck{files: make(map[string][]byte, len(files)), dir: dir}
	held.digest, err = manifestFromSHA256(files, func(name string) ([sha256.Size]byte, error) {
		body, err := readManifestFile(dir, name)
		held.files[name] = body
		return sha256.Sum256(body), err
	})
	if err != nil {
		return heldCheck{}, err
	}
	return held, nil
}
