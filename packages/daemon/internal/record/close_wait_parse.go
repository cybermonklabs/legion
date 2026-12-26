package record

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type CloseWaitVersion struct {
	NextChange *WaitChange
	Ended      *WaitChangeEnd
	Withdrawn  []WaitWithdrawal
}

const (
	numberGroup = `(\d+)`
	wordGroup   = `(\S+)`
	textGroup   = `(.+)`
)

var (
	mergedLine = regexp.MustCompile("^" + linePattern(mergedLineForm, numberGroup, numberGroup, textGroup) + "$")
	endedLine  = regexp.MustCompile("^" + linePattern(endedLineForm, numberGroup, textGroup) + "$")
	openLine   = regexp.MustCompile("^" + linePattern(openLineForm, numberGroup, textGroup) + "$")
	reasonLine = regexp.MustCompile("^" + linePattern(reasonLineForm, wordGroup, numberGroup) +
		"(?:,|" + linePattern(reasonCheckForm) + "|" + linePattern(reasonHeadForm) + ")")
	withdrawnLine = regexp.MustCompile("^" + linePattern(withdrawnLineForm, wordGroup, numberGroup, textGroup) + "$")
)

func linePattern(form string, groups ...string) string {
	var pattern strings.Builder
	rest := form
	for _, group := range groups {
		i := strings.IndexByte(rest, '%')
		if i < 0 || i+1 >= len(rest) || (rest[i+1] != 'd' && rest[i+1] != 's') {
			panic(fmt.Sprintf("the line form %q holds fewer verbs than its %d groups", form, len(groups)))
		}
		pattern.WriteString(regexp.QuoteMeta(rest[:i]))
		pattern.WriteString(group)
		rest = rest[i+2:]
	}
	if i := strings.IndexByte(rest, '%'); i >= 0 {
		if rest[i:] != "%s" {
			panic(fmt.Sprintf("the line form %q holds more verbs than its %d groups", form, len(groups)))
		}
		rest = rest[:i]
	}
	pattern.WriteString(regexp.QuoteMeta(rest))
	return pattern.String()
}

func ParseCloseWaitDocument(markdown string) (CloseWaitVersion, error) {
	var version CloseWaitVersion
	lines := strings.Split(markdown, "\n")
	section := ""
	seen := map[string]bool{}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if heading, ok := strings.CutPrefix(line, headingMark); ok {
			if !slices.Contains(closeWaitHeadings, heading) {
				return CloseWaitVersion{}, fmt.Errorf("it has the section %q, which the daemon's renderer does not write", heading)
			}
			section = heading
			seen[section] = true
			continue
		}
		switch section {
		case endedHeading:
			if version.Ended != nil || line == "" {
				continue
			}
			end, err := changeEndOf(line)
			if err != nil {
				return CloseWaitVersion{}, err
			}
			version.Ended = &end
		case nextChangeHeading:
			if m := openLine.FindStringSubmatch(line); m != nil && version.NextChange == nil {
				generation, err := strconv.ParseUint(m[1], 10, 64)
				if err != nil {
					return CloseWaitVersion{}, err
				}
				since, err := time.Parse(waitTimeLayout, m[2])
				if err != nil {
					return CloseWaitVersion{}, err
				}
				version.NextChange = &WaitChange{Generation: generation, Since: since}
				continue
			}
			if !strings.HasPrefix(line, itemMark) {
				continue
			}
			m := reasonLine.FindStringSubmatch(line)
			if m == nil || version.NextChange == nil {
				return CloseWaitVersion{}, fmt.Errorf("its section %q lists %q, which is no reason the daemon writes", nextChangeHeading, line)
			}
			id, err := strconv.ParseInt(m[2], 10, 64)
			if err != nil {
				return CloseWaitVersion{}, err
			}
			version.NextChange.Reasons = append(version.NextChange.Reasons, WaitReason{ID: id, Kind: DefectKind(m[1])})
		case withdrawnDefectsHeading, withdrawnRequestsHeading:
			if !strings.HasPrefix(line, itemMark) {
				continue
			}
			withdrawal, last, err := withdrawalOf(lines, i, section)
			if err != nil {
				return CloseWaitVersion{}, err
			}
			version.Withdrawn = append(version.Withdrawn, withdrawal)
			i = last
		}
	}
	switch {
	case seen[endedHeading] && version.Ended == nil:
		return CloseWaitVersion{}, fmt.Errorf("its section %q says no end", endedHeading)
	case seen[nextChangeHeading] && version.NextChange == nil:
		return CloseWaitVersion{}, fmt.Errorf("its section %q names no change", nextChangeHeading)
	}
	return version, nil
}

func changeEndOf(line string) (WaitChangeEnd, error) {
	generation, pullRequest, at := "", "0", ""
	if m := mergedLine.FindStringSubmatch(line); m != nil {
		generation, pullRequest, at = m[1], m[2], m[3]
	} else if m := endedLine.FindStringSubmatch(line); m != nil {
		generation, at = m[1], m[2]
	} else {
		return WaitChangeEnd{}, fmt.Errorf("its section %q says %q, which is no end the daemon writes", endedHeading, line)
	}
	var end WaitChangeEnd
	var err error
	if end.Generation, err = strconv.ParseUint(generation, 10, 64); err != nil {
		return WaitChangeEnd{}, err
	}
	if end.PullRequest, err = strconv.Atoi(pullRequest); err != nil {
		return WaitChangeEnd{}, err
	}
	if end.At, err = time.Parse(waitTimeLayout, at); err != nil {
		return WaitChangeEnd{}, err
	}
	return end, nil
}

func withdrawalOf(lines []string, at int, section string) (WaitWithdrawal, int, error) {
	kind, _ := withdrawnSection(section == withdrawnRequestsHeading)
	m := withdrawnLine.FindStringSubmatch(lines[at])
	if m == nil || DefectKind(m[1]) != kind {
		return WaitWithdrawal{}, 0, fmt.Errorf("its section %q lists %q, which is no withdrawal the daemon writes", section, lines[at])
	}
	withdrawal := WaitWithdrawal{Kind: kind}
	var err error
	if withdrawal.ID, err = strconv.ParseInt(m[2], 10, 64); err != nil {
		return WaitWithdrawal{}, 0, err
	}
	if withdrawal.At, err = time.Parse(waitTimeLayout, m[3]); err != nil {
		return WaitWithdrawal{}, 0, err
	}
	var next int
	withdrawal.Reason, next = agentText(lines, at+1)
	opens := fmt.Sprintf(withdrawnTextForm, kind)
	switch {
	case next == len(lines):
		return WaitWithdrawal{}, 0, fmt.Errorf("the withdrawal of %d: its text runs to the end with no line %q", withdrawal.ID, opens)
	case lines[next] != opens:
		return WaitWithdrawal{}, 0, fmt.Errorf("the withdrawal of %d: its text holds %q, which is no line of a block the daemon writes", withdrawal.ID, lines[next])
	}
	withdrawal.Text, next = agentText(lines, next+1)
	return withdrawal, next - 1, nil
}

func agentText(lines []string, from int) (string, int) {
	var text []string
	i := from
	for ; i < len(lines); i++ {
		if lines[i] == "" {
			text = append(text, "")
			continue
		}
		line, ok := strings.CutPrefix(lines[i], itemIndent+codeIndent)
		if !ok {
			break
		}
		text = append(text, line)
	}
	return strings.Trim(strings.Join(text, "\n"), "\n"), i
}
