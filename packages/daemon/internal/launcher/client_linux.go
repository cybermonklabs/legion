//go:build linux

package launcher

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// RunClient implements the image wrappers. Fetching an artifact never runs it.
func RunClient(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) < 2 || (args[0] != "omp" && args[0] != "claude") || (args[1] != "--" && !(args[1] == "--fetch" && len(args) == 2)) {
		return errors.New("expected {omp|claude} {--fetch|-- [args...]}")
	}
	env := os.Environ()
	h, err := selectedHarness(args[0], env)
	if err != nil {
		return err
	}
	if h.Tool == "" {
		if args[0] != "omp" {
			return errors.New("select the Claude Code version and executable SHA-256")
		}
		installed, err := imageHarness(harnessDefaults, "omp")
		if err != nil {
			return err
		}
		h = *installed
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if args[1] == "--fetch" {
		if err := checkImageMinimum(harnessDefaults, h); err != nil {
			return err
		}
		path, err := fetchClient(ctx, h, env, stderr)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, path)
		return err
	}
	var client *os.File
	if given, ok := os.LookupEnv(shimwire.PreparedHarnessFDVariable); ok {
		fd, err := strconv.Atoi(given)
		if err != nil || fd < 3 {
			return errors.New("invalid prepared executable descriptor")
		}
		client, err = preparedClient(fd, h)
		if err != nil {
			return err
		}
		env = shimwire.WithoutEnv(env, shimwire.PreparedHarnessFDVariable)
	} else {
		client, _, err = prepareClient(ctx, h, env, stderr, harnessDefaults, verifyClient)
		if err != nil {
			return err
		}
	}
	defer client.Close()
	if h.Tool == "claude" {
		env = append(shimwire.WithoutEnv(env, "DISABLE_AUTOUPDATER"), "DISABLE_AUTOUPDATER=1")
	}
	unix.CloseOnExec(int(client.Fd()))
	fmt.Fprintf(stderr, "legion: executing %s %s, executable SHA-256 %s\n", h.Tool, h.Version, h.SHA256)
	return unix.Exec(fmt.Sprintf("/proc/self/fd/%d", client.Fd()), append([]string{h.Tool}, args[2:]...), env)
}

func checkMinimum(h shimwire.HarnessIdentity, minimum string) error {
	floor := h
	floor.Version = minimum
	if err := floor.Validate(); err != nil {
		return fmt.Errorf("invalid image minimum: %w", err)
	}
	// Validated components have no leading zero. Compare by width first so
	// decimal components and the fixed-width build stamp need no integer cast.
	actual, stampA, _ := strings.Cut(h.Version, "-")
	required, stampB, _ := strings.Cut(minimum, "-")
	for range 3 {
		var a, b string
		a, actual, _ = strings.Cut(actual, ".")
		b, required, _ = strings.Cut(required, ".")
		if order := cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b)); order != 0 {
			if order > 0 {
				return nil
			}
			return fmt.Errorf("%s %s is below the worker minimum %s", h.Tool, h.Version, minimum)
		}
	}
	if stampA < stampB {
		return fmt.Errorf("%s %s is below the worker minimum %s", h.Tool, h.Version, minimum)
	}
	return nil
}

func (m *manager) prepareClient(ctx context.Context, h shimwire.HarnessIdentity, env []string, stderr io.Writer) (*os.File, os.FileInfo, error) {
	check := verifyClient
	if m.namespaced {
		check = m.verifyIsolatedClient
	}
	return prepareClient(ctx, h, env, stderr, cmp.Or(m.cfg.harnessDefaults, harnessDefaults), check)
}

func checkImageMinimum(defaults string, h shimwire.HarnessIdentity) error {
	floor, err := os.ReadFile(filepath.Join(defaults, "min-"+h.Tool))
	if err != nil {
		return err
	}
	return checkMinimum(h, strings.TrimSpace(string(floor)))
}

func prepareClient(ctx context.Context, h shimwire.HarnessIdentity, env []string, stderr io.Writer, defaults string, check func(context.Context, *os.File, shimwire.HarnessIdentity) error) (*os.File, os.FileInfo, error) {
	if err := checkImageMinimum(defaults, h); err != nil {
		return nil, nil, err
	}
	path, err := fetchClient(ctx, h, env, stderr)
	if err != nil {
		return nil, nil, err
	}
	client, info, err := sealHarness(path, h.SHA256)
	if err != nil {
		return nil, nil, err
	}
	if err := check(ctx, client, h); err != nil {
		client.Close()
		return nil, nil, err
	}
	return client, info, nil
}

