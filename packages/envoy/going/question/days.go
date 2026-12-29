package question

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	dayMonth = regexp.MustCompile(`(?i)\b(\d{1,2})(?:st|nd|rd|th)?\s+(january|february|march|april|may|june|july|august|september|october|november|december)\b(?:,?\s+(\d{4})\b)?`)
	monthDay = regexp.MustCompile(`(?i)\b(january|february|march|april|may|june|july|august|september|october|november|december)\s+(\d{1,2})(?:st|nd|rd|th)?\b(?:,?\s+(\d{4})\b)?`)
	isoDay   = regexp.MustCompile(`\b(\d{4})-(\d{2})-(\d{2})\b`)
)

type namedDay struct {
	at    int
	month time.Month
	date  int
	year  int
}

func namedDays(words string, now time.Time) []time.Time {
	var named []namedDay
	add := func(at int, month time.Month, date, year int) {
		if month < time.January || month > time.December || date < 1 || date > 31 {
			return
		}
		named = append(named, namedDay{at: at, month: month, date: date, year: year})
	}
	for _, found := range dayMonth.FindAllStringSubmatchIndex(words, -1) {
		add(found[0], monthOf(words[found[4]:found[5]]), atoiOr(words, found[2], found[3]), atoiOr(words, found[6], found[7]))
	}
	for _, found := range monthDay.FindAllStringSubmatchIndex(words, -1) {
		add(found[0], monthOf(words[found[2]:found[3]]), atoiOr(words, found[4], found[5]), atoiOr(words, found[6], found[7]))
	}
	for _, found := range isoDay.FindAllStringSubmatchIndex(words, -1) {
		add(found[0], time.Month(atoiOr(words, found[4], found[5])), atoiOr(words, found[6], found[7]), atoiOr(words, found[2], found[3]))
	}
	slices.SortStableFunc(named, func(a, b namedDay) int { return a.at - b.at })
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	days := make([]time.Time, 0, len(named))
	for at := range named {
		year := named[at].year
		for next := at + 1; year == 0 && next < len(named); next++ {
			year = named[next].year
		}
		if year == 0 {
			year = today.Year()
			if time.Date(year, named[at].month, named[at].date, 0, 0, 0, 0, time.UTC).After(today) {
				year--
			}
		}
		day := time.Date(year, named[at].month, named[at].date, 0, 0, 0, 0, time.UTC)
		if day.Month() == named[at].month {
			days = append(days, day)
		}
	}
	return days
}

func monthOf(name string) time.Month {
	for month := time.January; month <= time.December; month++ {
		if strings.EqualFold(month.String(), name) {
			return month
		}
	}
	return 0
}

func atoiOr(words string, from, to int) int {
	if from < 0 {
		return 0
	}
	number, _ := strconv.Atoi(words[from:to])
	return number
}

func (a *answer) namedSpans(spans map[string]span) {
	days := namedDays(a.request.Words, a.request.Now.UTC())
	written := func(day time.Time) string { return day.Format("2 January 2006") }
	for at, day := range days {
		spans["since_"+day.Format(time.DateOnly)] = span{since: day, before: a.request.Now.UTC().AddDate(0, 0, 1),
			words: "since " + written(day), title: "since " + when(day.Format(time.DateOnly), a.request.Now)}
		if at+1 < len(days) && days[at+1].After(day) {
			last := days[at+1]
			spans["from_"+day.Format(time.DateOnly)+"_to_"+last.Format(time.DateOnly)] = span{since: day, before: last.AddDate(0, 0, 1),
				words: "from " + written(day) + " to " + written(last),
				title: "from " + when(day.Format(time.DateOnly), a.request.Now) + " to " + when(last.Format(time.DateOnly), a.request.Now)}
		}
	}
}
