package question

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func namedDays(words string, now time.Time) []time.Time {
	return slices.Compact(text.Days(words, now, true))
}

func (a *answer) namedSpans(spans map[string]span) {
	now := a.request.Now.UTC()
	days := namedDays(a.request.Words, now)
	written := func(day time.Time) string { return day.Format("2 January 2006") }
	for at, day := range days {
		key := day.Format(time.DateOnly)
		spans["on_"+key] = span{since: day, before: day.AddDate(0, 0, 1),
			words: "on " + written(day), title: "on " + when(key, a.request.Now)}
		spans["since_"+key] = span{since: day, before: now.AddDate(0, 0, 1),
			words: "since " + written(day), title: "since " + when(key, a.request.Now)}
		spans["before_"+key] = span{since: day.AddDate(-20, 0, 0), before: day,
			words: "before " + written(day), title: "before " + when(key, a.request.Now)}
		if at+1 < len(days) && days[at+1].After(day) {
			last := days[at+1]
			spans["from_"+key+"_to_"+last.Format(time.DateOnly)] = span{since: day, before: last.AddDate(0, 0, 1),
				words: "from " + written(day) + " to " + written(last),
				title: "from " + when(key, a.request.Now) + " to " + when(last.Format(time.DateOnly), a.request.Now)}
		}
	}
}
