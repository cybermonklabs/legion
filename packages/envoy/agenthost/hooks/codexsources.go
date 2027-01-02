package hooks

import (
	"strconv"
	"time"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

const (
	sourcesReadTimeout = 4000 * time.Millisecond
	sourcesLimit       = 100
)

func semverSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

func releaseTellsStartsApart(version string) bool {
	at := 0
	for at < len(version) && (semverSpace(version[at]) || version[at] == '=' || version[at] == 'v') {
		at++
	}
	var parts [3]uint64
	for index := range parts {
		begin := at
		for at < len(version) && version[at] >= '0' && version[at] <= '9' {
			at++
		}
		if at == begin {
			return false
		}
		number, err := strconv.ParseUint(version[begin:at], 10, 64)
		if err != nil {
			return false
		}
		parts[index] = number
		if index < 2 {
			if at >= len(version) || version[at] != '.' {
				return false
			}
			at++
		}
	}
	if at < len(version) && version[at] == '-' {
		at++
		begin := at
		for at < len(version) && version[at] != '+' && !semverSpace(version[at]) {
			at++
		}
		if at > begin {
			return false
		}
	}
	if at < len(version) && version[at] == '+' {
		for at < len(version) && !semverSpace(version[at]) {
			at++
		}
	}
	for ; at < len(version); at++ {
		if !semverSpace(version[at]) {
			return false
		}
	}
	switch {
	case parts[0] != 0:
		return true
	case parts[1] != 155:
		return parts[1] > 155
	default:
		return true
	}
}

func equalOptional(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (r *Invocation) codexSources(home string, kept *keptSources, readUntil time.Duration, rollout string, source *string, thread string) (keptSources, error) {
	sourceIs := func(name string) bool { return source != nil && *source == name }
	if kept != nil && kept.complete && (sourceIs("resume") || sourceIs("compact")) {
		return keptSources{complete: true, sessions: []string{}}, nil
	}
	own := readStart(rollout)
	if own == nil {
		return keptSources{sessions: []string{}}, nil
	}
	proven := own.thread == thread && own.release != nil && releaseTellsStartsApart(*own.release) && own.turnIsFirst && equalOptional(own.goesOnFrom, own.parent)
	if own.parent == nil {
		return keptSources{complete: proven && sourceIs("startup"), sessions: []string{}}, nil
	}
	sessions := []string{}
	parent := own.parent
	for parent != nil && !containsString(sessions, *parent) && len(sessions) <= sourcesLimit {
		if r.SinceStart() >= readUntil {
			return keptSources{sessions: append(sessions, *parent)}, nil
		}
		at, ok, err := firstRollout(home, *parent)
		if err != nil {
			return keptSources{}, err
		}
		var link *rolloutStart
		if ok {
			link = readStart(at)
		}
		var ofParent *keptSources
		if ok && link != nil {
			ofParent = readKeptSources(at)
		}
		if ofParent != nil {
			complete := proven && sourceIs("fork") && len(sessions) == 0 && ofParent.complete
			return keptSources{complete: complete, sessions: append(sessions, ofParent.sessions...)}, nil
		}
		sessions = append(sessions, *parent)
		parent = nil
		if link != nil {
			parent = link.parent
		}
	}
	return keptSources{sessions: sessions}, nil
}

func (r *Invocation) keepCodexSources(transcript string, input *codexStartInput, home string, readMs time.Duration) {
	session := input.SessionID
	if pod, ok := r.podSession(); ok {
		session = pod
	}
	err := keepTranscriptSources(session, transcript, func(kept *keptSources) (keptSources, error) {
		return r.codexSources(home, kept, r.SinceStart()+min(readMs, sourcesReadTimeout), transcript, input.Source, input.SessionID)
	})
	if err != nil {
		r.ErrRaw("envoy: could not record from which sessions this transcript comes — " + kit.MessageFor(err) + "\n")
	}
}
