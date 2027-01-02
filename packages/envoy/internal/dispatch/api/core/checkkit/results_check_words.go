package checkkit

import (
	"context"
	"errors"
	"maps"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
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
	snapshots map[checkWordsSnapshot][]map[string]string
}

func (m *CheckWordsMemo) Annotate(ctx context.Context, q store.Queryer, codec doctext.Codec, check *displaymodel.CheckBlock) error {
	for index := range check.Results {
		result := &check.Results[index]
		if result.CheckWordsMoved != nil {
			continue
		}
		moved, err := m.checkWordsMoved(ctx, q, codec, check, result)
		if err != nil {
			return err
		}
		result.CheckWordsMoved = &moved
	}
	return nil
}

func (m *CheckWordsMemo) checkWordsMoved(ctx context.Context, q store.Queryer, codec doctext.Codec, check *displaymodel.CheckBlock, result *displaymodel.CheckResult) (bool, error) {
	if check.SHA256 == result.CheckSHA256 || check.Version == result.CheckVersion {
		return false, nil
	}
	key := checkWordsKey{check.ArtifactID, check.BlockID, check.Version}
	history := m.checks[key]
	if !history.stored {
		stored, err := m.recordedCheckText(ctx, q, codec, key.artifact, key.block, key.version, check.SHA256)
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
		previous, err := m.recordedCheckText(ctx, q, codec, key.artifact, key.block, stamp.version, stamp.digest)
		if err != nil {
			return false, err
		}
		moved = true
		for _, current := range history.current {
			equal, err := EqualCheckWords(ctx, codec, previous, current)
			if err != nil {
				return false, docs.NoAnswer(key.artifact, err)
			}
			if equal {
				moved = false
				break
			}
		}
		history.moved[stamp] = moved
	}
	return moved, nil
}

// Recovered Markdown is evidence only if it matches the digest recorded with the result.
func (m *CheckWordsMemo) recordedCheckText(ctx context.Context, q store.Queryer, codec doctext.Codec, artifact, block string, version int, digest string) (string, error) {
	text, err := refs.RecordedBlockTextAt(ctx, q, artifact, block, version)
	if err != nil || text != "" || version <= 0 {
		return text, err
	}
	key := checkWordsSnapshot{artifact, version}
	texts, held := m.snapshots[key]
	if !held {
		document, _, err := storedCheckVersion(ctx, q, codec, artifact, version, true)
		var unreadable *refs.UnreadableVersionError
		if err != nil && !errors.As(err, &unreadable) {
			return "", err
		}
		texts = spellingsOf(document)
		if m.snapshots == nil {
			m.snapshots = make(map[checkWordsSnapshot][]map[string]string)
		}
		m.snapshots[key] = texts
	}
	return spellingOf(texts, block, digest), nil
}

// An index that an earlier release wrote holds the sum of the text that the Go copy wrote anew from a
// version, so that text is sought beside the stored one.
func spellingsOf(document documentkit.DocumentText) []map[string]string {
	return []map[string]string{document.Texts("check"), checkTextsOfTree(document.Tree)}
}

func spellingOf(spellings []map[string]string, block, digest string) string {
	for _, texts := range spellings {
		if text := texts[block]; text != "" && refs.BlockTextSum(text) == digest {
			return text
		}
	}
	return ""
}

func checkTextsOfTree(tree *pmdoc.Node) map[string]string {
	if tree == nil {
		return nil
	}
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return nil
	}
	return documentkit.DocumentText{Markdown: markdown, Blocks: offsets}.Texts("check")
}

// EqualCheckWords says whether two texts of one check say the same, apart from its branches, however
// each is spelled. codec reads the two only where their spelling differs, and the error is that of
// codec where it gives no answer.
func EqualCheckWords(ctx context.Context, codec doctext.Codec, before, after string) (bool, error) {
	if before == "" || after == "" || equalCheckSpelling(before, after) {
		return before != "" && after != "", nil
	}
	pieces := make([]doctext.Piece, 0, 2)
	for _, text := range []string{before, after} {
		pieces = append(pieces, doctext.Piece{
			Markdown: core.WithoutPrefix(text, core.FencePrefix(text)), Source: doctext.Stored, Place: doctext.Whole,
		})
	}
	readings, err := codec.Read(ctx, pieces)
	if err != nil {
		return false, err
	}
	var words [2]string
	for index, reading := range readings {
		if reading.Refused != nil || len(reading.Blocks) != 1 || reading.Blocks[0].Type != "check" {
			return false, nil
		}
		words[index] = checkapply.Words(reading.Blocks[0])
	}
	return words[0] == words[1], nil
}

func equalCheckSpelling(before, after string) bool {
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
