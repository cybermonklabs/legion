package workspace

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

const (
	witnessWorkspaceRecovery = "legion-stale-witness-"
	witnessManifest          = "manifest.json"
)

type checkoutWitness struct {
	copy  staleWorkspace
	jj    *os.File
	name  string
	fd    int
	nonce string
	files []witnessedFile
}

type witnessedFile struct {
	Path            []byte
	Identity, Moved string
}

type witnessRecord struct {
	Nonce string
	Files []witnessedFile
}

func (copy staleWorkspace) runCheckout(jj *os.File, nonce string, argv []string) error {
	witness, err := copy.witnessCheckout(jj, nonce)
	if err != nil {
		return err
	}
	_, err = RunCheckedIn(copy.ctx, copy.run, copy.ws, argv)
	if kept := witness.preserve(); kept != nil {
		return errors.Join(err, kept, unix.Close(witness.fd))
	}
	return errors.Join(err, witness.close())
}

func (copy staleWorkspace) witnessCheckout(jj *os.File, nonce string) (*checkoutWitness, error) {
	name := witnessWorkspaceRecovery + rand.Text()
	if err := rolefile.Mkdirat(int(jj.Fd()), name, 0o700); err != nil {
		return nil, err
	}
	fd, err := rolefile.OpenDirectory(int(jj.Fd()), name, filepath.Join(jj.Name(), name))
	if err != nil {
		return nil, errors.Join(err, rolefile.RemoveTreeAt(int(jj.Fd()), jj.Name(), name))
	}
	witness := &checkoutWitness{copy: copy, jj: jj, name: name, fd: fd, nonce: nonce}
	root, err := rolefile.OpenDirectory(unix.AT_FDCWD, copy.ws.Dir, copy.ws.Dir)
	if err != nil {
		return nil, errors.Join(err, witness.close())
	}
	err = witness.hold(root, "")
	rolefile.CloseWalked(root)
	if err == nil {
		err = witness.record()
	}
	if err != nil {
		return nil, errors.Join(err, witness.close())
	}
	return witness, nil
}

func (witness *checkoutWitness) record() error {
	body, err := json.Marshal(witnessRecord{Nonce: witness.nonce, Files: witness.files})
	if err != nil {
		return err
	}
	fd, err := rolefile.Openat(witness.fd, witnessManifest, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), filepath.Join(witness.jj.Name(), witness.name, witnessManifest))
	_, err = file.Write(body)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	return errors.Join(unix.Fsync(witness.fd), witness.jj.Sync())
}

func (witness *checkoutWitness) hold(dirfd int, dir string) error {
	if err := witness.copy.ctx.Err(); err != nil {
		return err
	}
	names, err := rolefile.ReadNamesAt(dirfd, ".", filepath.Join(witness.copy.ws.Dir, dir))
	if err != nil {
		return nil
	}
	for _, name := range names {
		if name == ".jj" || name == ".git" {
			continue
		}
		path := filepath.Join(dir, name)
		var stat unix.Stat_t
		if err := unix.Fstatat(dirfd, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			continue
		}
		switch stat.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			child, err := rolefile.OpenDirectory(dirfd, name, filepath.Join(witness.copy.ws.Dir, path))
			if err != nil {
				continue
			}
			err = witness.hold(child, path)
			rolefile.CloseWalked(child)
			if err != nil {
				return err
			}
		case unix.S_IFREG:
			held := strconv.Itoa(len(witness.files))
			if err := unix.Linkat(dirfd, name, witness.fd, held, 0); err != nil {
				continue
			}
			witness.files = append(witness.files, witnessedFile{Path: []byte(path), Identity: replayIdentity(&stat), Moved: replayMovedIdentity(&stat)})
		}
	}
	return nil
}

func (witness *checkoutWitness) preserve() error {
	var late []int
	for index, file := range witness.files {
		var held unix.Stat_t
		if err := unix.Fstatat(witness.fd, strconv.Itoa(index), &held, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			continue
		}
		if replayMovedIdentity(&held) == file.Moved {
			continue
		}
		live, err := replayPathStat(witness.copy.ws.Dir, string(file.Path))
		if err == nil && live != nil && live.Dev == held.Dev && live.Ino == held.Ino {
			continue
		}
		late = append(late, index)
	}
	if len(late) == 0 {
		return nil
	}
	return witness.archive(late)
}

