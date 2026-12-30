package acpview

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

const cursorPrefix = "acp|"

type cut struct {
	frames []json.RawMessage
	place  int64
	at     int64
	given  int
	start  bool
	full   bool
}

func (f *fold) page(rows, size int, enough bool) (cut, bool) {
	all := f.records()
	records := all[:len(all)-min(f.given, len(all))]
	if len(records) == 0 {
		return cut{start: f.whole}, f.whole
	}
	clean := f.cleanCuts(records, true, enough)
	var frames []json.RawMessage
	best, i := -1, len(records)-1
	for ; i >= 0 && (len(frames) < rows || best < 0 && len(frames) < contracts.AgentStreamHistoryMessages); i-- {
		frame := f.frame(records[i])
		if size -= len(frame) + 1; size < 0 && len(frames) > 0 {
			break
		}
		frames = append(frames, frame)
		if clean[i] {
			best = i
		}
	}
	full := i >= 0
	if best < 0 && (full || enough) {
		if first := slices.Index(f.cleanCuts(records, false, enough)[i+1:], true); first >= 0 {
			best = i + 1 + first
		}
	}
	if best < 0 {
		if !f.whole && !enough {
			return cut{}, false
		}
		best = i + 1
	}
	frames = frames[:len(records)-best]
	slices.Reverse(frames)
	first, given := records[best], 0
	if best > 0 && records[best-1].place == first.place {
		for _, r := range all[best:] {
			if r.place == first.place {
				given++
			}
		}
	}
	return cut{frames: frames, place: first.place, at: first.at(), given: given, start: f.whole && best == 0, full: full}, true
}

func (f *fold) cleanCuts(records []record, wholeCalls, enough bool) []bool {
	clean := make([]bool, len(records))
	var reached int64
	if !enough && !f.whole {
		for _, c := range f.calls {
			if c.row == nil {
				reached = max(reached, c.shown)
			}
		}
	}
	for i, r := range records {
		clean[i] = r.place > reached && (i > 0 || f.whole || r.row != nil)
		if r.row == nil {
			continue
		}
		reached = max(reached, r.row.last)
		for _, p := range r.row.parts {
			if wholeCalls && p.call != nil {
				reached = max(reached, p.call.shown)
			}
		}
		if !r.row.proven {
			clear(clean[:i+1])
		}
	}
	return clean
}

type place struct {
	log     string
	line    int64
	at      int64
	picture int
	offset  int
	session string
}

const noPicture = -1

func (c cut) earlier(log, session string) string {
	before := place{log: log, line: c.place, at: c.at, picture: noPicture, offset: c.given, session: session}
	if c.given > 0 {
		before.line++
	}
	return before.cursor()
}

func (p place) cursor() string {
	made := fmt.Sprintf("%s%s|%d|%d|%d|%d|%s", cursorPrefix, p.log, p.line, p.at, p.picture, p.offset, p.session)
	if len(made) > contracts.AgentStreamHistoryCursorBytes {
		return ""
	}
	return made
}

func readCursor(text string) (place, bool) {
	rest, ours := strings.CutPrefix(text, cursorPrefix)
	fields := strings.SplitN(rest, "|", 6)
	if !ours || len(fields) != 6 {
		return place{}, false
	}
	var numbers [4]int64
	for i := range numbers {
		number, err := strconv.ParseInt(fields[i+1], 10, 64)
		if err != nil {
			return place{}, false
		}
		numbers[i] = number
	}
	if numbers[0] < 0 || numbers[2] < noPicture || numbers[3] < 0 {
		return place{}, false
	}
	return place{
		log: fields[0], line: numbers[0], at: numbers[1],
		picture: int(numbers[2]), offset: int(numbers[3]), session: fields[5],
	}, true
}
