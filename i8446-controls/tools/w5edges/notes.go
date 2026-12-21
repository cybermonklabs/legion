package main

import (
	"fmt"
	"path"
	"strconv"
	"strings"

	"i8446controls/tools/internal/gitobj"
)

type note struct {
	id, parent     string
	paths, depends []string
}

func parseNote(id string, body []byte) (note, error) {
	n := note{id: id}
	lines := strings.Split(strings.TrimPrefix(string(body), "\ufeff"), "\n")
	if len(lines) == 0 || strings.TrimSuffix(lines[0], "\r") != "---" {
		return n, nil
	}
	key := ""
	for _, line := range lines[1:] {
		line = strings.TrimSuffix(line, "\r")
		if line == "---" {
			return n, nil
		}
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		if strings.HasPrefix(s, "- ") {
			value, err := scalar(strings.TrimSpace(s[2:]))
			if err != nil {
				return n, err
			}
			switch key {
			case "paths":
				n.paths = append(n.paths, value)
			case "depends_on":
				n.depends = append(n.depends, value)
			default:
				return n, fmt.Errorf("%s: unexpected list item %q", id, s)
			}
			continue
		}
		k, v, ok := strings.Cut(s, ":")
		if !ok {
			return n, fmt.Errorf("%s: unsupported front matter %q", id, s)
		}
		key = k
		v = strings.TrimSpace(v)
		switch key {
		case "parent":
			value, err := scalar(v)
			if err != nil {
				return n, err
			}
			n.parent = value
		case "paths", "depends_on":
			if v == "" {
				continue
			}
			if !strings.HasPrefix(v, "[") || !strings.HasSuffix(v, "]") {
				return n, fmt.Errorf("%s: %s needs a flow or block list", id, key)
			}
			var values []string
			for _, raw := range splitList(v[1 : len(v)-1]) {
				value, err := scalar(strings.TrimSpace(raw))
				if err != nil {
					return n, err
				}
				if value != "" {
					values = append(values, value)
				}
			}
			if key == "paths" {
				n.paths = values
			} else {
				n.depends = values
			}
		case "title", "external":
		default:
			return n, fmt.Errorf("%s: unknown front matter key %q", id, key)
		}
	}
	return n, fmt.Errorf("%s: unclosed front matter", id)
}

func splitList(s string) []string {
	var result []string
	quote := rune(0)
	start := 0
	escaped := false
	for i, c := range s {
		if escaped {
			escaped = false
			continue
		}
		if quote == '"' && c == '\\' {
			escaped = true
			continue
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			continue
		}
		if c == ',' {
			result = append(result, s[start:i])
			start = i + 1
		}
	}
	return append(result, s[start:])
}

func scalar(s string) (string, error) {
	if strings.HasPrefix(s, "\"") {
		return strconv.Unquote(s)
	}
	if strings.HasPrefix(s, "'") {
		if !strings.HasSuffix(s, "'") || len(s) < 2 {
			return "", fmt.Errorf("unclosed scalar %q", s)
		}
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'"), nil
	}
	if at := strings.Index(s, " #"); at >= 0 {
		s = s[:at]
	}
	return strings.TrimSpace(s), nil
}

func owner(file string, notes map[string]note) string {
	best := -1
	result := ""
	tied := false
	for id, n := range notes {
		for _, p := range n.paths {
			if file != p && !strings.HasPrefix(file, p+"/") {
				continue
			}
			if len(p) > best {
				best = len(p)
				result = id
				tied = false
			} else if len(p) == best && id != result {
				tied = true
			}
		}
	}
	if tied {
		return ""
	}
	return result
}

func readNotes(r *gitobj.Repo, rev string, files []string) (map[string]note, error) {
	notes := map[string]note{}
	for _, file := range files {
		if path.Dir(file) != ".dispatch/architecture" || !strings.HasSuffix(file, ".md") {
			continue
		}
		body, err := r.File(rev, file)
		if err != nil {
			return nil, err
		}
		id := strings.TrimSuffix(path.Base(file), ".md")
		n, err := parseNote(id, body)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		notes[id] = n
	}
	return notes, nil
}

func has(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
