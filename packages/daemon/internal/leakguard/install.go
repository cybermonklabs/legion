package leakguard

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/programfile"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const InstallDir = "/legion/scratch/leak-check"

const InstalledCheck = InstallDir + "/" + checkName

const tagFile = ".installed-tag"

const TagVariable = "LEGION_LEAK_CHECK_TAG"

const checkDirectory = "leak-check"

const installWhat = "the pod's install of the shared public leak check"

const installBound = 5 * time.Minute

const (
	maxTarballBytes = 256 << 20
	maxPackedBytes  = 16 << 20
)

var errOverLimit = errors.New("over the read limit")

func PackTarballManifest(tag string, r io.Reader) ([]byte, string, error) {
	in := &io.LimitedReader{R: r, N: maxTarballBytes + 1}
	out := &cappedBuffer{left: maxPackedBytes}
	packed, err := pack(in, out)
	switch {
	case in.N <= 0:
		return nil, "", fmt.Errorf("is over the %d MiB this daemon reads of one", maxTarballBytes>>20)
	case out.over:
		return nil, "", fmt.Errorf("holds a %s directory that packs over the %d MiB this daemon serves", checkDirectory, maxPackedBytes>>20)
	case err != nil:
		return nil, "", err
	case !packed.found:
		return nil, "", fmt.Errorf("holds no %s directory", checkDirectory)
	case packed.count == 0:
		return nil, "", fmt.Errorf("holds a %s directory with no file", checkDirectory)
	}
	manifest := ManifestFiles(tag)
	switch {
	case packed.inventoryHeld:
		if manifest, err = homeFiles(tag, packed.inventory); err != nil {
			return nil, "", fmt.Errorf("holds a %s that cannot be read for %s: %w", inventoryPath, tag, err)
		}
	case inventoryRequired(tag):
		return nil, "", fmt.Errorf("holds no %s, which every tag from leak-check-v%d carries", inventoryPath, inventorySince)
	}
	for _, name := range manifest {
		switch file := packed.files[name]; {
		case file.size > manifestFileLimit:
			return nil, "", fmt.Errorf("holds the manifest file %q, which is over the %d MiB read limit", name, manifestFileLimit>>20)
		case file.copies > 1:
			return nil, "", fmt.Errorf("holds the manifest file %q more than once", name)
		}
	}
	digest, err := manifestFromSHA256(manifest, func(name string) ([sha256.Size]byte, error) {
		file, held := packed.files[name]
		if !held {
			return file.sum, fs.ErrNotExist
		}
		return file.sum, nil
	})
	if err != nil {
		return nil, "", fmt.Errorf("holds a %s directory without a file of its manifest: %w", checkDirectory, err)
	}
	return out.buf.Bytes(), digest, nil
}

type packedFile struct {
	sum    [sha256.Size]byte
	size   int64
	copies int
}

type packResult struct {
	files         map[string]packedFile
	count         int
	found         bool
	inventory     []byte
	inventoryHeld bool
}

