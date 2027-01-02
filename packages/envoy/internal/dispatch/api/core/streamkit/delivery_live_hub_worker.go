package streamkit

import (
	"errors"
	"maps"
	"slices"
	"strconv"
	"time"
)

type DeliveryViewRead struct {
	Body              DeliveryLiveEncoded    `json:"-" dispatch:"private"`
	Issues, Ancestors map[string]struct{}    `json:"-" dispatch:"private"`
	Times             DeliveryRecomputeTimes `json:"-" dispatch:"private"`
	Marks             map[string]int         `json:"-" dispatch:"private"`
}

var ErrViewLeft = errors.New("no subscriber of the live view may be sent its body")

type DeliveryRecomputeTimes struct {
	Read, Compute, Encode, Revision, Diff time.Duration        `json:"-" dispatch:"private"`
	Board                                 legionBoardReadTimes `json:"-" dispatch:"private"`
}

func RecomputeMarks(marks map[string]int) string {
	if len(marks) == 0 {
		return "none"
	}
	var field []byte
	for _, kind := range slices.Sorted(maps.Keys(marks)) {
		if len(field) > 0 {
			field = append(field, ',')
		}
		field = append(append(field, kind...), ':')
		field = strconv.AppendInt(field, int64(marks[kind]), 10)
	}
	return string(field)
}
