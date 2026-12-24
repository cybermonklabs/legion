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
	jjDryRunEnds      = []string{"Nothing changed.", "Dry-run requested, not pushing."}
)

func parseJJDryRun(stderr string) ([]string, error) {
	var sends []string
	heading, placed := "", 0
	blocks, ended := 0, false
	closeBlock := func() error {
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
			if err := closeBlock(); err != nil {
				return nil, err
			}
			heading, placed = line, 0
			blocks++
		default:
			// jj prints indented lines of its own outside a block, such as a skipped commit's summary,
			// so a line is refused by what it says: a line of changes, whatever its indent.
			shaped := "  " + strings.TrimLeft(line, " \t")
			if _, ok := parseJJRefLine(shaped); ok || jjRefLine.MatchString(shaped) {
				return nil, errors.New("a line of changes under no `Changes to push to` heading: " + strings.TrimSpace(line))
			}
			if err := closeBlock(); err != nil {
				return nil, err
			}
			ended = ended || slices.Contains(jjDryRunEnds, line)
		}
	}
	if err := closeBlock(); err != nil {
		return nil, err
	}
	if blocks == 0 && !ended {
		return nil, errors.New("the dry run printed no block of changes and none of the lines that end one: `" + strings.Join(jjDryRunEnds, "`, `") + "`")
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