func pack(r io.Reader, w io.Writer) (packResult, error) {
	result := packResult{files: map[string]packedFile{}}
	zipped, err := gzip.NewReader(r)
	if err != nil {
		return packResult{}, fmt.Errorf("could not be read: %w", err)
	}
	archive := tar.NewReader(zipped)
	out := gzip.NewWriter(w)
	packed := tar.NewWriter(out)
	var inventoryTime time.Time
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return packResult{}, fmt.Errorf("could not be read: %w", err)
		}
		if _, rest, nested := strings.Cut(header.Name, "/"); nested && strings.TrimSuffix(rest, "/") == inventoryPath {
			if result.inventoryHeld {
				return packResult{}, fmt.Errorf("holds %s more than once", inventoryPath)
			}
			if result.inventory, err = readInventory(header, archive); err != nil {
				return packResult{}, err
			}
			result.inventoryHeld, inventoryTime = true, header.ModTime
			continue
		}
		rel, under := memberPath(header.Name)
		if !under {
			continue
		}
		result.found = true
		if rel == "" {
			continue
		}
		if !filepath.IsLocal(rel) {
			return packResult{}, fmt.Errorf("holds the member %q, which is no path inside %s/", header.Name, checkDirectory)
		}
		if strings.TrimSuffix(rel, "/") == inventoryFile {
			return packResult{}, fmt.Errorf("holds the member %q, whose name the install keeps for the tag's %s", header.Name, inventoryPath)
		}
		mode := int64(header.FileInfo().Mode().Perm())
		switch header.Typeflag {
		case tar.TypeDir:
			err = packed.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: strings.TrimSuffix(rel, "/") + "/", Mode: mode, ModTime: header.ModTime})
		case tar.TypeReg:
			err = packed.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: rel, Mode: mode, Size: header.Size, ModTime: header.ModTime})
			if err == nil {
				sum := sha256.New()
				if _, err = io.Copy(io.MultiWriter(packed, sum), archive); err == nil {
					result.files[rel] = packedFile{sum: [sha256.Size]byte(sum.Sum(nil)), size: header.Size, copies: result.files[rel].copies + 1}
				}
			}
			result.count++
		default:
			return packResult{}, fmt.Errorf("holds the member %q, which is neither a directory nor a regular file", header.Name)
		}
		if err != nil {
			return packResult{}, fmt.Errorf("could not be packed: %w", err)
		}
	}
	if result.inventoryHeld {
		err := packed.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: inventoryFile, Mode: 0o644, Size: int64(len(result.inventory)), ModTime: inventoryTime})
		if err == nil {
			_, err = packed.Write(result.inventory)
		}
		if err != nil {
			return packResult{}, fmt.Errorf("could not be packed: %w", err)
		}
	}
	if err := packed.Close(); err != nil {
		return packResult{}, fmt.Errorf("could not be packed: %w", err)
	}
	if err := out.Close(); err != nil {
		return packResult{}, fmt.Errorf("could not be packed: %w", err)
	}
	return result, nil
}

func readInventory(header *tar.Header, archive io.Reader) ([]byte, error) {
	switch {
	case header.Typeflag != tar.TypeReg:
		return nil, fmt.Errorf("holds the member %q, which is no regular file", header.Name)
	case header.Size > manifestFileLimit:
		return nil, fmt.Errorf("holds a %s over the %d MiB read limit", inventoryPath, manifestFileLimit>>20)
	}
	body, err := io.ReadAll(archive)
	if err != nil {
		return nil, fmt.Errorf("could not be read: %w", err)
	}
	return body, nil
}

type cappedBuffer struct {
	buf  bytes.Buffer
	left int
	over bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.over || len(p) > c.left {
		c.over = true
		return 0, errOverLimit
	}
	c.left -= len(p)
	return c.buf.Write(p)
}

func memberPath(name string) (string, bool) {
	_, rest, nested := strings.Cut(name, "/")
	if !nested {
		return "", false
	}
	if rest == checkDirectory {
		return "", true
	}
	return strings.CutPrefix(rest, checkDirectory+"/")
}

type ServedInstall struct {
	Dir      string
	BuildDir string
	Tag      string
	Body     []byte
	Log      func(format string, args ...any)
	Start    procgroup.Starter
}

func (in ServedInstall) logf(format string, args ...any) {
	if in.Log != nil {
		in.Log(format, args...)
	}
}