func (witness *checkoutWitness) archive(late []int) error {
	snapshot := ""
	if witness.nonce != "" {
		found, err := witness.copy.taggedSnapshot(witness.nonce)
		if err == nil {
			snapshot = found
		}
	}
	staged := stagedReplay{Atomic: true}
	var kept []int
	for _, index := range late {
		file := witness.files[index]
		recorded, digest, _ := witness.copy.recordedContent(snapshot, string(file.Path))
		if recorded != "" {
			if written, err := witness.written(index); err == nil && written == recorded {
				continue
			}
		}
		kept = append(kept, index)
		staged.Files = append(staged.Files, stagedReplayFile{
			Path: file.Path, Preimage: file.Identity, MovedPreimage: file.Moved, Digest: digest,
		})
	}
	if len(kept) == 0 {
		return nil
	}
	temp, err := os.MkdirTemp(witness.jj.Name(), witnessWorkspaceRecovery+"staging-")
	if err != nil {
		return err
	}
	staging := filepath.Base(temp)
	defer func() { _ = rolefile.RemoveTreeAt(int(witness.jj.Fd()), witness.jj.Name(), staging) }()
	if err := os.Mkdir(filepath.Join(temp, "removed"), 0o700); err != nil {
		return err
	}
	for position, index := range kept {
		held, archived := strconv.Itoa(index), filepath.Join(temp, "removed", strconv.Itoa(position))
		if err := unix.Linkat(witness.fd, held, unix.AT_FDCWD, archived, 0); err != nil {
			return &os.LinkError{Op: "retain a write that raced the checkout", Old: string(witness.files[index].Path), New: archived, Err: err}
		}
	}
	manifest, err := json.Marshal(staged)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(temp, "replay.json"), manifest, 0o600); err != nil {
		return err
	}
	if err := syncReplayTree(temp); err != nil {
		return err
	}
	prefix := replayWorkspaceRecovery
	if witness.nonce != "" {
		prefix += witness.nonce + "-"
	}
	name := prefix + "checkout-" + rand.Text()
	if err := rolefile.RenameNoReplace(int(witness.jj.Fd()), staging, name); err != nil {
		return err
	}
	marker := workspaceArchivePrefix + strings.TrimPrefix(name, replayWorkspaceRecovery)
	if err := writeRecoveryFile(witness.jj, marker, name+"\n"); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

func (witness *checkoutWitness) written(index int) (string, error) {
	held := filepath.Join(witness.jj.Name(), witness.name)
	result, err := witness.copy.recoveryGit(held, "", 0, "hash-object", "--no-filters", "--", strconv.Itoa(index))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(result.Stdout), nil
}

func (witness *checkoutWitness) close() error {
	err := unix.Close(witness.fd)
	return errors.Join(err, rolefile.RemoveTreeAt(int(witness.jj.Fd()), witness.jj.Name(), witness.name))
}

func (copy staleWorkspace) settleWitnesses(jj *os.File) error {
	names, err := rolefile.ReadNamesAt(int(jj.Fd()), ".", jj.Name())
	if err != nil {
		return err
	}
	for _, name := range names {
		if !strings.HasPrefix(name, witnessWorkspaceRecovery) {
			continue
		}
		witness, err := copy.reopenWitness(jj, name)
		if err != nil {
			return err
		}
		if witness == nil {
			if err := rolefile.RemoveTreeAt(int(jj.Fd()), jj.Name(), name); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			continue
		}
		if err := witness.preserve(); err != nil {
			return errors.Join(err, unix.Close(witness.fd))
		}
		if err := witness.close(); err != nil {
			return err
		}
	}
	return nil
}

func (copy staleWorkspace) reopenWitness(jj *os.File, name string) (*checkoutWitness, error) {
	fd, err := rolefile.OpenDirectory(int(jj.Fd()), name, filepath.Join(jj.Name(), name))
	if err != nil {
		return nil, nil
	}
	manifest, err := rolefile.Openat(fd, witnessManifest, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		_ = unix.Close(fd)
		if errors.Is(err, unix.ENOENT) {
			return nil, nil
		}
		return nil, &fs.PathError{Op: "open", Path: filepath.Join(jj.Name(), name, witnessManifest), Err: err}
	}
	file := os.NewFile(uintptr(manifest), filepath.Join(jj.Name(), name, witnessManifest))
	var record witnessRecord
	decoded := json.NewDecoder(file).Decode(&record)
	if err := file.Close(); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	if decoded != nil {
		_ = unix.Close(fd)
		return nil, nil
	}
	return &checkoutWitness{copy: copy, jj: jj, name: name, fd: fd, nonce: record.Nonce, files: record.Files}, nil
}

func (copy staleWorkspace) taggedSnapshot(nonce string) (string, error) {
	template := fmt.Sprintf(`if(description == "snapshot working copy" && attributes.contains(%q), id ++ "\n")`, nonce)
	snapshots, err := copy.read("op", "log", "--no-graph", "-T", template)
	if err != nil {
		return "", err
	}
	found := OutputLines(snapshots)
	if len(found) == 0 || !operationIDPattern.MatchString(found[0]) {
		return "", nil
	}
	return copy.commitAt(found[0])
}

func (copy staleWorkspace) recordedContent(commit, path string) (blob, digest string, err error) {
	if commit == "" {
		return "", "", nil
	}
	listed, err := copy.recoveryGit(copy.ws.Dir, "", recoveryPatchLimit, "--literal-pathspecs", "ls-tree", "-z", commit, "--", path)
	if err != nil {
		return "", "", err
	}
	entry, _, found := strings.Cut(string(listed.stdoutBytes), "\x00")
	fields := strings.Fields(entry)
	if !found || len(fields) < 3 || fields[1] != "blob" || !commitid.Valid(fields[2]) {
		return "", "", nil
	}
	blob = fields[2]
	body, err := copy.recoveryGit(copy.ws.Dir, "", recoveryPatchLimit, "cat-file", "blob", blob)
	if err != nil {
		return blob, "", nil
	}
	return blob, fmt.Sprintf("%x", sha256.Sum256(body.stdoutBytes)), nil
}
