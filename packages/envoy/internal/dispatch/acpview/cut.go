package acpview

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const cursorPrefix = "acp|"

type cut struct {
	frames []json.RawMessage
	to     int64
	before int64
	rest   int
	at     int64
	start  bool
	full   bool
}

func (f *fold) page(rows, size int) cut {
	all := f.records()
	i := f.left(all)
	var frames []json.RawMessage
	for ; i > 0 && len(frames) < rows; i-- {
		frame := f.frame(all[i-1])
		if size -= len(frame) + 1; size < 0 && len(frames) > 0 {
			break
		}
		frames = append(frames, frame)
	}
	slices.Reverse(frames)
	read := cut{frames: frames, to: f.from - 1, before: f.from, at: f.at, start: i == 0 && f.whole, full: i > 0 || f.keptFrom > f.from}
	if i < len(all) {
		read.at = all[i].at()
	}
	if !read.full {
		return read
	}
	next, oldest := f.keptFrom-1, f.keptFrom
	if i > 0 {
		next, oldest = all[i-1].place, all[i].place
	}
	read.to = f.last
	if end, _ := slices.BinarySearch(f.turnEnds, next); end < len(f.turnEnds) {
		read.to = f.turnEnds[end]
	}
	read.before = min(oldest, read.to+1)
	if oldest == next {
		read.before = oldest + 1
		for _, r := range all[:i] {
			if r.place == oldest {
				read.rest++
			}
		}
	}
	return read
}

type place struct {
	log     string
	line    int64
	to      int64
	at      int64
	picture int
	offset  int
	session string
}

const noPicture = -1

func (c cut) earlier(log, session string) string {
	return place{log: log, line: c.before, to: c.to, at: c.at, picture: noPicture, offset: c.rest, session: session}.cursor()
}

func (p place) cursor() string {
	made := fmt.Sprintf("%s%s|%d|%d|%d|%d|%d|%s", cursorPrefix, p.log, p.line, p.to, p.at, p.picture, p.offset, p.session)
	if len(made) > contracts.AgentStreamHistoryCursorBytes {
		return ""
	}
	return made
}

func readCursor(text string) (place, bool) {
	rest, ours := strings.CutPrefix(text, cursorPrefix)
	fields := strings.SplitN(rest, "|", 7)
	if !ours || len(fields) != 7 {
		return place{}, false
	}
	var numbers [5]int64
	for i := range numbers {
		number, err := strconv.ParseInt(fields[i+1], 10, 64)
		if err != nil {
			return place{}, false
		}
		numbers[i] = number
	}
	if numbers[0] < 0 || numbers[1] < 0 || numbers[3] < noPicture || numbers[4] < 0 {
		return place{}, false
	}
	return place{
		log: fields[0], line: numbers[0], to: numbers[1], at: numbers[2],
		picture: int(numbers[3]), offset: int(numbers[4]), session: fields[6],
	}, true
}