func InstallServed(ctx context.Context, in ServedInstall) (string, error) {
	if !shimwire.ValidLeakCheckTag(in.Tag) {
		return "", fmt.Errorf("the pod's launcher was served the tag %q, which is not of the published shape leak-check-v<n>", in.Tag)
	}
	if in.Dir == "" {
		return "", errors.New("the pod's launcher named no directory to install the check into")
	}
	if in.BuildDir == "" {
		return "", errors.New("the pod's launcher named no directory to build the check's bytecode in")
	}
	if in.Start == nil {
		return "", errors.New("the pod's launcher named no starter for the check's run")
	}
	dir := in.Dir
	ctx, cancel := context.WithTimeout(ctx, installBound)
	defer cancel()
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", fmt.Errorf("the install directory's parent could not be made: %w", err)
	}
	staging, err := os.MkdirTemp(parent, ".leak-check-install-")
	if err != nil {
		return "", fmt.Errorf("the staging directory could not be made: %w", err)
	}
	defer func() { _ = rolefile.RemoveTree(staging) }()
	files, err := unpackServed(in.Body, staging)
	if err == nil && files == 0 {
		err = errors.New("it holds no file")
	}
	if err != nil {
		return "", fmt.Errorf("the pod's launcher could not unpack the check the daemon served: %w", err)
	}
	if err := programfile.Write(filepath.Join(staging, tagFile), os.O_EXCL, 0o644, strings.NewReader(in.Tag+"\n")); err != nil {
		return "", fmt.Errorf("the installed tag could not be recorded: %w", err)
	}
	root, err := os.MkdirTemp(in.BuildDir, ".leak-check-build-")
	if err != nil {
		return "", fmt.Errorf("the directory to run the served check in could not be made: %w", err)
	}
	defer func() { _ = rolefile.RemoveTree(root) }()
	private := filepath.Join(root, checkDirectory)
	if _, err := unpackServed(in.Body, private); err != nil {
		return "", fmt.Errorf("the pod's launcher could not unpack the check the daemon served to run it: %w", err)
	}
	help, err := verifyServed(ctx, in.Start, filepath.Join(private, checkName), root)
	if err != nil {
		return "", err
	}
	bytecode := ""
	if strings.Contains(help, "--build-bytecode") {
		built, pair, err := buildServedBytecode(ctx, in.Start, private, root)
		if err != nil {
			return "", err
		}
		if pair != nil {
			if err := placeBytecode(staging, pair); err != nil {
				return "", fmt.Errorf("the served check's bytecode could not be written into the staged install: %w", err)
			}
		}
		bytecode = built
	}
	if err := os.Chmod(staging, 0o755); err != nil {
		return "", fmt.Errorf("the staged install could not be made readable: %w", err)
	}
	if _, err := os.Lstat(dir); err == nil {
		held := "what " + dir + " held"
		if tag, there, _ := installedTag(dir); there && tag != "" {
			held = "the install of " + tag + " at " + dir
		}
		aside := staging + ".replaced"
		defer func() { _ = rolefile.RemoveTree(aside) }()
		if err := os.Rename(dir, aside); err != nil {
			return "", fmt.Errorf("%s could not be moved aside: %w", held, err)
		}
		if err := os.Rename(staging, dir); err != nil {
			_ = os.Rename(aside, dir)
			return "", fmt.Errorf("the staged install could not be moved to %s: %w", dir, err)
		}
		in.logf("the install of %s replaced %s", in.Tag, held)
		return bytecode, nil
	}
	if err := os.Rename(staging, dir); err != nil {
		return "", fmt.Errorf("the staged install could not be moved to %s: %w", dir, err)
	}
	return bytecode, nil
}

func unpackServed(body []byte, dir string) (int, error) {
	zipped, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	archive := tar.NewReader(zipped)
	files := 0
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return files, nil
		}
		if err != nil {
			return files, err
		}
		if !filepath.IsLocal(header.Name) {
			return files, fmt.Errorf("the member %q is no path inside the check's directory", header.Name)
		}
		target := filepath.Join(dir, header.Name)
		switch header.Typeflag {
		case tar.TypeDir:
			if err := mkdirShared(target); err != nil {
				return files, err
			}
		case tar.TypeReg:
			if err := mkdirShared(filepath.Dir(target)); err != nil {
				return files, err
			}
			if err := programfile.Write(target, os.O_EXCL, header.FileInfo().Mode().Perm()&^0o022, archive); err != nil {
				return files, err
			}
			files++
		default:
			return files, fmt.Errorf("the member %q is neither a directory nor a regular file", header.Name)
		}
	}
}

func mkdirShared(target string) error {
	if info, err := os.Lstat(target); err == nil && info.IsDir() {
		return nil
	}
	if err := mkdirShared(filepath.Dir(target)); err != nil {
		return err
	}
	if err := os.Mkdir(target, 0o755); err != nil {
		return err
	}
	return os.Chmod(target, 0o755)
}

