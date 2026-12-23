package chips

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

func RenderAnswer(answer string, items Items) string {
	var drawn drawnLinks
	return RewriteLinks(answer, func(out *strings.Builder, written, words, href string) {
		own := drawn.ownWords(words, href)
		if timed, ok := timeLinkWords(words, href, items, own); ok {
			out.WriteString(timed)
		} else if own {
			out.WriteString(words)
		} else if named, ok := ParseTarget(href); !ok {
			out.WriteString(written)
		} else {
			out.WriteByte('[')
			out.WriteString(named.Words(items))
			out.WriteByte(']')
		}
	})
}

type drawnLinks struct {
	chipped []string
}

func (d *drawnLinks) ownWords(words, href string) bool {
	var key string
	if isTimeAddress(href) {
		key = shownWords(words)
		if !timeLinkKey.MatchString(key) {
			return false
		}
	} else {
		target, ok := ParseTarget(href)
		if !ok {
			return false
		}
		if target.ref.Kind != "issue" || target.tab != "" {
			return shownWords(words) != href
		}
		key = target.ref.IssueKey
	}
	if slices.Contains(d.chipped, key) {
		return true
	}
	d.chipped = append(d.chipped, key)
	return false
}

const timeScheme = "dispatch-time:"

var timeInstant = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:\d{2})$`)

var timeLinkKey = regexp.MustCompile("^(?:" + issueKey.String() + ")$")

func shownWords(words string) string {
	shown := strings.ReplaceAll(strings.TrimSpace(words), `\-`, "-")
	for {
		trimmed := shown
		for _, mark := range []string{"**", "__", "*", "_", "`"} {
			if len(shown) > 2*len(mark) && strings.HasPrefix(shown, mark) && strings.HasSuffix(shown, mark) {
				trimmed = strings.TrimSpace(shown[len(mark) : len(shown)-len(mark)])
				break
			}
		}
		if trimmed == shown {
			return shown
		}
		shown = trimmed
	}
}

func timeLinkWords(words, href string, items Items, own bool) (string, bool) {
	if !isTimeAddress(href) {
		return "", false
	}
	href = strings.TrimSpace(href)
	if !own {
		if key := shownWords(words); timeLinkKey.MatchString(key) {
			if issue, ok := ParseTarget("dispatch://" + key); ok {
				words = "[" + issue.Words(items) + "]"
			}
		}
	}
	at, ok := linkInstant(href[len(timeScheme):])
	if !ok {
		return words, true
	}
	layout := "2 Jan 2006, 15:04 UTC"
	if at.Second() != 0 {
		layout = "2 Jan 2006, 15:04:05 UTC"
	}
	return words + " (" + at.Format(layout) + ")", true
}

func isTimeAddress(href string) bool {
	href = strings.TrimSpace(href)
	return len(href) >= len(timeScheme) && strings.EqualFold(href[:len(timeScheme)], timeScheme)
}

func linkInstant(written string) (time.Time, bool) {
	match := timeInstant.FindStringSubmatchIndex(written)
	if match == nil {
		return time.Time{}, false
	}
	if match[2] < 0 {
		zone := match[6]
		written = written[:zone] + ":00" + written[zone:]
	}
	at, err := time.Parse(time.RFC3339Nano, written)
	return at.UTC(), err == nil
}