func (m *manager) verifyIsolatedClient(ctx context.Context, file *os.File, h shimwire.HarnessIdentity) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	output := newAnswerBuffer(4096)
	probe, err := newRoleProcess(RoleInitConfig{
		RoleCover: m.cfg.cover(), Role: m.role, Generation: 1, HarnessProbe: true,
		MicroVM: m.cfg.MicroVM, launch: m.cfg.roleInitLaunch,
		Argv: []string{"/proc/self/fd/3", "--version"},
	}, []string{"DISABLE_AUTOUPDATER=1", "PATH=/usr/bin:/bin", shimwire.PreparedHarnessFDVariable + "=" + strconv.Itoa(shimwire.RoleInitHarnessFD)}, output, m.stderr)
	if err != nil {
		return err
	}
	defer probe.status.Close()
	probe.cmd.ExtraFiles = append(probe.cmd.ExtraFiles, file)
	pid, err := m.guard.start(probe.cmd)
	_ = probe.write.Close()
	if err != nil {
		return fmt.Errorf("start the isolated %s version check: %w", h.Tool, err)
	}
	defer m.guard.done(pid)
	var user *os.File
	if m.cfg.MicroVM {
		user, err = holdRoleNamespace(pid)
		if err != nil {
			ended := endUnheldRoleInit(pid)
			_ = probe.cmd.Wait()
			return errors.Join(err, ended)
		}
		defer user.Close()
	}
	stop := context.AfterFunc(ctx, func() { _ = probe.cmd.Process.Kill() })
	waitErr := probe.cmd.Wait()
	stop()
	if user != nil {
		if err := sweepUserNamespace(user); err != nil {
			return err
		}
	}
	raw, err := io.ReadAll(probe.status)
	if err := errors.Join(ctx.Err(), waitErr, err); err != nil {
		return fmt.Errorf("run the isolated %s version check: %w", h.Tool, err)
	}
	if err := checkProbeStatus(h.Tool, raw); err != nil {
		return err
	}
	if output.over() {
		return fmt.Errorf("the isolated %s version exceeds 4096 bytes", h.Tool)
	}
	return checkReportedVersion(h, output.buf.Bytes())
}

func checkProbeStatus(tool string, raw []byte) error {
	status := parseStatus(raw)
	switch {
	case status != nil && status.Signaled():
		return fmt.Errorf("isolated %s version check: signal: %s", tool, status.Signal())
	case status == nil || !status.Exited():
		return fmt.Errorf("isolated %s version check: no valid exit status", tool)
	case status.ExitStatus() != 0:
		return fmt.Errorf("isolated %s version check: exit status %d", tool, status.ExitStatus())
	}
	return nil
}

func verifyClient(ctx context.Context, file *os.File, h shimwire.HarnessIdentity) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/proc/self/fd/3", "--version")
	cmd.ExtraFiles = []*os.File{file}
	cmd.Env = []string{"DISABLE_AUTOUPDATER=1", "PATH=/usr/bin:/bin"}
	cmd.WaitDelay = time.Second
	output, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("run %s --version: %w", h.Tool, err)
	}
	return checkReportedVersion(h, output)
}

func checkReportedVersion(h shimwire.HarnessIdentity, output []byte) error {
	want := h.Version
	if h.Tool == "omp" {
		v, _, _ := strings.Cut(want, "-")
		want = "omp/" + v
	}
	if got := strings.Fields(string(output)); len(got) == 0 || got[0] != want {
		return fmt.Errorf("the selected %s does not report %s", h.Tool, want)
	}
	return nil
}

func preparedClient(fd int, h shimwire.HarnessIdentity) (*os.File, error) {
	const seals = unix.F_SEAL_WRITE | unix.F_SEAL_GROW | unix.F_SEAL_SHRINK | unix.F_SEAL_SEAL
	got, err := unix.FcntlInt(uintptr(fd), unix.F_GET_SEALS, 0)
	if err != nil || got&seals != seals {
		return nil, errors.New("the prepared executable is not sealed")
	}
	file := os.NewFile(uintptr(fd), h.Tool)
	if err := verifyDigest(io.NewSectionReader(file, 0, maxExecutableSize+1), h.SHA256); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func verifyDigest(input io.Reader, want string) error {
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(input, maxExecutableSize+1))
	if err != nil {
		return err
	}
	if n == 0 || n > maxExecutableSize || hex.EncodeToString(hash.Sum(nil)) != want {
		return errors.New("executable does not match the selected SHA-256")
	}
	return nil
}

