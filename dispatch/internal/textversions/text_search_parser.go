package textversions

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type tsParser struct {
	text          string
	end, limit    int
	after         byte
	world         tsWorld
	stack         []tsPosition
	wanthost      bool
	steps         *int
	maxSteps      int
	start, length int
	token         tsToken
	class         tsClass
}

type tsPosition struct {
	pos, length, charLen int
	state                tsState
	resume               int
}

func (p *tsParser) get() bool {
	top := p.stack[len(p.stack)-1]
	if top.pos >= p.limit {
		return false
	}
	top.resume = 0
	p.stack = append(p.stack[:0], top)
	p.start = top.pos
	var action *tsAction
	for p.stack[len(p.stack)-1].pos <= p.limit {
		if *p.steps++; *p.steps > p.maxSteps {
			return false
		}
		current := &p.stack[len(p.stack)-1]
		var key int
		current.charLen, p.class, key = p.charAt(current.pos)
		actions := tsActions[current.state]
		index := 0
		switch {
		case current.resume > 0:
			index, current.resume = current.resume, 0
		case key >= 0:
			index = int(tsFirst[current.state][key])
		}
		for actions[index].test != testOther && !p.is(&actions[index]) {
			index++
		}
		action = &actions[index]
		switch action.special {
		case specialFURL:
			p.wanthost = true
			current.pos -= current.length
		case specialHyphen:
			current.pos -= current.length
		case specialVerVersion:
			current.pos -= current.length
			current.length = 0
		}
		if action.flags&tsBingo != 0 {
			p.length, p.token = current.length, action.token
			current.length = 0
		}
		switch n := len(p.stack); {
		case action.flags&tsPop != 0:
			p.stack = p.stack[:n-1]
		case action.flags&tsPush != 0:
			current.resume = index + 1
			pushed := *current
			pushed.resume = 0
			p.stack = append(p.stack, pushed)
		case action.flags&tsClear != 0:
			p.stack[n-2] = p.stack[n-1]
			p.stack = p.stack[:n-1]
		case action.flags&tsClearAll != 0:
			p.stack[0] = p.stack[n-1]
			p.stack = p.stack[:1]
		}
		current = &p.stack[len(p.stack)-1]
		if action.to != tsNull {
			current.state = action.to
		}
		if action.flags&tsBingo != 0 || current.pos >= p.limit && action.flags&tsRerun == 0 {
			break
		}
		if action.flags&(tsRerun|tsPop) != 0 {
			continue
		}
		current.pos += current.charLen
		current.length += current.charLen
	}
	return action != nil && action.flags&tsBingo != 0
}

func (p *tsParser) charAt(pos int) (int, tsClass, int) {
	switch {
	case pos >= p.limit:
		return 0, 0, utf8.RuneSelf
	case pos == p.end:
		return 1, asciiClasses[p.after], int(p.after)
	case p.text[pos] < utf8.RuneSelf:
		return 1, asciiClasses[p.text[pos]], int(p.text[pos])
	}
	r, size := utf8.DecodeRuneInString(p.text[pos:p.end])
	return size, tsClassOf(r, p.world), -1
}

var tsFirst = func() (first [tsNull][utf8.RuneSelf + 1]uint8) {
	for state, actions := range tsActions {
		for key := range utf8.RuneSelf + 1 {
			var class tsClass
			if key < utf8.RuneSelf {
				class = asciiClasses[key]
			}
			index := 0
			for {
				a := actions[index]
				if a.test == testOther || a.test >= testStopHost ||
					a.test == testEOF && key == utf8.RuneSelf ||
					a.test == testEq && key == int(a.c) ||
					a.test == testClass && class&a.class != 0 ||
					a.test == testNotAlnum && class&(clAlpha|clDigit) == 0 {
					break
				}
				index++
			}
			first[state][key] = uint8(index)
		}
	}
	return first
}()

func (p *tsParser) is(a *tsAction) bool {
	current := &p.stack[len(p.stack)-1]
	switch a.test {
	case testEOF:
		return current.pos >= p.limit
	case testEq:
		return current.charLen == 1 && p.byteAt(current.pos) == a.c
	case testClass:
		return p.class&a.class != 0
	case testNotAlnum:
		return p.class&(clAlpha|clDigit) == 0
	case testStopHost:
		stop := p.wanthost
		p.wanthost = false
		return stop
	case testHost:
		return p.host(current)
	case testURLPath:
		return p.urlPath(current)
	}
	return true
}

func (p *tsParser) byteAt(pos int) byte {
	if pos == p.end {
		return p.after
	}
	return p.text[pos]
}

func (p *tsParser) host(current *tsPosition) bool {
	sub := tsParser{
		text: p.text, end: p.end, limit: p.limit, after: p.after, world: p.world,
		steps: p.steps, maxSteps: p.maxSteps, wanthost: true,
		stack: append(p.stack[len(p.stack):], tsPosition{pos: current.pos, state: tsBase}),
	}
	if !sub.get() || sub.token != tokHost {
		return false
	}
	current.pos += sub.length
	current.length += sub.length
	current.charLen = sub.stack[len(sub.stack)-1].charLen
	return true
}

func (p *tsParser) urlPath(current *tsPosition) bool {
	pos := current.pos
	for pos < p.limit && isURLChar(p.byteAt(pos)) {
		pos++
	}
	*p.steps += pos - current.pos
	if pos == current.pos {
		return false
	}
	current.length += pos - current.pos
	current.pos = pos
	current.charLen, _, _ = p.charAt(pos)
	return true
}

type tsWorld uint8

const (
	tsC tsWorld = iota
	tsGlibc
)

type tsClass uint8

const (
	clASCIILetter tsClass = 1 << iota
	clAlpha
	clDigit
	clSpace
	clSpecial
	clXDigit
	clURL
)

var asciiClasses = func() (classes [utf8.RuneSelf]tsClass) {
	for c := range classes {
		b := byte(c)
		switch {
		case 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z':
			classes[c] = clASCIILetter | clAlpha
			if 'a' <= b|0x20 && b|0x20 <= 'f' {
				classes[c] |= clXDigit
			}
		case '0' <= b && b <= '9':
			classes[c] = clDigit | clXDigit
		case b == ' ' || '\t' <= b && b <= '\r':
			classes[c] = clSpace
		}
		if isURLChar(b) {
			classes[c] |= clURL
		}
	}
	return classes
}()

func tsClassOf(r rune, w tsWorld) tsClass {
	switch {
	case r < utf8.RuneSelf:
		return asciiClasses[r]
	case w == tsC:
		return clAlpha
	}
	return glibcClass(r)
}

func glibcClass(r rune) tsClass {
	switch {
	case unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.In(r, unicode.Nl, unicode.Other_Alphabetic):
		return clAlpha
	case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		return clSpecial
	case unicode.In(r, unicode.Zl, unicode.Zp), unicode.Is(unicode.Zs, r) && r != '\u00a0' && r != '\u2007' && r != '\u202f':
		return clSpace
	}
	return 0
}

func isURLChar(c byte) bool {
	return 0x21 <= c && c <= 0x7e && strings.IndexByte("\"<>\\^`{|}", c) < 0
}

func isBreak(c byte) bool {
	return c < utf8.RuneSelf && !isURLChar(c)
}