func verifyServed(ctx context.Context, start procgroup.Starter, check, dir string) (string, error) {
	cmd, stdout, stderr := privateCheckCommand(ctx, check, dir, "--help")
	runErr := procgroup.Err(procgroup.Run(cmd, start))
	said := stderr.String() + "\n" + stdout.String()
	if err := cmp.Or(ctx.Err(), procgroup.Said(runErr, said)); err != nil {
		return "", fmt.Errorf("the served check could not be run: %w", err)
	}
	answer := stdout.String()
	for _, shape := range []string{"check-public-text", "gh-guard"} {
		if !strings.Contains(answer, shape) {
			return "", fmt.Errorf("the served check did not answer: its --help names no %s shape: %s", shape, firstLine(said))
		}
	}
	return answer, nil
}

func buildServedBytecode(ctx context.Context, start procgroup.Starter, built, dir string) (string, *heldBytecode, error) {
	cmd, stdout, stderr := privateCheckCommand(ctx, filepath.Join(built, checkName), dir, "--build-bytecode")
	runErr := procgroup.Run(cmd, start)
	said := stderr.String() + "\n" + stdout.String()
	if err := cmp.Or(ctx.Err(), procgroup.Said(procgroup.Err(runErr), said)); err != nil {
		return "", nil, fmt.Errorf("the served check could not build its bytecode: %w", err)
	}
	if status := cmd.ProcessState.ExitCode(); status != 0 {
		return "", nil, fmt.Errorf("the served check could not build its bytecode: --build-bytecode exited %d: %s", status, firstLine(said))
	}
	pycache := filepath.Join(built, bytecodeDir)
	dirfd, err := rolefile.OpenDirectory(unix.AT_FDCWD, pycache, pycache)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil, nil
	case err != nil:
		return "", nil, fmt.Errorf("the served check's bytecode could not be read: %w", err)
	}
	dirFile := os.NewFile(uintptr(dirfd), pycache)
	defer dirFile.Close()
	entries, err := dirFile.ReadDir(3)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", nil, fmt.Errorf("the served check's bytecode could not be read: %w", err)
	}
	tag, names := "", make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
		if found, ok := strings.CutPrefix(entry.Name(), bytecodeStem); ok {
			if found, ok = strings.CutSuffix(found, ".sha256"); ok && validCacheTag(found) {
				tag = found
			}
		}
	}
	if tag == "" || len(entries) != 2 {
		return "", nil, fmt.Errorf("the served check built no one bytecode pair: its %s holds %q", bytecodeDir, names)
	}
	pyc, sums, err := readBytecodePair(dirfd, pycache, tag)
	if err != nil {
		return "", nil, fmt.Errorf("the served check's bytecode could not be read: %w", err)
	}
	program, err := readManifestFile(built, checkProgram)
	if err != nil {
		return "", nil, fmt.Errorf("the served check's bytecode could not be read: %w", err)
	}
	digest, ofProgram := bytecodePair(tag, program, pyc, sums)
	if !ofProgram {
		pycName, sumsName := bytecodeNames(tag)
		return "", nil, fmt.Errorf("the served check's bytecode is not of its own module: %s/%s is not the sha256 of the %s beside it and of %s", bytecodeDir, sumsName, checkProgram, pycName)
	}
	return tag + ":" + digest, &heldBytecode{cacheTag: tag, pyc: pyc, sums: sums}, nil
}

