package ompsessions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"unicode/utf8"
)

// KeeperSourcesMaxBytes bounds source-file reads; a longer file is incomplete.
const KeeperSourcesMaxBytes = 1 << 20

// KeeperTranscriptComparison describes how local transcript words compare with their saved row.
type KeeperTranscriptComparison uint8

// Keeper transcript comparisons distinguish unexamined words, covered words, additional local words and differing complete lines.
const (
	KeeperTranscriptNotCompared KeeperTranscriptComparison = iota
	KeeperTranscriptCovered
	KeeperTranscriptAhead
	KeeperTranscriptDiverged
)

// KeeperSourceEvidence records source bytes and the comparison of their local transcript with its saved row.
// Unlisted says that transcript words were saved without this list.
type KeeperSourceEvidence struct {
	KeeperRow
	Comparison KeeperTranscriptComparison
	Unlisted   bool
	Unreadable bool
}

// KeeperSources captures local bytes read before acquisition and how the local transcript stands to its original row.
// It must not read files or use the network, and can run more than once.
type KeeperSources func(files KeeperFiles, transcript KeeperRow) KeeperSourceEvidence

// KeeperSourceLines returns complete JSON entries without empty fencing lines and whether no entry was cut or malformed.
func KeeperSourceLines(content []byte) ([]byte, bool) {
	lines, at := content[:0:0], 0
	for line := range bytes.Lines(content) {
		switch {
		case bytes.Equal(line, []byte{'\n'}):
		case line[len(line)-1] != '\n' || !utf8.Valid(line) || !json.Valid(line):
			return lines, false
		case len(lines) == at:
			lines = content[: at+len(line) : at+len(line)]
		default:
			lines = append(lines, line...)
		}
		at += len(line)
	}
	return lines, true
}

// KeeperIncompleteSources gives the source-list entry that records a permanent loss of source evidence.
func KeeperIncompleteSources(session string) []byte {
	return fmt.Appendf(nil, "{\"session\":%q,\"complete\":false,\"sources\":[]}\n", session)
}

// ReconcileKeeperSources gives the entries that a saved list has to hold beside what a keeper saw, and whether it still waits for its first one.
// It decides what a loss is: it keeps each entry that it knows and adds the one that says that sources may be missing.
// Where the database gives no answer before a run opens another conversation, settleOpening of the launcher decides one too.
func ReconcileKeeperSources(session string, saved []byte, pending bool, local KeeperSourceEvidence) ([]byte, bool) {
	known, savedWhole := KeeperSourceLines(saved)
	content := local.Content[:min(len(local.Content), KeeperSourcesMaxBytes)]
	list, whole := KeeperSourceLines(content)
	whole = whole && !local.Unreadable && len(local.Content) <= KeeperSourcesMaxBytes
	pending = pending && len(known) == 0
	loss := !savedWhole || !pending && len(known) == 0 || local.Comparison == KeeperTranscriptDiverged || local.Unlisted ||
		local.Comparison == KeeperTranscriptAhead && (len(list) == 0 || !whole || !bytes.HasPrefix(list, known))
	switch {
	case pending && !loss && len(list) == 0:
		return nil, true
	case whole && len(list) > 0 && bytes.HasPrefix(list, known):
		known = list
	case whole && local.Comparison == KeeperTranscriptCovered && bytes.HasPrefix(known, list):
	default:
		known, loss = mergeKeeperSources(known, list), true
	}
	if mark := KeeperIncompleteSources(session); loss && !bytes.Contains(known, mark) {
		known = append(slices.Clip(known), mark...)
	}
	return known, false
}

func mergeKeeperSources(known, list []byte) []byte {
	if bytes.HasPrefix(known, list) {
		return known
	}
	held := make(map[string]struct{})
	for line := range bytes.Lines(known) {
		held[string(line)] = struct{}{}
	}
	merged := slices.Clip(known)
	for line := range bytes.Lines(list) {
		if _, there := held[string(line)]; there || len(merged)+len(line) > KeeperSourcesMaxBytes {
			continue
		}
		held[string(line)] = struct{}{}
		merged = append(merged, line...)
	}
	return merged
}
