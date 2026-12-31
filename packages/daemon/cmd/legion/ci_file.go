package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
)

var ciFileID = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

const ciFileWait = 5 * time.Minute

type ciFileResult struct {
	status     int
	budgetHold error
}

var errCIFileBudgetHold = errors.New("legion ci-file: GitHub budget")

const ciFileDiagnosticLimit = 4096

type ciFileFetch func(context.Context, []string, io.Writer, io.Writer) ciFileResult

func checkCIFileBudget(root, owner string, stderr io.Writer) error {
	owner = strings.ToLower(owner)
	if !ghconfig.IsOwner(owner) {
		return fmt.Errorf("legion ci-file: cannot identify the GitHub owner for the budget check")
	}
	dir := filepath.Join(root, "wait-until.d", owner)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var latest int64
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		file, err := openCIFile(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		data, err := io.ReadAll(io.LimitReader(file, 32))
		file.Close()
		if err != nil {
			return err
		}
		text := strings.TrimSpace(string(data))
		seconds, err := strconv.ParseInt(text, 10, 64)
		if err != nil || seconds < 0 || seconds > 9999999999 {
			fmt.Fprintf(stderr, "legion ci-file: invalid GitHub wait time in %s: %q\n", path, text)
			continue
		}
		latest = max(latest, seconds)
	}
	if latest > time.Now().Unix() {
		return fmt.Errorf("%w for %s is held until %s", errCIFileBudgetHold, owner, time.Unix(latest, 0).UTC().Format(time.RFC3339))
	}
	return nil
}

func readCIFile(ctx context.Context, root string, args []string, stdout, stderr io.Writer, fetch ciFileFetch) int {
	if len(args) != 3 || !ciFileID.MatchString(args[2]) {
		return ciFileUsage(stderr)
	}
	kind, repo, id := args[0], args[1], args[2]
	requested, err := ghrepo.Parse("download repository", repo)
	if err != nil {
		return ciFileUsage(stderr)
	}
	var nameOnDisk string
	var download []string
	switch kind {
	case "artifact-zip":
		nameOnDisk = "artifact-" + id + ".zip"
		download = []string{"api", "repos/" + repo + "/actions/artifacts/" + id + "/zip"}
	case "job-log":
		nameOnDisk = "job-" + id + ".log"
		download = []string{"api", "--allow-escape-sequences", "repos/" + repo + "/actions/jobs/" + id + "/logs"}
	default:
		return ciFileUsage(stderr)
	}
	selected, err := selectCIFile(ctx, root, requested, nameOnDisk)
	if err != nil {
		return ciFileUnknown(stderr, err)
	}
	if selected.file != nil {
		defer selected.file.Close()
		_, err := io.Copy(stdout, selected.file)
		return ciFileUnknown(stderr, err)
	}
	claim := selected.path + ".claim"
	if selected.wait {
		return waitForCIFile(ctx, selected.path, claim, stdout, stderr)
	}
	return downloadCIFile(ctx, selected.path, claim, download, stdout, stderr, fetch)
}

type ciFileSelection struct {
	path string
	file *os.File
	wait bool
}

func selectCIFile(ctx context.Context, root string, requested ghrepo.Repository, nameOnDisk string) (ciFileSelection, error) {
	if err := ciFileDirectory(root); err != nil {
		return ciFileSelection{}, err
	}
	dir, err := ciFileRepoDir(root, requested)
	if err != nil {
		return ciFileSelection{}, err
	}
	path := filepath.Join(dir, nameOnDisk)
	if file, err := openCIFile(path); err == nil {
		return ciFileSelection{path: path, file: file}, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return ciFileSelection{}, err
	}
	if err := ctx.Err(); err != nil {
		return ciFileSelection{}, err
	}
	claim := path + ".claim"
	if err := os.Mkdir(claim, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ciFileSelection{path: path, wait: true}, nil
		}
		return ciFileSelection{}, err
	}
	file, err := openCIFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return ciFileSelection{}, errors.Join(err, recordCIFileError(claim, err.Error()))
	}
	return ciFileSelection{path: path, file: file}, nil
}

func ciFileRepoDir(root string, repo ghrepo.Repository) (string, error) {
	owner := filepath.Join(root, repo.Owner())
	if err := ciFileDirectory(owner); err != nil {
		return "", err
	}
	dir := filepath.Join(owner, repo.Name())
	return dir, ciFileDirectory(dir)
}

func ciFileUsage(stderr io.Writer) int {
	fmt.Fprintln(stderr, "usage: legion ci-file <job-log|artifact-zip> <owner/repo> <id>")
	return 2
}

