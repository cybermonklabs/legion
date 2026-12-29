package ompsessions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"unicode/utf8"
)

// KeeperSourcesMaxBytes bounds a source-list file read before it is treated as incomplete.
const KeeperSourcesMaxBytes = 1 << 20

// KeeperSourceEvidence holds local source bytes and whether the saved transcript covers the local transcript.
type KeeperSourceEvidence struct {
	KeeperRow
	Diverged   bool
	Present    bool
	Covered    bool
	Unreadable bool
}

// KeeperSources captures local bytes read before acquisition and their coverage by the original transcript row.
// It must not read files or use the network, and can run more than once.
type KeeperSources func(files KeeperFiles, transcript KeeperRow) KeeperSourceEvidence

// KeeperSourceLines returns complete JSON entries without empty fencing lines and whether no entry was cut or malformed.
func KeeperSourceLines(content []byte) ([]byte, bool) {
	var text []byte
	first, end, offset := -1, 0, 0
	prefix := func() []byte {
		if text != nil {
			return text
		}
		if first < 0 {
			return nil
		}
		return content[first:end]
	}
	for line := range bytes.Lines(content) {
		at := offset
		offset += len(line)
		if bytes.Equal(line, []byte{'\n'}) {
			continue
		}
		if line[len(line)-1] != '\n' || !utf8.Valid(line) || !json.Valid(line) {
			return prefix(), false
		}
		if first < 0 {
			first = at
		} else if text == nil && end != at {
			text = append(make([]byte, 0, len(content)), content[first:end]...)
		}
		if text != nil {
			text = append(text, line...)
		}
		end = offset
	}
	return prefix(), true
}

// KeeperIncompleteSources gives the source-list entry that records a permanent loss of source evidence.
func KeeperIncompleteSources(session string) []byte {
	return fmt.Appendf(nil, "{\"session\":%q,\"complete\":false,\"sources\":[]}\n", session)
}

// ReconcileKeeperSources preserves known complete entries and records any loss before transcript bytes can advance.
func ReconcileKeeperSources(session string, saved []byte, pending bool, local KeeperSourceEvidence, loss bool) ([]byte, bool) {
	known, savedValid := KeeperSourceLines(saved)
	oversized := len(local.Content) > KeeperSourcesMaxBytes
	content := local.Content
	if oversized {
		content = content[:KeeperSourcesMaxBytes]
	}
	list, localValid := KeeperSourceLines(content)
	localValid = localValid && !oversized
	loss = loss || !savedValid || local.Unreadable || oversized
	pending = pending && len(known) == 0
	switch {
	case pending && !loss && len(list) == 0:
		return known, true
	case local.Present && localValid && len(list) > 0 && bytes.HasPrefix(list, known):
		known = list
	case len(known) > 0 && local.Covered && (!local.Present || localValid && bytes.HasPrefix(known, list)):
	case !pending && local.Present && localValid && len(list) > 0 && bytes.HasPrefix(known, list):
	default:
		loss = true
	}
	if !pending && len(known) == 0 {
		loss = true
	}
	known = mergeKeeperSources(known, list)
	if loss {
		mark := KeeperIncompleteSources(session)
		if !bytes.Contains(known, mark) {
			known = append(bytes.Clone(known), mark...)
		}
	}
	return known, len(known) == 0 && pending
}

func mergeKeeperSources(known, local []byte) []byte {
	if bytes.HasPrefix(local, known) {
		return local
	}
	if bytes.HasPrefix(known, local) {
		return known
	}
	lines := make(map[string]struct{})
	for line := range bytes.Lines(known) {
		lines[string(line)] = struct{}{}
	}
	merged := append(make([]byte, 0, len(known)+len(local)), known...)
	for line := range bytes.Lines(local) {
		if _, exists := lines[string(line)]; !exists {
			merged = append(merged, line...)
			lines[string(line)] = struct{}{}
		}
	}
	return merged
}
