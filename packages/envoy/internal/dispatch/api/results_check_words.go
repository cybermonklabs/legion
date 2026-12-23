package api

import (
	"context"
	"maps"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type checkWordsKey struct {
	artifact, block string
	version         int
}

type checkWordsHistory struct {
	current string
	moved   map[int]bool
}

// checkWordsMemo belongs to one results read or one settlement. A check's results can share
// a recorded version, so compare their words once for that version.
type checkWordsMemo map[checkWordsKey]checkWordsHistory

func (m *checkWordsMemo) annotate(ctx context.Context, q store.Queryer, check *displaymodel.CheckBlock) error {
	for index := range check.Results {
		result := &check.Results[index]
		if result.CheckWordsMoved != nil {
			continue
		}
		moved, err := m.checkWordsMoved(ctx, q, check, result)
		if err != nil {
			return err
		}
		result.CheckWordsMoved = &moved
	}
	return nil
}

func (m *checkWordsMemo) checkWordsMoved(ctx context.Context, q store.Queryer, check *displaymodel.CheckBlock, result *displaymodel.CheckResult) (bool, error) {
	if check.SHA256 == result.CheckSHA256 || check.Version == result.CheckVersion {
		return false, nil
	}
	key := checkWordsKey{check.ArtifactID, check.BlockID, check.Version}
	history, held := (*m)[key]
	if !held {
		current, err := refs.RecordedBlockTextAt(ctx, q, key.artifact, key.block, key.version)
		if err != nil {
			return false, err
		}
		history.current = current
		if history.current != "" {
			history.moved = make(map[int]bool)
		}
		if *m == nil {
			*m = make(checkWordsMemo)
		}
		(*m)[key] = history
	}
	if history.current == "" {
		return true, nil
	}
	moved, held := history.moved[result.CheckVersion]
	if !held {
		previous, err := refs.RecordedBlockTextAt(ctx, q, key.artifact, key.block, result.CheckVersion)
		if err != nil {
			return false, err
		}
		moved = previous == "" || !equalCheckWords(previous, history.current)
		history.moved[result.CheckVersion] = moved
	}
	return moved, nil
}

func equalCheckWords(before, after string) bool {
	beforeOpen, beforeBody, beforeLine := strings.Cut(before, "\n")
	afterOpen, afterBody, afterLine := strings.Cut(after, "\n")
	if !beforeLine || !afterLine || beforeBody != afterBody {
		return false
	}
	beforeKind, beforeAttrs, beforeOK := pmdoc.ParseTypedDirectiveOpen(strings.TrimSuffix(beforeOpen, "\r"))
	afterKind, afterAttrs, afterOK := pmdoc.ParseTypedDirectiveOpen(strings.TrimSuffix(afterOpen, "\r"))
	if !beforeOK || !afterOK || beforeKind != "check" || afterKind != "check" {
		return false
	}
	delete(beforeAttrs, "branches")
	delete(afterAttrs, "branches")
	return maps.Equal(beforeAttrs, afterAttrs)
}
