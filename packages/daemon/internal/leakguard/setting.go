package leakguard

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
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
	if version, named := tagVersion(tag); named && version >= 69 {
		return files
	}
	return files[:4]
}

func tagVersion(tag string) (uint64, bool) {
	version, named := strings.CutPrefix(tag, "leak-check-v")
	n, err := strconv.ParseUint(version, 10, 64)
	return n, named && err == nil
}

const inventoryPath = "shared/leakcheck/install-files.txt"

const inventoryFile = ".install-files.txt"

const inventorySince = 60

func inventoryRequired(tag string) bool {
	version, named := tagVersion(tag)
	return named && version >= inventorySince
}

var homeFileName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

func homeFiles(tag string, inventory []byte) ([]string, error) {
	at, named := tagVersion(tag)
	if !named {
		return nil, fmt.Errorf("the tag %q is not of the published shape leak-check-v<n>", tag)
	}
	var files []string
	seen := map[string]bool{}
	for i, line := range strings.Split(strings.TrimSuffix(string(inventory), "\n"), "\n") {
		fields := strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == '\t' })
		if len(fields) == 0 || (fields[0] != "home" && fields[0] != "shared") {
			continue
		}
		from, to, ok := rowBounds(fields)
		if !ok {
			return nil, fmt.Errorf("its line %d, %q, is no row of the shape home|shared NAME [FROM [TO]]", i+1, line)
		}
		if fields[0] != "home" || at < from || at > to {
			continue
		}
		switch name := fields[1]; {
		case !homeFileName.MatchString(name):
			return nil, fmt.Errorf("its line %d names the home file %q, which is no plain file name", i+1, name)
		case seen[name]:
			return nil, fmt.Errorf("its line %d names the home file %q a second time", i+1, name)
		default:
			seen[name] = true
			files = append(files, name)
		}
	}
	if !seen[checkName] {
		return nil, fmt.Errorf("it names no %s among its home files", checkName)
	}
	return files, nil
}

func rowBounds(fields []string) (from, to uint64, ok bool) {
	if len(fields) < 2 || len(fields) > 4 {
		return 0, 0, false
	}
	bounds := []uint64{0, math.MaxUint64}
	for i, field := range fields[2:] {
		n, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return 0, 0, false
		}
		bounds[i] = n
	}
	return bounds[0], bounds[1], true
}

func heldFiles(dir, tag string) ([]string, error) {
	files := ManifestFiles(tag)
	if tag == "" {
		if _, err := os.Lstat(filepath.Join(dir, gitleaksConfig)); !errors.Is(err, os.ErrNotExist) {
			files = append(files, gitleaksConfig)
		}
		return files, nil
	}
	inventory, err := readManifestFile(dir, inventoryFile)
	switch {
	case errors.Is(err, fs.ErrNotExist) && !inventoryRequired(tag):
		return files, nil
	case errors.Is(err, fs.ErrNotExist):
		err = fmt.Errorf("the install holds none, and every tag from leak-check-v%d carries one", inventorySince)
	case err == nil:
		files, err = homeFiles(tag, inventory)
	}
	if err != nil {
		return nil, fmt.Errorf("%s, the install's copy of its tag's %s: %w", inventoryFile, inventoryPath, err)
	}
	return files, nil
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
	files, err := heldFiles(dir, tag)
	if err != nil {
		return heldCheck{}, err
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
