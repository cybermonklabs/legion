package checkkit

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/checknodes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type checkWordsKey struct {
	artifact, block string
	version         int
}

type checkWordStamp struct {
	version int
	digest  string
}

type checkWordsHistory struct {
	current []string
	stored  bool
	moved   map[checkWordStamp]bool
}

type checkWordsSnapshot struct {
	artifact string
	version  int
}

type CheckWordsMemo struct {
	checks    map[checkWordsKey]checkWordsHistory
	snapshots map[checkWordsSnapshot]map[string]string
}

func (m *CheckWordsMemo) Annotate(ctx context.Context, q store.Queryer, check *displaymodel.CheckBlock) error {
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

func (m *CheckWordsMemo) checkWordsMoved(ctx context.Context, q store.Queryer, check *displaymodel.CheckBlock, result *displaymodel.CheckResult) (bool, error) {
	if check.ArtifactID == "" {
		return m.nodeWordsMoved(ctx, q, check, result)
	}
	if check.SHA256 == result.CheckSHA256 || check.Version == result.CheckVersion {
		return false, nil
	}
	key := checkWordsKey{check.ArtifactID, check.BlockID, check.Version}
	history := m.checks[key]
	if !history.stored {
		stored, err := m.recordedCheckText(ctx, q, key.artifact, key.block, key.version, check.SHA256)
		if err != nil {
			return false, err
		}
		if stored != "" {
			history.current = append(history.current, stored)
		}
		history.stored, history.moved = true, make(map[checkWordStamp]bool)
		if m.checks == nil {
			m.checks = make(map[checkWordsKey]checkWordsHistory)
		}
		m.checks[key] = history
	}
	if len(history.current) == 0 {
		return true, nil
	}
	stamp := checkWordStamp{result.CheckVersion, result.CheckSHA256}
	moved, held := history.moved[stamp]
	if !held {
		previous, err := m.recordedCheckText(ctx, q, key.artifact, key.block, stamp.version, stamp.digest)
		if err != nil {
			return false, err
		}
		moved = !slices.ContainsFunc(history.current, func(current string) bool { return EqualCheckWords(previous, current) })
		history.moved[stamp] = moved
	}
	return moved, nil
}

// nodeWordsMoved is checkWordsMoved for a check node: a result of the node recorded other words
// where it names another digest of the node's words, and one of a block moved to the node where
// the block's words it was recorded against are not the node's words now.
func (m *CheckWordsMemo) nodeWordsMoved(ctx context.Context, q store.Queryer, check *displaymodel.CheckBlock, result *displaymodel.CheckResult) (bool, error) {
	if result.CheckArtifactID == "" {
		return result.CheckSHA256 != check.SHA256, nil
	}
	text, err := m.recordedCheckText(ctx, q, result.CheckArtifactID, result.CheckBlockID, result.CheckVersion, result.CheckSHA256)
	if err != nil {
		return false, err
	}
	digest, ok := checknodes.BlockWordsDigest(text)
	return !ok || digest != check.SHA256, nil
}

// Recovered Markdown is evidence only if it matches the digest recorded with the result.
func (m *CheckWordsMemo) recordedCheckText(ctx context.Context, q store.Queryer, artifact, block string, version int, digest string) (string, error) {
	text, err := refs.RecordedBlockTextAt(ctx, q, artifact, block, version)
	if err != nil || text != "" || version <= 0 {
		return text, err
	}
	key := checkWordsSnapshot{artifact, version}
	texts, held := m.snapshots[key]
	if !held {
		tree, _, err := storedCheckVersionTree(ctx, q, artifact, version, true)
		var unreadable *refs.UnreadableVersionError
		if err != nil && !errors.As(err, &unreadable) {
			return "", err
		}
		texts = checkTextsOfTree(tree)
		if m.snapshots == nil {
			m.snapshots = make(map[checkWordsSnapshot]map[string]string)
		}
		m.snapshots[key] = texts
	}
	if text := texts[block]; text != "" && refs.BlockTextSum(text) == digest {
		return text, nil
	}
	return "", nil
}

func checkTextsOfTree(tree *pmdoc.Node) map[string]string {
	if tree == nil {
		return nil
	}
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return nil
	}
	return checkTexts(markdown, offsets)
}

func checkTexts(markdown string, offsets []pmdoc.BlockOffset) map[string]string {
	texts := make(map[string]string)
	for _, offset := range offsets {
		if offset.Type == "check" {
			texts[offset.ID] = markdown[offset.From:offset.To]
		}
	}
	return texts
}

func EqualCheckWords(before, after string) bool {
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
