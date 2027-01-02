package hook

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var answersISODate = regexp.MustCompile(`^([+-]\d{6}|\d{4})(?:-(\d{2})(?:-(\d{2}))?)?(?:[Tt ](\d{2}):(\d{2})(?::(\d{2})(?:\.(\d+))?)?([Zz]|[+-]\d{2}:?\d{2})?)?$`)

var answersDateLayouts = []string{
	time.RFC1123,
	time.RFC1123Z,
	"Mon, 2 Jan 2006 15:04:05 MST",
	"Mon Jan 2 2006 15:04:05 GMT-0700",
	time.RFC850,
	time.ANSIC,
}

func answersDateParse(text string) (float64, bool) {
	parts := answersISODate.FindStringSubmatch(text)
	if parts == nil {
		for _, layout := range answersDateLayouts {
			if at, err := time.Parse(layout, text); err == nil {
				return float64(at.UnixMilli()), true
			}
		}
		return math.NaN(), false
	}
	if parts[1] == "-000000" {
		return math.NaN(), false
	}
	year, _ := strconv.Atoi(strings.TrimPrefix(parts[1], "+"))
	month, day := 1, 1
	if parts[2] != "" {
		month, _ = strconv.Atoi(parts[2])
	}
	if parts[3] != "" {
		day, _ = strconv.Atoi(parts[3])
	}
	if month < 1 || month > 12 || day < 1 || day > 31 {
		return math.NaN(), false
	}
	hour, minute, second, nanos := 0, 0, 0, 0
	if parts[4] != "" {
		hour, _ = strconv.Atoi(parts[4])
		minute, _ = strconv.Atoi(parts[5])
		if parts[6] != "" {
			second, _ = strconv.Atoi(parts[6])
		}
		if parts[7] != "" {
			digits := (parts[7] + "000")[:3]
			millis, _ := strconv.Atoi(digits)
			nanos = millis * int(time.Millisecond)
		}
		if hour > 24 || minute > 59 || second > 59 || (hour == 24 && (minute != 0 || second != 0 || nanos != 0)) {
			return math.NaN(), false
		}
	}
	location := time.UTC
	zone := parts[8]
	switch {
	case zone == "" && parts[4] != "":
		location = time.Local
	case zone != "" && zone != "Z" && zone != "z":
		digits := strings.ReplaceAll(zone[1:], ":", "")
		hours, _ := strconv.Atoi(digits[:2])
		minutes, _ := strconv.Atoi(digits[2:])
		if hours > 23 || minutes > 59 {
			return math.NaN(), false
		}
		offset := hours*3600 + minutes*60
		if zone[0] == '-' {
			offset = -offset
		}
		location = time.FixedZone("", offset)
	}
	at := time.Date(year, time.Month(month), day, hour, minute, second, nanos, location)
	return float64(at.UnixMilli()), true
}

func answersISO(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000Z")
}

func answersEpochMs(at time.Time) float64 {
	return float64(at.UnixNano()) / 1e6
}

func answersRound(value float64) float64 {
	return math.Floor(value + 0.5)
}

func answersMs(d time.Duration) float64 {
	return float64(d.Nanoseconds()) / 1e6
}

func answersDuration(ms float64) time.Duration {
	return time.Duration(ms * float64(time.Millisecond))
}
