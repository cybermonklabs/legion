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
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/programfile"
	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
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
	manifest := ManifestFiles(tag)
	sums := make(map[string][sha256.Size]byte, len(manifest))
	files, found, err := pack(in, out, manifest, sums)
	switch {
	case in.N <= 0:
		return nil, "", fmt.Errorf("is over the %d MiB this daemon reads of one", maxTarballBytes>>20)
	case out.over:
		return nil, "", fmt.Errorf("holds a %s directory that packs over the %d MiB this daemon serves", checkDirectory, maxPackedBytes>>20)
	case err != nil:
		return nil, "", err
	case !found:
		return nil, "", fmt.Errorf("holds no %s directory", checkDirectory)
	case files == 0:
		return nil, "", fmt.Errorf("holds a %s directory with no file", checkDirectory)
	}
	digest, err := manifestFromSHA256(manifest, func(name string) ([sha256.Size]byte, error) {
		sum, held := sums[name]
		if !held {
			return sum, fs.ErrNotExist
		}
		return sum, nil
	})
	if err != nil {
		return nil, "", fmt.Errorf("holds a %s directory without a file of its manifest: %w", checkDirectory, err)
	}
	return out.buf.Bytes(), digest, nil
}

func pack(r io.Reader, w io.Writer, manifest []string, sums map[string][sha256.Size]byte) (files int, found bool, err error) {
	zipped, err := gzip.NewReader(r)
	if err != nil {
		return 0, false, fmt.Errorf("could not be read: %w", err)
	}
	archive := tar.NewReader(zipped)
	out := gzip.NewWriter(w)
	packed := tar.NewWriter(out)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, false, fmt.Errorf("could not be read: %w", err)
		}
		rel, under := memberPath(header.Name)
		if !under {
			continue
		}
		found = true
		if rel == "" {
			continue
		}
		if !filepath.IsLocal(rel) {
			return 0, false, fmt.Errorf("holds the member %q, which is no path inside %s/", header.Name, checkDirectory)
		}
		mode := int64(header.FileInfo().Mode().Perm())
		switch header.Typeflag {
		case tar.TypeDir:
			err = packed.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: strings.TrimSuffix(rel, "/") + "/", Mode: mode, ModTime: header.ModTime})
		case tar.TypeReg:
			covered := slices.Contains(manifest, rel)
			if covered {
				if header.Size > manifestFileLimit {
					return 0, false, fmt.Errorf("holds the manifest file %q, which is over the %d MiB read limit", rel, manifestFileLimit>>20)
				}
				if _, twice := sums[rel]; twice {
					return 0, false, fmt.Errorf("holds the manifest file %q more than once", rel)
				}
			}
			err = packed.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: rel, Mode: mode, Size: header.Size, ModTime: header.ModTime})
			if err == nil {
				if !covered {
					_, err = io.Copy(packed, archive)
				} else {
					sum := sha256.New()
					if _, err = io.Copy(io.MultiWriter(packed, sum), archive); err == nil {
						sums[rel] = [sha256.Size]byte(sum.Sum(nil))
					}
				}
			}
			files++
		default:
			return 0, false, fmt.Errorf("holds the member %q, which is neither a directory nor a regular file", header.Name)
		}
		if err != nil {
			return 0, false, fmt.Errorf("could not be packed: %w", err)
		}
	}
	if err := packed.Close(); err != nil {
		return 0, false, fmt.Errorf("could not be packed: %w", err)
	}
	if err := out.Close(); err != nil {
		return 0, false, fmt.Errorf("could not be packed: %w", err)
	}
	return files, found, nil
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

// ServedInstall names what InstallServed installs and how it starts the check's runs.
// With FreshOnGroupRefusal, a start of the check's --help or --build-bytecode that fails with EPERM,
// which its new process group or its exec can return, is made again from a fresh child, up to three attempts
// under the install's one deadline (procgroup.StartFresh), and each retry logs a line naming its
// run; the attempts write to one pair of output buffers, since a refused start runs no child.
// Start must return an error only from a start that left no child running, as the next attempt
// starts a fresh one.
// A launcher with a roles directory opts in outside a microVM: it runs the install in the pod's PID namespace
// while roles' nested PID namespaces can hold a process group whose number gVisor gives the child,
// and gVisor then refuses the child its own group.
type ServedInstall struct {
	Dir                 string
	BuildDir            string
	Tag                 string
	Body                []byte
	Log                 func(format string, args ...any)
	Start               procgroup.Starter
	FreshOnGroupRefusal bool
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
	help, err := verifyServed(ctx, in, filepath.Join(private, checkName), root)
	if err != nil {
		return "", err
	}
	bytecode := ""
	if strings.Contains(help, "--build-bytecode") {
		built, pair, err := buildServedBytecode(ctx, in, private, root)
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

func verifyServed(ctx context.Context, in ServedInstall, check, dir string) (string, error) {
	_, stdout, stderr, ran := in.runCheck(ctx, check, dir, "--help")
	runErr := procgroup.Err(ran)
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

func buildServedBytecode(ctx context.Context, in ServedInstall, built, dir string) (string, *heldBytecode, error) {
	cmd, stdout, stderr, runErr := in.runCheck(ctx, filepath.Join(built, checkName), dir, "--build-bytecode")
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

func (in ServedInstall) runCheck(ctx context.Context, check, dir, arg string) (*exec.Cmd, *strings.Builder, *strings.Builder, error) {
	var stdout, stderr strings.Builder
	build := func() *exec.Cmd { return privateCheckCommand(ctx, check, dir, arg, &stdout, &stderr) }
	if !in.FreshOnGroupRefusal {
		cmd := build()
		return cmd, &stdout, &stderr, procgroup.Run(cmd, in.Start)
	}
	retrying := func(refused error) { in.logf("the served check's %s run: %v", arg, refused) }
	cmd, done, err := procgroup.StartFresh(build, in.Start, retrying)
	if err != nil {
		return cmd, &stdout, &stderr, err
	}
	defer done()
	return cmd, &stdout, &stderr, cmd.Wait()
}

func privateCheckCommand(ctx context.Context, check, dir, arg string, stdout, stderr io.Writer) *exec.Cmd {
	cmd := exec.CommandContext(ctx, check, arg)
	procgroup.Configure(cmd)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir}
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd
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