func ciFileUnknown(stderr io.Writer, err error) int {
	if err == nil {
		return 0
	}
	fmt.Fprintf(stderr, "legion ci-file: download status unknown: %v\n", err)
	return 1
}

func ciFileDirectory(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || stat.Uid != uint32(os.Getuid()) || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("unsafe download directory %q", path)
	}
	return nil
}

func openCIFile(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		file.Close()
		return nil, fmt.Errorf("download copy %q is not a regular file", path)
	}
	return file, nil
}

func copyCIFile(path string, out io.Writer) (bool, error) {
	file, err := openCIFile(path)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist), err
	}
	defer file.Close()
	_, err = io.Copy(out, file)
	return true, err
}

func waitForCIFile(ctx context.Context, copyPath, claim string, stdout, stderr io.Writer) int {
	deadline := time.Now().Add(ciFileWait)
	if info, err := os.Lstat(claim); err == nil && info.ModTime().Add(ciFileWait).Before(deadline) {
		deadline = info.ModTime().Add(ciFileWait)
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if done, err := copyCIFile(copyPath, stdout); done {
			return ciFileUnknown(stderr, err)
		}
		if status, err := ciFileFailure(claim, stderr); status != 0 || !errors.Is(err, os.ErrNotExist) {
			if err != nil {
				return ciFileUnknown(stderr, err)
			}
			return status
		}
		if !time.Now().Before(deadline) {
			if err := recordCIFileError(claim, "timeout"); err != nil {
				return ciFileUnknown(stderr, err)
			}
			return ciFileUnknown(stderr, errCIFileTimeout)
		}
		select {
		case <-ctx.Done():
			return ciFileUnknown(stderr, ctx.Err())
		case <-tick.C:
		}
	}
}

var errCIFileTimeout = errors.New("timed out waiting for the download")

func ciFileFailure(claim string, stderr io.Writer) (int, error) {
	file, err := openCIFile(filepath.Join(claim, "error"))
	if err != nil {
		return 0, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, ciFileDiagnosticLimit+4))
	if err != nil {
		return 0, err
	}
	text := strings.TrimSpace(string(data))
	if text == "timeout" {
		return 0, errCIFileTimeout
	}
	code, reason, _ := strings.Cut(text, "\n")
	if status, err := strconv.Atoi(code); err == nil && status > 0 && status <= 255 {
		fmt.Fprintf(stderr, "legion ci-file: previous download exited with status %d\n", status)
		if reason != "" {
			fmt.Fprintln(stderr, reason)
		}
		return status, nil
	}
	return 0, fmt.Errorf("previous download failed: %s", text)
}

type ciFileDiagnostic struct {
	mu   sync.Mutex
	data []byte
	cut  bool
}

func (d *ciFileDiagnostic) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := min(len(p), ciFileDiagnosticLimit-len(d.data))
	d.data = append(d.data, p[:n]...)
	d.cut = d.cut || n < len(p)
	return len(p), nil
}

func (d *ciFileDiagnostic) text() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return strings.TrimSpace(redact.Read(string(d.data), d.cut))
}

func downloadCIFile(ctx context.Context, copyPath, claim string, args []string, stdout, stderr io.Writer, fetch ciFileFetch) int {
	file, err := os.CreateTemp(claim, "download-*")
	if err != nil {
		return ciFileUnknown(stderr, errors.Join(err, recordCIFileError(claim, err.Error())))
	}
	temp := file.Name()
	defer os.Remove(temp)
	var diagnostic ciFileDiagnostic
	result := fetch(ctx, args, file, io.MultiWriter(redact.Writer(stderr), &diagnostic))
	closeErr := file.Close()
	status := result.status
	if result.budgetHold != nil {
		// No request was sent, so the next read after the hold may download.
		if err := os.RemoveAll(claim); err != nil {
			ciFileUnknown(stderr, err)
		}
		return status
	}
	if status == 0 && closeErr == nil {
		if closeErr = os.Rename(temp, copyPath); closeErr == nil {
			_, err := copyCIFile(copyPath, stdout)
			return ciFileUnknown(stderr, err)
		}
	}
	reason := diagnostic.text()
	if status == 0 {
		status = ciFileUnknown(stderr, closeErr)
		reason = closeErr.Error()
	}
	if err := recordCIFileError(claim, strconv.Itoa(status)+"\n"+reason); err != nil {
		ciFileUnknown(stderr, err)
	}
	return status
}

func recordCIFileError(claim, reason string) error {
	return ghReplaceFile(filepath.Join(claim, "error"), ".error-", []byte(reason+"\n"))
}