func fetchClient(ctx context.Context, h shimwire.HarnessIdentity, env []string, stderr io.Writer) (string, error) {
	if err := h.Validate(); err != nil {
		return "", err
	}
	if runtime.GOARCH != "amd64" {
		return "", errors.New("the selected clients require linux/amd64")
	}
	root := shimwire.EnvValue(env, "LEGION_HARNESS_CACHE_DIR")
	if root == "" {
		d, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(d, "legion-harness")
	}
	if !filepath.IsAbs(root) {
		return "", errors.New("client cache must be an absolute path")
	}
	dir := filepath.Join(root, h.Tool, h.Version, h.SHA256)
	path := filepath.Join(dir, h.Tool)
	cached := func() bool {
		fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return false
		}
		f := os.NewFile(uintptr(fd), path)
		defer f.Close()
		info, err := f.Stat()
		return err == nil && info.Mode().IsRegular() && verifyDigest(f, h.SHA256) == nil
	}
	if cached() {
		return path, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	lock, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	var retry *time.Ticker
	for {
		err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return "", err
		}
		if retry == nil {
			retry = time.NewTicker(50 * time.Millisecond)
			defer retry.Stop()
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-retry.C:
		}
	}
	if cached() {
		return path, nil
	}
	artifact, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(artifact.Name())
	defer artifact.Close()
	if err := downloadClient(ctx, h, env, artifact); err != nil {
		return "", err
	}
	if err := artifact.Chmod(0o555); err != nil {
		return "", err
	}
	if err := artifact.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(artifact.Name(), path); err != nil {
		return "", err
	}
	fmt.Fprintf(stderr, "legion: cached %s %s, executable SHA-256 %s\n", h.Tool, h.Version, h.SHA256)
	return path, nil
}

func downloadClient(ctx context.Context, h shimwire.HarnessIdentity, env []string, dst io.Writer) error {
	base := shimwire.EnvValue(env, "LEGION_HARNESS_CACHE_URL")
	path, member := strings.Join([]string{h.Tool, h.Version, h.SHA256}, "/"), ""
	if base == "" {
		base = shimwire.EnvValue(env, "LEGION_HARNESS_"+strings.ToUpper(h.Tool)+"_MIRROR")
		if h.Tool == "omp" {
			base = cmp.Or(base, "https://github.com/cybermonklabs/oh-my-pi/releases/download")
			name := "omp-v" + h.Version + "-linux-x64"
			path, member = "v"+h.Version+"/"+name+".tar.gz", name+"/bin/omp"
		} else {
			base = cmp.Or(base, "https://registry.npmjs.org")
			path, member = "@anthropic-ai/claude-code-linux-x64/-/claude-code-linux-x64-"+h.Version+".tgz", "package/claude"
		}
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && u.Scheme != "http" {
		return errors.New("client source must be an HTTP(S) URL without credentials, query or fragment")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.JoinPath(path).String(), nil)
	if err != nil {
		return err
	}
	client := http.Client{CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 || via[len(via)-1].URL.Scheme == "https" && next.URL.Scheme != "https" {
			return errors.New("unsafe client redirect")
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch %s %s: %s", h.Tool, h.Version, resp.Status)
	}
	var input io.Reader = resp.Body
	if member != "" {
		gz, err := gzip.NewReader(io.LimitReader(resp.Body, maxExecutableSize))
		if err != nil {
			return err
		}
		defer gz.Close()
		archive := tar.NewReader(io.LimitReader(gz, 2*maxExecutableSize))
		for {
			hdr, err := archive.Next()
			if err != nil {
				return fmt.Errorf("read release member %s: %w", member, err)
			}
			if hdr.Name != member {
				continue
			}
			if hdr.Typeflag != tar.TypeReg || hdr.Size <= 0 || hdr.Size > maxExecutableSize {
				return errors.New("client release member is not a bounded regular file")
			}
			input = archive
			break
		}
	}
	return verifyDigest(io.TeeReader(input, dst), h.SHA256)
}
