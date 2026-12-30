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
	"syscall"
	"time"
)

var ciFileRepo = regexp.MustCompile(`^[a-zA-Z0-9-]+/[a-zA-Z0-9_.-]+$`)
var ciFileID = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

const ciFileNotSent = -1

func checkCIFileBudget(root, owner string, stderr io.Writer) error {
	owner = strings.ToLower(owner)
	if owner == "" || !ciFileRepo.MatchString(owner+"/repo") {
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
		return fmt.Errorf("legion ci-file: GitHub budget for %s is held until %s", owner, time.Unix(latest, 0).UTC().Format(time.RFC3339))
	}
	return nil
}

func readCIFile(ctx context.Context, root string, args []string, stdout, stderr io.Writer, fetch func(context.Context, []string, io.Writer, io.Writer) int) int {
	if len(args) != 3 || !ciFileRepo.MatchString(args[1]) || !ciFileID.MatchString(args[2]) {
		return ciFileUsage(stderr)
	}
	kind, repo, id := args[0], args[1], args[2]
	owner, name, _ := strings.Cut(repo, "/")
	if name == "." || name == ".." {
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
	owner, name = strings.ToLower(owner), strings.ToLower(name)
	dir := filepath.Join(root, owner, name)
	for _, path := range []string{root, filepath.Join(root, owner), dir} {
		if err := ciFileDirectory(path); err != nil {
			return ciFileUnknown(stderr, err)
		}
	}
	copyPath := filepath.Join(dir, nameOnDisk)
	claim := copyPath + ".claim"
	if done, err := copyCIFile(copyPath, stdout); done {
		return ciFileUnknown(stderr, err)
	}
	if err := ctx.Err(); err != nil {
		return ciFileUnknown(stderr, err)
	}
	if err := os.Mkdir(claim, 0o700); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return ciFileUnknown(stderr, err)
		}
		return waitForCIFile(ctx, copyPath, claim, stdout, stderr)
	}
	if done, err := copyCIFile(copyPath, stdout); done {
		return ciFileUnknown(stderr, err)
	}
	return downloadCIFile(ctx, copyPath, claim, download, stdout, stderr, fetch)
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
	return checkCIFileDirectory(path)
}

func checkCIFileDirectory(path string) error {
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
	if err := checkCIFileDirectory(claim); err != nil {
		return ciFileUnknown(stderr, err)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if done, err := copyCIFile(copyPath, stdout); done {
			return ciFileUnknown(stderr, err)
		}
		if status, err := ciFileFailure(claim, stderr); status != 0 || !errors.Is(err, os.ErrNotExist) {
			if done, err := copyCIFile(copyPath, stdout); done {
				return ciFileUnknown(stderr, err)
			}
			if err != nil {
				return ciFileUnknown(stderr, err)
			}
			return status
		}
		if err := checkCIFileDirectory(claim); err != nil {
			if done, err := copyCIFile(copyPath, stdout); done {
				return ciFileUnknown(stderr, err)
			}
			return ciFileUnknown(stderr, err)
		}
		select {
		case <-ctx.Done():
			if done, err := copyCIFile(copyPath, stdout); done {
				return ciFileUnknown(stderr, err)
			}
			return ciFileUnknown(stderr, ctx.Err())
		case <-tick.C:
		}
	}
}

func ciFileFailure(claim string, stderr io.Writer) (int, error) {
	file, err := openCIFile(filepath.Join(claim, "error"))
	if err != nil {
		return 0, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 4096))
	if err != nil {
		return 0, err
	}
	text := strings.TrimSpace(string(data))
	if status, err := strconv.Atoi(text); err == nil && status > 0 && status <= 255 {
		fmt.Fprintf(stderr, "legion ci-file: previous download exited with status %d\n", status)
		return status, nil
	}
	return 0, fmt.Errorf("previous download failed: %s", text)
}

func downloadCIFile(ctx context.Context, copyPath, claim string, args []string, stdout, stderr io.Writer, fetch func(context.Context, []string, io.Writer, io.Writer) int) int {
	file, err := os.CreateTemp(claim, "download-*")
	if err != nil {
		if removeErr := os.Remove(claim); removeErr != nil {
			ciFileUnknown(stderr, removeErr)
		}
		return ciFileUnknown(stderr, err)
	}
	temp := file.Name()
	defer os.Remove(temp)
	status := fetch(ctx, args, file, stderr)
	closeErr := file.Close()
	if status == ciFileNotSent {
		if err := os.Remove(temp); err != nil {
			return ciFileUnknown(stderr, err)
		}
		if err := os.Remove(claim); err != nil {
			return ciFileUnknown(stderr, err)
		}
		return 1
	}
	if status == 0 && closeErr == nil {
		if err := os.Rename(temp, copyPath); err == nil {
			_, err := copyCIFile(copyPath, stdout)
			return ciFileUnknown(stderr, err)
		} else {
			closeErr = err
		}
	}
	if status == 0 {
		status = ciFileUnknown(stderr, closeErr)
	}
	if err := os.WriteFile(temp, []byte(strconv.Itoa(status)+"\n"), 0o600); err == nil {
		err = os.Rename(temp, filepath.Join(claim, "error"))
		if err != nil {
			ciFileUnknown(stderr, err)
		}
	} else {
		ciFileUnknown(stderr, err)
	}
	return status
}
