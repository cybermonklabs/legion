package hookkit

import (
	"math"
	"time"
	_ "time/tzdata"
	"unicode/utf8"
)

// ParseJSDate is Date.parse(text) as Bun gives it. Bun's JavaScriptCore reads the string with the
// date parser it took from V8 (useV8DateParser): the ES5 date time form first, then the legacy
// forms with month and zone names, am and pm, parenthesized comments and two-digit years. A time
// with no zone is local time in time.Local, and a local time that a clock change skips or repeats
// takes the offset from before the change, as ICU's UCAL_TZ_LOCAL_FORMER does. It is NaN and false
// where Bun gives NaN.
func ParseJSDate(text string) (float64, bool) {
	value := jsDateValue(jsDateBytes(text))
	return value, !math.IsNaN(value)
}

func jsDateBytes(text string) []byte {
	ascii, wide := true, false
	for i := 0; i < len(text); {
		r, size := DecodeWTF8(text[i:])
		if r >= 0x80 {
			ascii = false
		}
		if r > 0xff {
			wide = true
		}
		i += size
	}
	if ascii {
		return []byte(text)
	}
	out := make([]byte, 0, len(text))
	for i := 0; i < len(text); {
		r, size := DecodeWTF8(text[i:])
		i += size
		switch {
		case (wide && jsDateWhiteSpace(r)) || (!wide && r == 0xa0):
			out = append(out, ' ')
		case r >= 0xd800 && r <= 0xdfff:
			out = utf8.AppendRune(out, utf8.RuneError)
		default:
			out = utf8.AppendRune(out, r)
		}
	}
	return out
}

