package codegraphbases

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

func validRetirementFile(file legacyFile) bool {
	if file.Link != retirementLink(file.Name) || file.Size < 0 || len(file.Digest) != sha256.Size*2 {
		return false
	}
	return strings.IndexFunc(file.Digest, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	}) == -1
}

func validRetirementFiles(files []legacyFile) bool {
	return validRetirementFileList(files, validRetirementFile)
}

func validStagedRetirementFiles(files []legacyFile) bool {
	return validRetirementFileList(files, func(file legacyFile) bool {
		return file.Link == retirementLink(file.Name) && file.Size >= 0 && file.Digest == ""
	})
}

func validRetirementFileList(files []legacyFile, valid func(legacyFile) bool) bool {
	if len(files) == 0 || len(files) > len(legacyIndexNames) || files[0].Name != legacyDatabase {
		return false
	}
	last := -1
	for _, file := range files {
		index := slices.Index(legacyIndexNames[:], file.Name)
		if index <= last || !valid(file) {
			return false
		}
		last = index
	}
	return true
}

func checkOpenRetirementFile(dir int, name string, fd int, file legacyFile) error {
	identity, err := openIndexIdentity(dir, name, fd, unix.S_IFREG)
	if err != nil {
		return err
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return err
	}
	if identity != file.Identity || stat.Size != file.Size || stat.Mtim != file.modified {
		return fmt.Errorf("%w: legacy entry %q differs from the locked file observation", errRetirementUnknown, name)
	}
	return nil
}

func verifyRetirementFile(dir int, name string, file legacyFile) error {
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("%w: open legacy entry %q: %w", errRetirementUnknown, name, err)
	}
	defer unix.Close(fd)
	return checkOpenRetirementFile(dir, name, fd, file)
}

func witnessRetirementFile(ctx context.Context, dir int, observed legacyFile) (legacyFile, error) {
	if err := ctx.Err(); err != nil {
		return legacyFile{}, err
	}
	name := observed.Name
	fd, err := unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return legacyFile{}, fmt.Errorf("%w: open legacy entry %q for its digest: %w", errRetirementUnknown, name, err)
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	if err := checkOpenRetirementFile(dir, name, fd, observed); err != nil {
		return legacyFile{}, err
	}
	hash := sha256.New()
	var data [128 * 1024]byte
	for remaining := observed.Size; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return legacyFile{}, err
		}
		n, err := io.ReadFull(file, data[:min(int64(len(data)), remaining)])
		if err != nil {
			return legacyFile{}, fmt.Errorf("%w: read legacy entry %q for its digest: %v", errRetirementUnknown, name, err)
		}
		_, _ = hash.Write(data[:n])
		remaining -= int64(n)
	}
	current, err := legacyFileAt(dir, name)
	if err != nil || current != observed {
		return legacyFile{}, fmt.Errorf("%w: legacy entry %q changed while reading its digest: %v", errRetirementUnknown, name, err)
	}
	observed.Digest = hex.EncodeToString(hash.Sum(nil))
	if birth, err := retirementFileBirth(fd, name); err == nil {
		observed.Birth = &birth
	}
	return observed, nil
}

func bindRetirementFiles(ctx context.Context, dir int, kind retirementReceiptKind, files []legacyFile, aliasesOnly bool) ([]legacyFile, error) {
	bound := slices.Clone(files)
	for i, recorded := range files {
		bound[i].Identity = retirementIdentity{}
		paths := []string{recorded.Link}
		if !aliasesOnly {
			paths = append(paths, recorded.Name)
		}
		for _, name := range paths {
			entry, err := legacyFileAt(dir, name)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("%w: inspect retirement file %q: %v", errRetirementUnknown, name, err)
			}
			witness, err := witnessRetirementFile(ctx, dir, entry)
			if err != nil {
				return nil, err
			}
			observation := retirementIdentitySame
			if witness.Size != recorded.Size || witness.Digest != recorded.Digest {
				observation = retirementFileChanged
			}
			if kind.decide(observation) == retirementRefuse {
				return nil, fmt.Errorf("%w: content digest of %q (read through %q) differs from the unlink receipt", errRetirementUnknown, recorded.Name, name)
			}
			bound[i].Identity = witness.Identity
			bound[i].Birth = witness.Birth
			bound[i].modified = witness.modified
			break
		}
	}
	return bound, nil
}

func redundantRetirementLinks(dir int, files []legacyFile, allowMissing bool) ([]legacyFile, error) {
	observed := slices.Clone(files)
	for i, file := range files {
		link, err := legacyFileAt(dir, file.Link)
		if allowMissing && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%w: inspect recovery link %q: %v", errRetirementUnknown, file.Link, err)
		}
		if err := verifyRetirementFile(dir, file.Name, link); err != nil {
			return nil, fmt.Errorf("%w: displaced legacy entry %q may survive only in recovery link %q (retaining %d logical bytes): %v",
				errRetirementUnknown, file.Name, file.Link, link.Size, err)
		}
		observed[i].Identity, observed[i].Size, observed[i].modified = link.Identity, link.Size, link.modified
	}
	return observed, nil
}
