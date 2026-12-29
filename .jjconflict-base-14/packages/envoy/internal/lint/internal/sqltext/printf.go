package sqltext

import (
	"strings"
	"unicode/utf8"
)

type Printf struct {
	next      int
	known     bool
	arguments int
}

func NewPrintf(arguments int) Printf {
	return Printf{known: true, arguments: max(arguments, 0)}
}

func (p *Printf) Directive(text string, at int) (verb rune, end, argument int) {
	i := at + 1
	good := true
	index := func() bool {
		if i >= len(text) || text[i] != '[' {
			return false
		}
		n, size, ok := argumentIndex(text[i:])
		i += size
		if ok && n >= 0 && (!p.known || n < p.arguments) {
			p.next = n
		} else {
			good = false
		}
		return ok
	}
	star := func() bool {
		if i >= len(text) || text[i] != '*' {
			return false
		}
		i++
		if !p.known || p.next < p.arguments {
			p.next++
		}
		return true
	}
	for i < len(text) && strings.IndexByte("#0+- ", text[i]) >= 0 {
		i++
	}
	afterIndex := index()
	if star() {
		afterIndex = false
	} else {
		var width bool
		_, width, i = number(text, i, len(text))
		if afterIndex && width {
			good = false
		}
	}
	if i+1 < len(text) && text[i] == '.' {
		i++
		if afterIndex {
			good = false
		}
		afterIndex = index()
		if star() {
			afterIndex = false
		} else {
			_, _, i = number(text, i, len(text))
		}
	}
	if !afterIndex {
		index()
	}
	if i >= len(text) {
		return 0, i, -1
	}
	verb, size := utf8.DecodeRuneInString(text[i:])
	if verb == '%' || !good {
		return verb, i + size, -1
	}
	argument = p.next
	if !p.known || p.next < p.arguments {
		p.next++
	}
	return verb, i + size, argument
}

func argumentIndex(text string) (index, size int, ok bool) {
	closing := strings.IndexByte(text, ']')
	if len(text) < 3 || closing < 0 {
		return 0, 1, false
	}
	n, ok, after := number(text, 1, closing)
	if !ok || after != closing {
		return 0, closing + 1, false
	}
	return n - 1, closing + 1, true
}

func number(text string, start, end int) (n int, isNumber bool, after int) {
	if start >= end {
		return 0, false, end
	}
	for after = start; after < end && '0' <= text[after] && text[after] <= '9'; after++ {
		if n > 1_000_000 {
			return 0, false, end
		}
		n = n*10 + int(text[after]-'0')
		isNumber = true
	}
	return n, isNumber, after
}
