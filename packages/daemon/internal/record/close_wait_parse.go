package record

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// CloseWaitVersion is what ParseCloseWaitDocument reads of one version of close-wait.md: the
// change it names open, with its generation, since when it is open and the kind and id of each
// reason it carries, which are all of a reason it reads; the change it says ended; and each
// withdrawal it says, of a reported defect or of a request for new work, whole, in the order the
// document lists them (the defects' heading first). Each is nil or empty where the version holds
// no section of it.
type CloseWaitVersion struct {
	NextChange *WaitChange
	Ended      *WaitChangeEnd
	Withdrawn  []WaitWithdrawal
}

// The groups of the patterns ParseCloseWaitDocument reads lines with: a number, a word, and any
// text, which is how a time is matched: time.Parse then reads it in waitTimeLayout.
const (
	numberGroup = `(\d+)`
	wordGroup   = `(\S+)`
	textGroup   = `(.+)`
)

// The patterns of the lines ParseCloseWaitDocument reads, each made of the form CloseWaitDocument
// writes the line with (linePattern), so a form the renderer changes changes the pattern with it.
// A reason's item is read up to its id, which a comma follows, or the check it is about.
var (
	mergedLine    = regexp.MustCompile("^" + linePattern(mergedLineForm, numberGroup, numberGroup, textGroup) + "$")
	endedLine     = regexp.MustCompile("^" + linePattern(endedLineForm, numberGroup, textGroup) + "$")
	openLine      = regexp.MustCompile("^" + linePattern(openLineForm, numberGroup, textGroup) + "$")
	reasonLine    = regexp.MustCompile("^" + linePattern(reasonLineForm, wordGroup, numberGroup) + "(?:,|" + linePattern(reasonCheckForm) + ")")
	withdrawnLine = regexp.MustCompile("^" + linePattern(withdrawnLineForm, wordGroup, numberGroup, textGroup) + "$")
)

// linePattern is the pattern of a line fmt writes with form, unanchored: each verb of form, %d or
// %s, in order, the group given for it, the rest of form as it stands, and a verb with no group,
// which form's last %s alone can be, left off with all after it. A form whose verbs and groups do
// not match panics, as regexp.MustCompile does, when the package is loaded.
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

// closeWaitHeadings lists the headings CloseWaitDocument writes plus the two draft pull request
// headings. The parser skips the contents of all three pull request sections.
var closeWaitHeadings = []string{endedHeading, withdrawnDefectsHeading, withdrawnRequestsHeading, closedHeading,
	unreadHeading, unapprovedHeading, checksHeading, productionHeading, beneathHeading, openChildrenHeading,
	pullRequestsHeading, reportedDefectsHeading, nextChangeHeading,
	"Open task pull requests that hold the close", "Confirmed task heads awaiting pull request cleanup"}

// ParseCloseWaitDocument reads one version of close-wait.md as CloseWaitDocument renders it: the
// sections "The change that ended", "Next change" and the two of withdrawals (CloseWaitVersion).
// Every text a role or Dispatch wrote stands under its item as an indented code block
// (writeAgentText), so a line that starts with headingMark or itemMark is the renderer's own.
// An unknown heading is an error: it may say what a reader must read. So is a section of the ones
// it reads that holds no line of its form, or an item of one in another form: the parser does not
// guess at the renderer's words.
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

// changeEndOf is the end a line of "The change that ended" says: the change merged as its pull
// request, or ended with no pull request (PullRequest 0), at the time the line writes.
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

// withdrawalOf reads the withdrawal whose item is lines[at], under section, one of the two
// withdrawals headings, as writeWithdrawn writes it: the kind, which is section's, the id and when
// it was withdrawn, from the item's line; the reason beneath it, up to the line that opens what the
// withdrawn item said (withdrawnTextForm); and that text after it. It answers the withdrawal and
// the index of its last line.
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

// agentText reads a text that writeAgentText wrote under an item, from lines[from]: each line
// itemIndent and codeIndent past the margin, and blank lines, up to the first line of another form
// or the document's end. It answers the text, the block's own first and last blank lines left out,
// and the index of the line that ended it, len(lines) where the document did.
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
