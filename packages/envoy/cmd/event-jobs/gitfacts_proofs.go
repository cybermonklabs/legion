package main

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

const (
	matchedPull     = "matched"
	noPull          = "none"
	conflictingPull = "conflict"
)

type mergedClose struct {
	Number       uint64 `json:"number"`
	RepositoryID uint64 `json:"repository_id"`
	SHA          string `json:"merge_commit_sha"`
	MergedMillis int64  `json:"merged_ms"`
}

type mergedPull struct {
	state        string
	number       uint64
	mergedMillis int64
}

func mergedPulls(repositoryID uint64, closes []mergedClose) map[string]mergedPull {
	type claim struct {
		shas  map[string]bool
		times map[int64]bool
	}
	claims := map[uint64]claim{}
	for _, c := range closes {
		if c.RepositoryID == 0 || c.RepositoryID != repositoryID || c.Number == 0 || c.SHA == "" {
			continue
		}
		if _, ok := claims[c.Number]; !ok {
			claims[c.Number] = claim{shas: map[string]bool{}, times: map[int64]bool{}}
		}
		claims[c.Number].shas[c.SHA] = true
		if c.MergedMillis != 0 {
			claims[c.Number].times[c.MergedMillis] = true
		}
	}
	pulls := map[string]mergedPull{}
	for number, claimed := range claims {
		pull := mergedPull{state: conflictingPull}
		if len(claimed.shas) == 1 && len(claimed.times) <= 1 {
			pull = mergedPull{state: matchedPull, number: number}
			for at := range claimed.times {
				pull.mergedMillis = at
			}
		}
		for sha := range claimed.shas {
			if _, shared := pulls[sha]; shared {
				pull = mergedPull{state: conflictingPull}
			}
			pulls[sha] = pull
		}
	}
	return pulls
}

type fileSide struct{ path, mode, blob string }

type rawChange struct {
	status       string
	old, current fileSide
}

func rawChanges(out []byte) ([]rawChange, error) {
	if len(out) == 0 {
		return nil, nil
	}
	var changes []rawChange
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	for i := 0; i < len(fields); i += 2 {
		header := strings.Fields(fields[i])
		if len(header) != 5 || !strings.HasPrefix(header[0], ":") || i+1 >= len(fields) {
			return nil, fmt.Errorf("git diff-tree wrote %q, not a raw diff record", fields[i])
		}
		change := rawChange{
			old:     fileSide{path: fields[i+1], mode: header[0][1:], blob: header[2]},
			current: fileSide{path: fields[i+1], mode: header[1], blob: header[3]},
		}
		switch header[4][0] {
		case 'A':
			change.status, change.old = "added", fileSide{}
		case 'D':
			change.status, change.current = "deleted", fileSide{}
		case 'M', 'T':
			change.status = "modified"
		case 'R':
			if i+2 >= len(fields) {
				return nil, fmt.Errorf("git diff-tree wrote %q with one path", fields[i])
			}
			i++
			change.status, change.current.path = "renamed", fields[i+1]
		default:
			return nil, fmt.Errorf("git diff-tree wrote %q, a status it is not asked for", fields[i])
		}
		changes = append(changes, change)
	}
	return changes, nil
}

const (
	gitLostSubtree = 1
	gitFatal       = 128
)

func gitCannotRead(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && (exit.ExitCode() == gitFatal || exit.ExitCode() == gitLostSubtree)
}
