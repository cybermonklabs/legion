package main

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

var (
	jjRefLine    = regexp.MustCompile(`^  (?:bookmark|tag): .+ \[(.+)\]$`)
	jjRefActions = []*regexp.Regexp{
		regexp.MustCompile(`^add to ([0-9a-f]+)$`),
		regexp.MustCompile(`^move (?:forward|backward|sideways) from [0-9a-f]+ to ([0-9a-f]+)$`),
		regexp.MustCompile(`^delete from [0-9a-f]+$`),
	}
	jjOldRefLines = []*regexp.Regexp{
		regexp.MustCompile(`^  Add (?:bookmark|tag) .+ to ([0-9a-f]+)$`),
		regexp.MustCompile(`^  Move (?:forward|backward|sideways) (?:bookmark|tag) .+ from [0-9a-f]+ to ([0-9a-f]+)$`),
		regexp.MustCompile(`^  Delete (?:bookmark|tag) .+ from [0-9a-f]+$`),
	}
	jjNoAuthorRefusal = regexp.MustCompile(`^Error: Won't push commit ([0-9a-f]+) since it has no author and/or committer set$`)
)

func parseJJDryRun(stderr string) ([]string, error) {
	var sends []string
	heading, placed := "", 0
	blocks, nothing := 0, false
	end := func() error {
		if heading != "" && placed == 0 {
			return errors.New(heading + " with no line under it")
		}
		heading = ""
		return nil
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(stderr, "\n"), "\n") {
		switch {
		case heading != "" && strings.HasPrefix(line, "  "):
			id, ok := parseJJRefLine(line)
			if !ok {
				return nil, errors.New(strings.TrimSpace(line))
			}
			placed++
			if id != "" && !slices.Contains(sends, id) {
				sends = append(sends, id)
			}
		case strings.HasPrefix(line, "Changes to push to ") && strings.HasSuffix(line, ":"):
			if err := end(); err != nil {
				return nil, err
			}
			heading, placed = line, 0
			blocks++
		default:
			if err := end(); err != nil {
				return nil, err
			}
			nothing = nothing || line == "Nothing changed." || line == "Dry-run requested, not pushing."
		}
	}
	if err := end(); err != nil {
		return nil, err
	}
	if blocks == 0 && !nothing {
		return nil, errors.New("the dry run printed neither a block of changes nor `Nothing changed.` nor `Dry-run requested, not pushing.`")
	}
	return sends, nil
}

func parseJJRefLine(line string) (id string, ok bool) {
	shapes := jjOldRefLines
	if parts := jjRefLine.FindStringSubmatch(line); parts != nil {
		line, shapes = parts[1], jjRefActions
	}
	for _, shape := range shapes {
		if parts := shape.FindStringSubmatch(line); parts != nil {
			if len(parts) > 1 {
				return parts[1], true
			}
			return "", true
		}
	}
	return "", false
}

func jjNoAuthorCommit(stderr string) (id, line string, ok bool) {
	for l := range strings.SplitSeq(stderr, "\n") {
		if parts := jjNoAuthorRefusal.FindStringSubmatch(l); parts != nil {
			return parts[1], l, true
		}
	}
	return "", "", false
}