func placeBytecode(staging string, pair *heldBytecode) error {
	stagingfd, err := rolefile.OpenDirectory(unix.AT_FDCWD, staging, staging)
	if err != nil {
		return err
	}
	defer unix.Close(stagingfd)
	if err := rolefile.RemoveTreeAt(stagingfd, staging, bytecodeDir); err != nil {
		return err
	}
	pycache := filepath.Join(staging, bytecodeDir)
	if err := rolefile.Mkdirat(stagingfd, bytecodeDir, 0o755); err != nil {
		return &fs.PathError{Op: "mkdirat", Path: pycache, Err: err}
	}
	pycachefd, err := rolefile.OpenDirectory(stagingfd, bytecodeDir, pycache)
	if err != nil {
		return err
	}
	pycacheFile := os.NewFile(uintptr(pycachefd), pycache)
	defer pycacheFile.Close()
	if err := pycacheFile.Chmod(0o755); err != nil {
		return err
	}
	pycName, sumsName := bytecodeNames(pair.cacheTag)
	for _, file := range []struct {
		name string
		body []byte
	}{{pycName, pair.pyc}, {sumsName, pair.sums}} {
		out, err := rolefile.OpenRegular(pycachefd, file.name, filepath.Join(pycache, file.name), unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o444)
		if err != nil {
			return err
		}
		_, err = out.Write(file.body)
		if err == nil {
			err = out.Chmod(0o444)
		}
		if closeErr := out.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func privateCheckCommand(ctx context.Context, check, dir, arg string) (*exec.Cmd, *strings.Builder, *strings.Builder) {
	cmd := exec.CommandContext(ctx, check, arg)
	procgroup.Configure(cmd)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir}
	cmd.Dir = dir
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	return cmd, &stdout, &stderr
}

func firstLine(printed string) string {
	for line := range strings.Lines(printed) {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return "it printed nothing"
}

func Installed(env []string, dir string) (string, error) {
	pin := value(env, TagVariable)
	if pin == "" || !configured(env) {
		return "", nil
	}
	if dir == "" {
		dir = InstallDir
	}
	check := filepath.Join(dir, checkName)
	tag, there, refused := installedTag(dir)
	switch {
	case refused != nil:
		return "", &SetupFailure{What: installWhat,
			Why: fmt.Sprintf("%s=%s, and the install at %s is no install of it: its tag file is refused (%v)", TagVariable, shownText(pin), shownText(dir), refused)}
	case !there:
		return "", &SetupFailure{What: installWhat,
			Why: fmt.Sprintf("%s=%s, and the pod's launcher installed no check at %s", TagVariable, shownText(pin), shownText(check))}
	case tag == "":
		return "", &SetupFailure{What: installWhat,
			Why: fmt.Sprintf("%s=%s, and the install at %s records no tag (%s)", TagVariable, shownText(pin), shownText(dir), tagFile)}
	case tag != pin:
		return "", &SetupFailure{What: installWhat,
			Why: fmt.Sprintf("%s=%s, and the install at %s is of %s", TagVariable, shownText(pin), shownText(dir), shownText(tag))}
	}
	checker := value(env, CheckerVar)
	held, err := readHeldCheck(check, pin)
	switch {
	case err != nil:
		return "", &SetupFailure{What: installWhat,
			Why: fmt.Sprintf("%s=%s, and the manifest of the install at %s cannot be read to compare with %s=%s: %v", TagVariable, shownText(pin), shownText(dir), CheckerVar, shownText(checker), err)}
	case !strings.EqualFold(held.digest, checker):
		return "", &SetupFailure{What: installWhat,
			Why: fmt.Sprintf("%s=%s, and the install at %s has the manifest digest %s, not the deployment's %s=%s", TagVariable, shownText(pin), shownText(dir), held.digest, CheckerVar, shownText(checker))}
	}
	if bytecode := value(env, BytecodeCheckerVar); bytecode != "" {
		if _, err := readHeldBytecode(held.dir, bytecode, held.files[checkProgram]); err != nil {
			return "", &SetupFailure{What: installWhat,
				Why: fmt.Sprintf("%s=%s, and the install at %s holds no bytecode pair of %s=%s: %v", TagVariable, shownText(pin), shownText(dir), BytecodeCheckerVar, shownText(bytecode), err)}
		}
	}
	return check, nil
}

const tagLimit = 256

func installedTag(dir string) (tag string, there bool, refused error) {
	if _, err := os.Stat(filepath.Join(dir, checkName)); err != nil {
		return "", false, nil
	}
	recorded, err := rolefile.Read(filepath.Join(dir, tagFile), tagLimit)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", true, nil
	case err != nil:
		return "", false, err
	}
	return strings.TrimSpace(string(recorded)), true, nil
}
