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
// a recorded version, and the settler can place the same results at more than one head.
type checkWordsMemo map[checkWordsKey]checkWordsHistory

func (m *checkWordsMemo) checkWordsMoved(ctx context.Context, q store.Queryer, check *displaymodel.CheckBlock, result *displaymodel.CheckResult) bool {
	if check.SHA256 == result.CheckSHA256 || check.Version == result.CheckVersion {
		return false
	}
	key := checkWordsKey{check.ArtifactID, check.BlockID, check.Version}
	history, held := (*m)[key]
	if !held {
		history.current = recordedCheckWords(ctx, q, key)
		if history.current != "" {
			history.moved = make(map[int]bool)
		}
		if *m == nil {
			*m = make(checkWordsMemo)
		}
		(*m)[key] = history
	}
	if history.current == "" {
		return true
	}
	moved, held := history.moved[result.CheckVersion]
	if !held {
		key.version = result.CheckVersion
		previous := recordedCheckWords(ctx, q, key)
		moved = previous == "" || !equalCheckWords(previous, history.current)
		history.moved[key.version] = moved
	}
	return moved
}

// A check version is the version where the block changed, not an arbitrary document version.
// If its record is missing, text carried forward from an earlier version cannot prove a match.
func recordedCheckWords(ctx context.Context, q store.Queryer, key checkWordsKey) string {
	if key.version <= 0 {
		return ""
	}
	read, err := refs.BlockTextAt(ctx, q, key.artifact, key.block, key.version)
	if err != nil || !read.Exists || read.Text == nil || read.TextVersion != key.version {
		return ""
	}
	return *read.Text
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