func jsDateWhiteSpace(r rune) bool {
	switch r {
	case '\t', '\v', '\f', ' ', 0xa0, 0xfeff, 0x1680, 0x202f, 0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

const jsDateNone = math.MaxInt32

const (
	jsDateYear = iota
	jsDateMonth
	jsDateDay
	jsDateHour
	jsDateMinute
	jsDateSecond
	jsDateMillisecond
	jsDateOffset
	jsDateFields
)

const (
	jsDateTagInvalid    = -6
	jsDateTagUnknown    = -5
	jsDateTagWhiteSpace = -4
	jsDateTagNumber     = -3
	jsDateTagSymbol     = -2
	jsDateTagEnd        = -1

	jsDateWordInvalid   = 0
	jsDateWordMonth     = 1
	jsDateWordZone      = 2
	jsDateWordSeparator = 3
	jsDateWordAmPm      = 4
)

type jsDateToken struct {
	tag    int
	length int
	value  int
}

func (t jsDateToken) isNumber() bool           { return t.tag == jsDateTagNumber }
func (t jsDateToken) isSymbol(c byte) bool     { return t.tag == jsDateTagSymbol && t.value == int(c) }
func (t jsDateToken) isEnd() bool              { return t.tag == jsDateTagEnd }
func (t jsDateToken) isWord() bool             { return t.tag >= 0 }
func (t jsDateToken) isWordKind(kind int) bool { return t.tag == kind }
func (t jsDateToken) isFixedNumber(n int) bool { return t.tag == jsDateTagNumber && t.length == n }
func (t jsDateToken) isSign() bool {
	return t.tag == jsDateTagSymbol && (t.value == '-' || t.value == '+')
}
func (t jsDateToken) sign() int { return 44 - t.value }
func (t jsDateToken) isZ() bool {
	return t.tag == jsDateWordZone && t.length == 1 && t.value == 0
}

var jsDateWords = []struct {
	prefix string
	kind   int
	value  int
}{
	{"jan", jsDateWordMonth, 1},
	{"feb", jsDateWordMonth, 2},
	{"mar", jsDateWordMonth, 3},
	{"apr", jsDateWordMonth, 4},
	{"may", jsDateWordMonth, 5},
	{"jun", jsDateWordMonth, 6},
	{"jul", jsDateWordMonth, 7},
	{"aug", jsDateWordMonth, 8},
	{"sep", jsDateWordMonth, 9},
	{"oct", jsDateWordMonth, 10},
	{"nov", jsDateWordMonth, 11},
	{"dec", jsDateWordMonth, 12},
	{"am\x00", jsDateWordAmPm, 0},
	{"pm\x00", jsDateWordAmPm, 12},
	{"ut\x00", jsDateWordZone, 0},
	{"utc", jsDateWordZone, 0},
	{"z\x00\x00", jsDateWordZone, 0},
	{"gmt", jsDateWordZone, 0},
	{"cdt", jsDateWordZone, -5},
	{"cst", jsDateWordZone, -6},
	{"edt", jsDateWordZone, -4},
	{"est", jsDateWordZone, -5},
	{"mdt", jsDateWordZone, -6},
	{"mst", jsDateWordZone, -7},
	{"pdt", jsDateWordZone, -7},
	{"pst", jsDateWordZone, -8},
	{"t\x00\x00", jsDateWordSeparator, 0},
}

type jsDateReader struct {
	text  []byte
	index int
	ch    byte
}

func (r *jsDateReader) next() {
	if r.index < len(r.text) {
		r.ch = r.text[r.index]
	} else {
		r.ch = 0
	}
	r.index++
}

func jsDateDigit(c byte) bool { return c >= '0' && c <= '9' }

func jsDateSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

func (r *jsDateReader) scan() jsDateToken {
	start := r.index
	if r.ch == 0 {
		return jsDateToken{jsDateTagEnd, 0, -1}
	}
	if jsDateDigit(r.ch) {
		n, digits := 0, 0
		for r.ch == '0' {
			r.next()
		}
		for jsDateDigit(r.ch) {
			if digits < 9 {
				n = n*10 + int(r.ch-'0')
			}
			digits++
			r.next()
		}
		return jsDateToken{jsDateTagNumber, r.index - start, n}
	}
	switch r.ch {
	case ':', '-', '+', '.', ')':
		c := r.ch
		r.next()
		return jsDateToken{jsDateTagSymbol, 1, int(c)}
	}
	if r.ch >= 'A' && !jsDateSpace(r.ch) {
		var prefix [3]byte
		length := 0
		for ; r.ch >= 'A' && !jsDateSpace(r.ch); r.next() {
			if length < 3 {
				prefix[length] = r.ch | 0x20
			}
			length++
		}
		for _, word := range jsDateWords {
			if string(prefix[:]) == word.prefix && (length <= 3 || word.kind == jsDateWordMonth) {
				return jsDateToken{word.kind, length, word.value}
			}
		}
		return jsDateToken{jsDateWordInvalid, length, 0}
	}
	if jsDateSpace(r.ch) {
		r.next()
		return jsDateToken{jsDateTagWhiteSpace, r.index - start, -1}
	}
	if r.ch == '(' {
		balance := 0
		for {
			if r.ch == ')' {
				balance--
			} else if r.ch == '(' {
				balance++
			}
			r.next()
			if balance <= 0 || r.ch == 0 {
				break
			}
		}
		return jsDateToken{jsDateTagUnknown, 1, -1}
	}
	r.next()
	return jsDateToken{jsDateTagUnknown, 1, -1}
}

type jsDateScanner struct {
	in   *jsDateReader
	peek jsDateToken
}

func (s *jsDateScanner) next() jsDateToken {
	token := s.peek
	s.peek = s.in.scan()
	return token
}

func (s *jsDateScanner) skipSymbol(c byte) bool {
	if s.peek.isSymbol(c) {
		s.peek = s.in.scan()
		return true
	}
	return false
}

func jsDateBetween(x, lo, hi int) bool { return x >= lo && x <= hi }

type jsDateZoneParts struct {
	sign, hour, minute int
}

func (z *jsDateZoneParts) set(hours int) {
	z.sign = 1
	if hours < 0 {
		z.sign = -1
	}
	z.hour = hours * z.sign
	z.minute = 0
}

func (z *jsDateZoneParts) setSign(sign int) {
	z.sign = 1
	if sign < 0 {
		z.sign = -1
	}
}

func (z *jsDateZoneParts) expecting(n int) bool {
	return z.hour != jsDateNone && z.minute == jsDateNone && jsDateBetween(n, 0, 59)
}

func (z *jsDateZoneParts) utc() bool   { return z.hour == 0 && z.minute == 0 }
func (z *jsDateZoneParts) empty() bool { return z.hour == jsDateNone }

func (z *jsDateZoneParts) write(out *[jsDateFields]float64) bool {
	if z.sign == jsDateNone {
		out[jsDateOffset] = math.NaN()
		return true
	}
	if z.hour == jsDateNone {
		z.hour = 0
	}
	if z.minute == jsDateNone {
		z.minute = 0
	}
	total := uint32(z.hour)*3600 + uint32(z.minute)*60
	if total > math.MaxInt32 {
		return false
	}
	seconds := int(total)
	if z.sign < 0 {
		seconds = -seconds
	}
	out[jsDateOffset] = float64(seconds)
	return true
}

type jsDateClock struct {
	comp       [4]int
	index      int
	hourOffset int
}

func (t *jsDateClock) empty() bool { return t.index == 0 }

func (t *jsDateClock) expecting(n int) bool {
	return (t.index == 1 && jsDateBetween(n, 0, 59)) || (t.index == 2 && jsDateBetween(n, 0, 59)) || (t.index == 3 && jsDateBetween(n, 0, 999))
}

func (t *jsDateClock) add(n int) bool {
	if t.index >= len(t.comp) {
		return false
	}
	t.comp[t.index] = n
	t.index++
	return true
}

func (t *jsDateClock) addFinal(n int) bool {
	if !t.add(n) {
		return false
	}
	for t.index < len(t.comp) {
		t.comp[t.index] = 0
		t.index++
	}
	return true
}

func (t *jsDateClock) write(out *[jsDateFields]float64) bool {
	for t.index < len(t.comp) {
		t.comp[t.index] = 0
		t.index++
	}
	hour, minute, second, millisecond := t.comp[0], t.comp[1], t.comp[2], t.comp[3]
	if t.hourOffset != jsDateNone {
		if !jsDateBetween(hour, 0, 12) {
			return false
		}
		hour %= 12
		hour += t.hourOffset
	}
	if !jsDateBetween(hour, 0, 23) || !jsDateBetween(minute, 0, 59) || !jsDateBetween(second, 0, 59) || !jsDateBetween(millisecond, 0, 999) {
		if hour != 24 || minute != 0 || second != 0 || millisecond != 0 {
			return false
		}
	}
	out[jsDateHour] = float64(hour)
	out[jsDateMinute] = float64(minute)
	out[jsDateSecond] = float64(second)
	out[jsDateMillisecond] = float64(millisecond)
	return true
}

type jsDateDayParts struct {
	comp       [3]int
	index      int
	namedMonth int
	iso        bool
}

func (d *jsDateDayParts) empty() bool { return d.index == 0 }

func (d *jsDateDayParts) add(n int) bool {
	if d.index >= len(d.comp) {
		return false
	}
	d.comp[d.index] = n
	d.index++
	return true
}

func (d *jsDateDayParts) write(out *[jsDateFields]float64) bool {
	if d.index < 1 {
		return false
	}
	for d.index < len(d.comp) {
		d.comp[d.index] = 1
		d.index++
	}
	year, month, day := 0, jsDateNone, jsDateNone
	if d.namedMonth == jsDateNone {
		if d.iso || !jsDateBetween(d.comp[0], 1, 31) {
			year, month, day = d.comp[0], d.comp[1], d.comp[2]
		} else {
			month, day, year = d.comp[0], d.comp[1], d.comp[2]
		}
	} else {
		month = d.namedMonth
		if !jsDateBetween(d.comp[0], 1, 31) {
			year, day = d.comp[0], d.comp[1]
		} else {
			day, year = d.comp[0], d.comp[1]
		}
	}
	if !d.iso {
		if jsDateBetween(year, 0, 49) {
			year += 2000
		} else if jsDateBetween(year, 50, 99) {
			year += 1900
		}
	}
	if year != int(int32(year)) || !jsDateBetween(month, 1, 12) || !jsDateBetween(day, 1, 31) {
		return false
	}
	out[jsDateYear] = float64(year)
	out[jsDateMonth] = float64(month - 1)
	out[jsDateDay] = float64(day)
	return true
}

func jsDateMilliseconds(token jsDateToken) int {
	number, length := token.value, token.length
	switch {
	case length == 1:
		number *= 100
	case length == 2:
		number *= 10
	case length > 3:
		if length > 9 {
			length = 9
		}
		factor := 1
		for length > 3 {
			factor *= 10
			length--
		}
		number /= factor
	}
	return number
}

func jsDateES5(scanner *jsDateScanner, day *jsDateDayParts, clock *jsDateClock, zone *jsDateZoneParts) jsDateToken {
	if scanner.peek.isSign() {
		signToken := scanner.next()
		if !scanner.peek.isFixedNumber(6) {
			return signToken
		}
		sign := signToken.sign()
		year := scanner.next().value
		if sign < 0 && year == 0 {
			return signToken
		}
		day.add(sign * year)
	} else if scanner.peek.isFixedNumber(4) {
		day.add(scanner.next().value)
	} else {
		return scanner.next()
	}
	if scanner.skipSymbol('-') {
		if !scanner.peek.isFixedNumber(2) || !jsDateBetween(scanner.peek.value, 1, 12) {
			return scanner.next()
		}
		day.add(scanner.next().value)
		if scanner.skipSymbol('-') {
			if !scanner.peek.isFixedNumber(2) || !jsDateBetween(scanner.peek.value, 1, 31) {
				return scanner.next()
			}
			day.add(scanner.next().value)
		}
	}
	invalid := jsDateToken{jsDateTagInvalid, 0, -1}
	if !scanner.peek.isWordKind(jsDateWordSeparator) {
		if !scanner.peek.isEnd() {
			return scanner.next()
		}
	} else {
		scanner.next()
		if !scanner.peek.isFixedNumber(2) || !jsDateBetween(scanner.peek.value, 0, 24) {
			return invalid
		}
		hourIs24 := scanner.peek.value == 24
		clock.add(scanner.next().value)
		if !scanner.skipSymbol(':') {
			return invalid
		}
		if !scanner.peek.isFixedNumber(2) || !jsDateBetween(scanner.peek.value, 0, 59) || (hourIs24 && scanner.peek.value > 0) {
			return invalid
		}
		clock.add(scanner.next().value)
		if scanner.skipSymbol(':') {
			if !scanner.peek.isFixedNumber(2) || !jsDateBetween(scanner.peek.value, 0, 59) || (hourIs24 && scanner.peek.value > 0) {
				return invalid
			}
			clock.add(scanner.next().value)
			if scanner.skipSymbol('.') {
				if !scanner.peek.isNumber() || (hourIs24 && scanner.peek.value > 0) {
					return invalid
				}
				clock.add(jsDateMilliseconds(scanner.next()))
			}
		}
		if scanner.peek.isZ() {
			scanner.next()
			zone.set(0)
		} else if scanner.peek.isSymbol('+') || scanner.peek.isSymbol('-') {
			if scanner.next().value == '+' {
				zone.setSign(1)
			} else {
				zone.setSign(-1)
			}
			if scanner.peek.isFixedNumber(4) {
				hourMinute := scanner.next().value
				hour, minute := hourMinute/100, hourMinute%100
				if !jsDateBetween(hour, 0, 23) || !jsDateBetween(minute, 0, 59) {
					return invalid
				}
				zone.hour, zone.minute = hour, minute
			} else {
				if !scanner.peek.isFixedNumber(2) || !jsDateBetween(scanner.peek.value, 0, 23) {
					return invalid
				}
				zone.hour = scanner.next().value
				if !scanner.skipSymbol(':') {
					return invalid
				}
				if !scanner.peek.isFixedNumber(2) || !jsDateBetween(scanner.peek.value, 0, 59) {
					return invalid
				}
				zone.minute = scanner.next().value
			}
		}
		if !scanner.peek.isEnd() {
			return invalid
		}
	}
	if zone.empty() && clock.empty() {
		zone.set(0)
	}
	day.iso = true
	return jsDateToken{jsDateTagEnd, 0, -1}
}

func jsDateParse(text []byte, out *[jsDateFields]float64) bool {
	in := &jsDateReader{text: text}
	in.next()
	scanner := &jsDateScanner{in: in}
	scanner.peek = in.scan()
	zone := &jsDateZoneParts{sign: jsDateNone, hour: jsDateNone, minute: jsDateNone}
	clock := &jsDateClock{hourOffset: jsDateNone}
	day := &jsDateDayParts{namedMonth: jsDateNone}
	token := jsDateES5(scanner, day, clock, zone)
	if token.tag == jsDateTagInvalid {
		return false
	}
	readNumber := !day.empty()
	for ; !token.isEnd(); token = scanner.next() {
		switch {
		case token.isNumber():
			readNumber = true
			n := token.value
			if scanner.skipSymbol(':') {
				if scanner.skipSymbol(':') {
					if !clock.empty() {
						return false
					}
					clock.add(n)
					clock.add(0)
				} else {
					if !clock.add(n) {
						return false
					}
					if scanner.peek.isSymbol('.') {
						scanner.next()
					}
				}
			} else if scanner.skipSymbol('.') && clock.expecting(n) {
				clock.add(n)
				if !scanner.peek.isNumber() {
					return false
				}
				ms := jsDateMilliseconds(scanner.next())
				if ms < 0 {
					return false
				}
				clock.addFinal(ms)
			} else if zone.expecting(n) {
				zone.minute = n
			} else if clock.expecting(n) {
				clock.addFinal(n)
				peek := scanner.peek
				if !peek.isEnd() && peek.tag != jsDateTagWhiteSpace && !peek.isZ() && !peek.isSign() {
					return false
				}
			} else {
				if !day.add(n) {
					return false
				}
				scanner.skipSymbol('-')
			}
		case token.isWord():
			kind, value := token.tag, token.value
			switch {
			case kind == jsDateWordAmPm && !clock.empty():
				clock.hourOffset = value
			case kind == jsDateWordMonth:
				day.namedMonth = value
				scanner.skipSymbol('-')
			case kind == jsDateWordZone && readNumber:
				zone.set(value)
			default:
				if readNumber || scanner.peek.isNumber() {
					return false
				}
			}
		case token.isSign() && (zone.utc() || !clock.empty()):
			zone.setSign(token.sign())
			n, length := 0, 0
			if scanner.peek.isNumber() {
				number := scanner.next()
				n, length = number.value, number.length
			}
			readNumber = true
			switch {
			case scanner.peek.isSymbol(':'):
				zone.hour, zone.minute = n, jsDateNone
			case length == 1 || length == 2:
				zone.hour, zone.minute = n, 0
			case length == 3 || length == 4:
				zone.hour, zone.minute = n/100, n%100
			default:
				return false
			}
		case (token.isSign() || token.isSymbol(')')) && readNumber:
			return false
		}
	}
	return day.write(out) && clock.write(out) && zone.write(out)
}

const (
	jsDateMsPerDay      = 86400000.0
	jsDateMaxTime       = 8.64e15
	jsDateMaxLocalTime  = jsDateMaxTime + jsDateMsPerDay*30
	jsDateYearDelta     = 399999
	jsDateBaseDayOfYear = 365*(1970+jsDateYearDelta) + (1970+jsDateYearDelta)/4 - (1970+jsDateYearDelta)/100 + (1970+jsDateYearDelta)/400
)

var (
	jsDateMonthDays     = [12]int{0, 31, 59, 90, 120, 151, 181, 212, 243, 273, 304, 334}
	jsDateLeapMonthDays = [12]int{0, 31, 60, 91, 121, 152, 182, 213, 244, 274, 305, 335}
)

func jsDateInteger(x float64) float64 {
	if math.IsNaN(x) || x == 0 {
		return 0
	}
	if math.IsInf(x, 0) {
		return x
	}
	if x > 0 {
		return math.Floor(x) + 0
	}
	return math.Ceil(x) + 0
}

func jsDateMakeDay(year, month, date float64) float64 {
	if year < -1000000 || year > 1000000 || month < -10000000 || month > 10000000 || math.IsNaN(year) || math.IsNaN(month) || math.IsNaN(date) || math.IsInf(date, 0) {
		return math.NaN()
	}
	y, m := int(year), int(month)
	y += m / 12
	m %= 12
	if m < 0 {
		m += 12
		y--
	}
	shifted := y + jsDateYearDelta
	days := 365*shifted + shifted/4 - shifted/100 + shifted/400 - jsDateBaseDayOfYear
	if y%4 != 0 || (y%100 == 0 && y%400 != 0) {
		days += jsDateMonthDays[m]
	} else {
		days += jsDateLeapMonthDays[m]
	}
	return float64(days-1) + jsDateInteger(date)
}

func jsDateValue(text []byte) float64 {
	var out [jsDateFields]float64
	if !jsDateParse(text, &out) {
		return math.NaN()
	}
	day := jsDateMakeDay(out[jsDateYear], out[jsDateMonth], out[jsDateDay])
	clock := out[jsDateHour]*3600000 + out[jsDateMinute]*60000 + out[jsDateSecond]*1000 + out[jsDateMillisecond]
	if math.IsNaN(day) {
		return math.NaN()
	}
	date := clock + day*jsDateMsPerDay
	if math.IsNaN(out[jsDateOffset]) {
		if date < -jsDateMaxLocalTime || date > jsDateMaxLocalTime {
			return math.NaN()
		}
		date -= float64(jsDateLocalOffset(int64(date)))
	} else {
		date -= out[jsDateOffset] * 1000
	}
	if date < -jsDateMaxTime || date > jsDateMaxTime {
		return math.NaN()
	}
	return jsDateInteger(date)
}

func jsDateLocalOffset(local int64) int64 {
	if local < -jsDateMaxTime || local > jsDateMaxTime {
		local = jsDateEquivalentTime(local)
	}
	at := time.UnixMilli(local).In(time.Local)
	_, offset := at.Zone()
	at = time.UnixMilli(local - int64(offset)*1000).In(time.Local)
	for range 8 {
		_, offset = at.Zone()
		start, end := at.ZoneBounds()
		if !start.IsZero() {
			_, before := start.Add(-time.Nanosecond).Zone()
			if local < start.UnixMilli()+int64(max(before, offset))*1000 {
				at = start.Add(-time.Nanosecond)
				continue
			}
		}
		if !end.IsZero() {
			_, after := end.Zone()
			if local >= end.UnixMilli()+int64(max(offset, after))*1000 {
				at = end
				continue
			}
		}
		break
	}
	return int64(offset) * 1000
}

func jsDateEquivalentTime(ms int64) int64 {
	const msPerDay = int64(jsDateMsPerDay)
	days := ms / msPerDay
	if ms%msPerDay < 0 {
		days--
	}
	within := ms - days*msPerDay
	civil := time.Unix(days*86400, 0).UTC()
	year := civil.Year()
	leap := year%4 == 0 && (year%100 != 0 || year%400 == 0)
	weekDay := int(time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC).Weekday())
	recent := 1967
	if leap {
		recent = 1956
	}
	recent += (weekDay * 12) % 28
	equivalent := 2008 + (recent+3*28-2008)%28
	newDays := time.Date(equivalent, civil.Month(), civil.Day(), 0, 0, 0, 0, time.UTC).Unix() / 86400
	return newDays*msPerDay + within
}
