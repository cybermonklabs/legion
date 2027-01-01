package join

import (
	"regexp"
	"strings"
)

var (
	varSeg  = regexp.MustCompile(`^\{[^}.]*\}$`)
	restSeg = regexp.MustCompile(`^\{[^}]*\.\.\.\}$`)
)

func segments(p string) []string {
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func subjectMatch(a, b, sep string) bool {
	x, y := strings.Split(a, sep), strings.Split(b, sep)
	i := 0
	for ; i < len(x) && i < len(y); i++ {
		if x[i] == ">" || y[i] == ">" {
			return true
		}
		if x[i] != "*" && y[i] != "*" && x[i] != y[i] {
			return false
		}
	}
	return len(x) == len(y)
}

func noFixedWord(name, sep string) bool {
	for _, t := range strings.Split(name, sep) {
		if t != "*" && t != ">" {
			return false
		}
	}
	return true
}

func routeSpecificity(route string) [4]int {
	method, p, _ := strings.Cut(route, " ")
	segs := segments(p)
	subtree := strings.HasSuffix(p, "/")
	literal := 0
	for _, s := range segs {
		if restSeg.MatchString(s) {
			subtree = true
		} else if !varSeg.MatchString(s) {
			literal++
		}
	}
	b := func(x bool) int {
		if x {
			return 1
		}
		return 0
	}
	return [4]int{b(!subtree), literal, len(segs), b(method != "*")}
}

func lessSpec(a, b [4]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func routeMatch(call, served string) bool {
	mc, pc, _ := strings.Cut(call, " ")
	ms, ps, _ := strings.Cut(served, " ")
	if ms != "*" && mc != "*" && mc != ms {
		return false
	}
	c, s := segments(pc), segments(ps)
	subtree := strings.HasSuffix(ps, "/")
	for i, seg := range s {
		if restSeg.MatchString(seg) {
			return len(c) > i
		}
		if i >= len(c) {
			return false
		}
		if !(seg == c[i] || varSeg.MatchString(seg)) {
			return false
		}
	}
	if len(c) == len(s) {
		return true
	}
	if !subtree || len(c) <= len(s) {
		return false
	}
	for _, x := range c[len(s):] {
		if !varSeg.MatchString(x) {
			return false
		}
	}
	return true
}

func routeMatchLiteral(call, served string) bool {
	mc, pc, _ := strings.Cut(call, " ")
	ms, ps, _ := strings.Cut(served, " ")
	if ms != "*" && mc != "*" && mc != ms {
		return false
	}
	c, s := segments(pc), segments(ps)
	if len(c) != len(s) {
		return false
	}
	anyVar := false
	for i := range c {
		if varSeg.MatchString(c[i]) {
			anyVar = true
		}
		if !(c[i] == s[i] || varSeg.MatchString(c[i]) || varSeg.MatchString(s[i])) {
			return false
		}
	}
	return anyVar
}

func routeMatchSlashed(call, served string) bool {
	mc, pc, _ := strings.Cut(call, " ")
	ms, ps, _ := strings.Cut(served, " ")
	if ms != "*" && mc != "*" && mc != ms {
		return false
	}
	c, s := segments(pc), segments(ps)
	subtree := strings.HasSuffix(ps, "/")
	var walk func(i, j int) bool
	walk = func(i, j int) bool {
		if j == len(s) {
			return i == len(c) || (subtree && i < len(c))
		}
		if restSeg.MatchString(s[j]) {
			return i < len(c)
		}
		if i == len(c) {
			return false
		}
		if varSeg.MatchString(c[i]) {
			for k := j + 1; k <= len(s); k++ {
				if walk(i+1, k) {
					return true
				}
			}
			return subtree
		}
		return (c[i] == s[j] || varSeg.MatchString(s[j])) && walk(i+1, j+1)
	}
	return walk(0, 0)
}

func routeExact(served string) bool {
	_, p, _ := strings.Cut(served, " ")
	if strings.HasSuffix(p, "/") {
		return false
	}
	for _, s := range segments(p) {
		if restSeg.MatchString(s) {
			return false
		}
	}
	return true
}

func requestName(call, served string) string {
	mc, pc, ok := strings.Cut(call, " ")
	ms, ps, _ := strings.Cut(served, " ")
	if ms != "*" || !ok || mc == "" || mc == "*" {
		return served
	}
	c, s := segments(pc), segments(ps)
	out := make([]string, 0, len(c))
	for i, seg := range c {
		if i < len(s) && restSeg.MatchString(s[i]) {
			out = append(out, c[i:]...)
			break
		}
		if i < len(s) && varSeg.MatchString(s[i]) {
			seg = s[i]
		}
		out = append(out, seg)
	}
	p := "/" + strings.Join(out, "/")
	if len(out) > 0 && strings.HasSuffix(pc, "/") {
		p += "/"
	}
	return mc + " " + p
}

func namesMatch(family, a, b string) bool {
	switch family {
	case "nats", "nats-kv":
		if noFixedWord(a, ".") || noFixedWord(b, ".") {
			return false
		}
		return subjectMatch(a, b, ".")
	case "http":
		return routeMatch(a, b)
	case "process":
		if noFixedWord(a, " ") || noFixedWord(b, " ") {
			return false
		}
		return subjectMatch(a, b, " ")
	}
	return a == b
}

func split(route string) (method string, segs []string, subtree bool) {
	method, p, _ := strings.Cut(route, " ")
	return method, segments(p), (strings.HasSuffix(p, "/") && p != "/") || p == "/"
}

func takes(call, served string, lenient bool) bool {
	mc, c, _ := split(call)
	ms, s, subtree := split(served)
	if ms != "*" && mc != "*" && mc != ms {
		return false
	}
	for i, seg := range s {
		if restSeg.MatchString(seg) {
			return len(c) > i
		}
		if i >= len(c) {
			return false
		}
		if varSeg.MatchString(seg) || seg == c[i] || (lenient && varSeg.MatchString(c[i])) {
			continue
		}
		return false
	}
	if len(c) == len(s) {
		return true
	}
	if !subtree || len(c) <= len(s) {
		return false
	}
	for _, x := range c[len(s):] {
		if !varSeg.MatchString(x) {
			return false
		}
	}
	return true
}

func exactRoute(route string) bool {
	_, segs, subtree := split(route)
	if subtree {
		return false
	}
	for _, x := range segs {
		if restSeg.MatchString(x) {
			return false
		}
	}
	return true
}

func within(q, p string) bool {
	mq, qs, qsub := split(q)
	mp, ps, psub := split(p)
	if mp != "*" && mp != mq {
		return false
	}
	qrest := -1
	for j, x := range qs {
		if restSeg.MatchString(x) {
			qrest = j
			break
		}
	}
	for i, seg := range ps {
		if restSeg.MatchString(seg) {
			return len(qs) > i && (qrest < 0 || qrest >= i)
		}
		if i >= len(qs) || restSeg.MatchString(qs[i]) {
			return false
		}
		if !varSeg.MatchString(seg) && qs[i] != seg {
			return false
		}
	}
	if qsub || qrest >= 0 {
		return psub && len(qs) >= len(ps)
	}
	return (len(qs) == len(ps) && !psub) || (psub && len(qs) > len(ps))
}

func moreSpecific(q, p string) bool { return within(q, p) && !within(p, q) }
