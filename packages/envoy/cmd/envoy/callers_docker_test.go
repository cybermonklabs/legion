package main

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

var dockerInstruction = regexp.MustCompile(`(?i)^\s*(ONBUILD\s+)?(HEALTHCHECK(?:\s+--\S+)*\s+)?(RUN|CMD|ENTRYPOINT)\s+`)

var dockerFrom = regexp.MustCompile(`(?i)^[ \t]*FROM[ \t]`)

var dockerHeredoc = regexp.MustCompile(`^<<(-?)(["']?)([A-Za-z_][A-Za-z0-9_]*)(["']?)`)

func execForm(t span) ([]word, bool) {
	toks := lexJS(t, true)
	if len(toks) < 2 || toks[0].kind != '[' || toks[len(toks)-1].kind != ']' {
		return nil, false
	}
	var ws []word
	for k := 1; k < len(toks)-1; k++ {
		switch toks[k].kind {
		case 's':
			ws = append(ws, literalWord(&toks[k]))
		case ',':
		default:
			return nil, false
		}
	}
	return ws, true
}

func (r *reader) dockerfile(t span) {
	s := t.s
	var entrypoint, cmd []word
	stage := func() {
		if len(entrypoint) > 0 && len(cmd) > 0 {
			r.argv(append(slices.Clone(entrypoint), cmd...), commandObject, nil)
		}
		entrypoint, cmd = nil, nil
	}
	for start := 0; start < len(s); {
		end := start
		for {
			j := strings.IndexByte(s[end:], '\n')
			if j < 0 {
				end = len(s)
				break
			}
			if !strings.HasSuffix(strings.TrimRight(s[end:end+j], " \t\r"), "\\") {
				end += j
				break
			}
			end += j + 1
		}
		next := end + 1
		flat := []byte(s[start:end])
		for k := range flat {
			if flat[k] == '\\' && k+1 < len(flat) && (flat[k+1] == '\n' || flat[k+1] == '\r') {
				flat[k] = ' '
			}
			if flat[k] == '\n' || flat[k] == '\r' {
				flat[k] = ' '
			}
		}
		if dockerFrom.Match(flat) {
			stage()
		}
		if m := dockerInstruction.FindSubmatchIndex(flat); m != nil {
			k := m[1]
			for strings.HasPrefix(string(flat[k:]), "--") {
				for k < len(flat) && !blank(flat[k]) && flat[k] != '\n' {
					k++
				}
				for k < len(flat) && (blank(flat[k]) || flat[k] == '\n') {
					k++
				}
			}
			text := t.sub(start+k, end)
			own := m[2] < 0 && m[4] < 0
			instruction := strings.ToUpper(string(flat[m[6]:m[7]]))
			switch h := dockerHeredoc.FindStringSubmatch(text.s); {
			case h != nil && instruction == "RUN":
				after := strings.Fields(text.s[len(h[0]):])
				script := len(after) == 0 || shells[path.Base(after[0])]
				if !script {
					r.shell(text, shellCommand, 0)
				}
				body := min(next, len(s))
				for next < len(s) {
					lineEnd := strings.IndexByte(s[next:], '\n')
					if lineEnd < 0 {
						lineEnd = len(s) - next
					}
					line := strings.TrimRight(s[next:next+lineEnd], "\r")
					if h[1] == "-" {
						line = strings.TrimLeft(line, "\t")
					}
					if line == h[3] {
						break
					}
					next += lineEnd + 1
				}
				if script && body < next {
					r.shell(t.sub(body, min(next, len(s))), shellCommand, 0)
				}
				if j := strings.IndexByte(s[min(next, len(s)):], '\n'); j >= 0 {
					next += j + 1
				} else {
					next = len(s)
				}
			case strings.HasPrefix(text.s, "["):
				r.tokens(lexJS(text, true), false)
				if ws, ok := execForm(text); ok && own && instruction == "ENTRYPOINT" {
					entrypoint = ws
				} else if ok && own && instruction == "CMD" {
					cmd = ws
				}
			default:
				r.shell(text, shellCommand, 0)
			}
		}
		start = next
	}
	stage()
}
