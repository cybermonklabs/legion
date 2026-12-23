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

// InstallDir is the one directory a pod's copy of the shared public leak check lives in. The
// daemon reads the check from its repository and pushes it to the pod's launcher, which installs
// it here once for the pod, before any role starts (InstallServed); each role's shim only reads
// the install (Installed) and refuses to start an agent where it is not the pin's. It is under the
// issue's scratch, `/legion/scratch` (internal/runtime/sandbox's scratchRoot): the roles of a pod
// share that scratch — TMPDIR, the cache home and the data home sit directly under it and every
// role is told the same one — so one install serves all the pod's roles, and it dies with the pod,
// as a copy of a check that publishes often should. The directory is this package's constant rather
// than the runtime's because the install writes it and the runtime names it
// (sandbox.mainEnvironment sets PUBLIC_LEAK_CHECK to InstalledCheck): one string, so the path a
// role is told and the path the install writes cannot drift.
const InstallDir = "/legion/scratch/leak-check"

// InstalledCheck is the check inside that directory — the launcher, with the python file it runs
// and the fixtures beside it — which is what PUBLIC_LEAK_CHECK names in every role's container and
// so the first place Resolve looks.
const InstalledCheck = InstallDir + "/" + checkName

const tagFile = ".installed-tag"

// TagVariable is the name of the pin the worker image carries (`ENV LEGION_LEAK_CHECK_TAG`,
// packages/daemon/docker/worker.Dockerfile, from its `ARG LEAK_CHECK_TAG`): the tag of the check's
// repository this pod runs. The pod's launcher reads it from its own environment and names it to
// the daemon, which serves that tag; each role's shim reads it from its own and starts no agent
// unless the install is of it (Installed). So the version lives in the Dockerfile alone and this
// package holds no second copy of it.
const TagVariable = "LEGION_LEAK_CHECK_TAG"

const checkDirectory = "leak-check"

const installWhat = "the pod's install of the shared public leak check"

const installBound = 5 * time.Minute

const (
	maxTarballBytes = 256 << 20
	maxPackedBytes  = 16 << 20
)

var errOverLimit = errors.New("over the read limit")

