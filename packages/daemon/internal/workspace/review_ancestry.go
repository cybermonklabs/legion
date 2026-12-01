package workspace

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

const (
	reviewLeft uint8 = 1 << iota
	reviewRight
	reviewDominated
	reviewVisited
)

var errIncompleteReviewWalk = errors.New("incomplete review ancestry")

// mergeBase uses Git only to order the walk. Only verified commit headers add
// edges. Parents of a common commit cannot themselves be a best common commit.
func (store reviewObjectStore) mergeBase(ctx context.Context, left, right string) (string, error) {
	if !reviewround.IsHead(left) || !reviewround.IsHead(right) {
		return "", fmt.Errorf("review needs full commit IDs, got %q and %q", left, right)
	}
	cmd := store.objectCommand(ctx, "rev-list", "--topo-order", left, right, "--")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	marks := make(map[string]uint8)
	marks[left] |= reviewLeft
	marks[right] |= reviewRight
	remaining := len(marks)
	var common []string
	lines := bufio.NewScanner(out)
	for remaining > 0 && lines.Scan() {
		oid := lines.Text()
		if !reviewround.IsHead(oid) || marks[oid]&reviewVisited != 0 {
			return "", fmt.Errorf("invalid review commit walk entry %q", oid)
		}
		mark := marks[oid]
		marks[oid] = mark | reviewVisited
		if mark == 0 {
			continue
		}
		if mark&reviewDominated == 0 {
			remaining--
			if mark == reviewLeft|reviewRight {
				common = append(common, oid)
				mark |= reviewDominated
			}
		}
		body, err := store.read(ctx, oid, "commit")
		if err != nil {
			return "", err
		}
		for len(body) > 0 {
			line, rest, _ := bytes.Cut(body, []byte{'\n'})
			if len(line) == 0 {
				break
			}
			body = rest
			parent, ok := bytes.CutPrefix(line, []byte("parent "))
			if !ok {
				continue
			}
			id := string(parent)
			prior := marks[id]
			if !reviewround.IsHead(id) || prior&reviewVisited != 0 {
				return "", fmt.Errorf("review commit %s has an invalid or out-of-order parent %q", oid, id)
			}
			next := prior | mark
			if prior == 0 && next&reviewDominated == 0 {
				remaining++
			} else if prior != 0 && prior&reviewDominated == 0 && next&reviewDominated != 0 {
				remaining--
			}
			marks[id] = next
		}
	}
	if err := lines.Err(); err != nil {
		return "", err
	}
	if remaining != 0 {
		return "", fmt.Errorf("%w for %s and %s", errIncompleteReviewWalk, left, right)
	}
	if len(common) == 0 {
		return "", fmt.Errorf("no verified common ancestor of %s and %s", left, right)
	}
	if len(common) == 1 {
		return common[0], nil
	}
	// Git's single-base choice is valid only if it is among the verified best bases.
	chosen, err := store.objectCommand(ctx, "merge-base", left, right).Output()
	if err != nil || !slices.Contains(common, strings.TrimSpace(string(chosen))) {
		return "", fmt.Errorf("cannot select a verified merge base of %s and %s", left, right)
	}
	return strings.TrimSpace(string(chosen)), nil
}