// PackTarballManifest reads a GitHub tarball of the check's repository (gzip, then tar), and
// answers its leak-check directory alone, packed into a new gzipped tarball whose member paths are
// the directory's own — no repository prefix and no leading `leak-check/` — with each file's bytes
// and mode as the tarball has them, and the manifest digest (Manifest) of the exact bytes of the
// manifest files it packs. That body is what the daemon serves to a pod's launcher
// (InstallServed). Each manifest file streams through its sha256 as it is written into the body,
// so the source need not unpack or copy the body it already holds.
//
// It refuses a member of that directory that is neither a directory nor a regular file, a member
// whose path does not stay inside it, a tarball with no such directory, one whose directory holds
// no regular file or misses a file of the manifest, a manifest file past manifestFileLimit or
// there twice, a tarball over maxTarballBytes and a directory that packs over maxPackedBytes.
// Each error is a predicate of the tarball, written to follow
// `the tarball of <the repository> at <tag> ` in the cause sentence the daemon builds of it
// (Cause), and comes with no body and no digest.
func PackTarballManifest(r io.Reader) ([]byte, string, error) {
	in := &io.LimitedReader{R: r, N: maxTarballBytes + 1}
	out := &cappedBuffer{left: maxPackedBytes}
	sums := make(map[string][sha256.Size]byte, len(ManifestFiles))
	files, found, err := pack(in, out, sums)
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
	digest, err := manifestFromSHA256(func(name string) ([sha256.Size]byte, error) {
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

func isManifestFile(name string) bool {
	for _, manifest := range ManifestFiles {
		if name == manifest {
			return true
		}
	}
	return false
}

func pack(r io.Reader, w io.Writer, sums map[string][sha256.Size]byte) (files int, found bool, err error) {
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
			manifest := isManifestFile(rel)
			if manifest {
				if header.Size > manifestFileLimit {
					return 0, false, fmt.Errorf("holds the manifest file %q, which is over the %d MiB read limit", rel, manifestFileLimit>>20)
				}
				if _, twice := sums[rel]; twice {
					return 0, false, fmt.Errorf("holds the manifest file %q more than once", rel)
				}
			}
			err = packed.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: rel, Mode: mode, Size: header.Size, ModTime: header.ModTime})
			if err == nil {
				if !manifest {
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

// ServedInstall is what InstallServed installs: the body the daemon served
// (PackTarballManifest's), the tag it is of, where it goes, and where the check is run.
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

// InstallServed installs the check the daemon served into in.Dir, and answers the bytecode pair
// the install built (BytecodeCheckerVar's value, `<cache tag>:<digest>`), "" where it built none.
// The pod's launcher runs it once for the pod, before any role starts, and tells every role it
// then starts that pair (internal/launcher's bytecodeCheckerEnv); every role's shim then reads the
// install (Installed). A caller that guards gh calls of its own outside a pod may run it the same
// way, into a directory of its own (in.Dir), running the check in another (in.BuildDir).
//
// The steps are in this order, and the order is the point:
//
//  1. the unpack into a staging directory beside the final one, never into it;
//  2. the tag, written into the staging copy, so the rename lands the check and the record of
//     which pin it is in one step;
//  3. the verification, run on a copy of the served body of the install's own, unpacked under
//     in.BuildDir (verifyServed), so a check that does not answer never becomes the check this
//     pod writes with;
//  4. the bytecode, where that copy's --help names --build-bytecode: built on that same copy
//     (buildServedBytecode), and those very bytes then written into the staging copy over
//     whatever is at its __pycache__ (placeBytecode), so the pair lands with the module it was
//     built from and no role finds the module without the pair the launcher tells it;
//  5. whatever the directory held moved aside, the staging copy renamed into place — atomic within
//     the directory's own filesystem — and what was moved aside removed.
//
// Nothing in the staging copy is run: the install only writes it (ServedInstall.BuildDir says
// why). A pair a role puts into the staging copy before step 4 is replaced, and a pair or a
// launcher a role leaves in the landed install is refused by every role, since the install's
// digests are then not the ones it is told (Installed, Guard.sharedCheck).
//
// Every failure leaves the directory as it was, the staging directory removed and nothing left
// under in.BuildDir, and answers no pair. Each error is the pod's own sentence of what happened,
// which the launcher hands the daemon as the cause (Cause). The whole install runs under
// installBound.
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

// Installed is the path of the check the pod's launcher installed for the pin in env, which a
// role's shim reads before it starts anything that writes (shim.spawnOnce). dir is the install's
// directory; empty is InstallDir.
//
// With no pin in env it reads nothing, answers "" and succeeds. That is the tmux runtime: a
// pane's shim is started by the same command but from a machine's own environment, which carries
// no LEGION_LEAK_CHECK_TAG, and an operator's machine carries the check through the check's own
// installer rather than through a copy Legion puts into a developer's home. Where such a machine
// carries none under a deployment that names a check (CheckerVar), every entry point of this
// package refuses with a setup failure naming the missing check, which is the right answer on a
// machine that writes to public repositories with no check.
//
// With a pin but no CheckerVar in env it reads nothing either, answers "" and succeeds: the
// worker image carries its pin whatever the deployment runs, and a deployment that names no
// shared leak check (Setting.Configured) has the daemon push none to the pod's launcher and tells
// its roles no CheckerVar, so the role starts without one.
//
// With a pin and CheckerVar it answers a *SetupFailure, naming the pin and what the install holds,
// each as shownText shows it, where the check is absent, where its tag file cannot be read (naming
// why), where the install records no tag, where it records another tag, and where the install's
// manifest digest (readHeldCheck: the launcher script, the program, the must-pass lines and the
// README) is not the deployment's or cannot be read: a role whose check is not the pin's, or not
// the one the deployment named by its manifest digest (Setting.ManifestSHA256), runs no agent.
// Where env also names the pair the pod's launcher built (BytecodeCheckerVar), the install must
// hold that pair, built from the program the manifest digest just held (readHeldBytecode), or the
// answer is a *SetupFailure naming why: a role whose pair is missing, or one another role wrote
// or changed, runs no agent, before its first guarded call. The reason a refused tag file gives is
// rolefile's own sentence, which names the tag file's path as written, and not as shownText shows
// it.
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
	held, err := readHeldCheck(check)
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
