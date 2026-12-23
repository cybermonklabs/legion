package chips

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

// RenderAnswer is answer, an answer's markdown, as the person reads it in the bar: each link as
// the bar draws it, and each time link with the date its hover shows.
// The first link to each issue (dispatch://DEMO-12, /issues/DEMO-12) is the issue's chip, read
// from items (Target.Words), between square brackets: its key, its status as the chip words it
// and its title, [DEMO-12 · In progress · Export: CSV and PDF]. A later link to the same issue,
// and a link to another item with words of its own (drawnLinks.ownWords), such as
// [its spec](dispatch://DEMO-7/spec), is those words, as the bar draws them. A link to another
// item whose words are its address, an autolink among them, is what the bar draws for the item,
// read from items, between square brackets: for an issue's spec or a tab of its page, the issue's
// title; for a document or a file of an issue or a project, its name; for an ask, a comment or a
// message, the head of its text, cut as the bar cuts a link's title. A link to an issue, or such
// a link to another item, that items does not hold, and such a link to a block or to an agent's
// file, which items holds no words of, is its bare reference, such as [DEMO-404], so it carries
// no fact the store does not hold. A time link is its words and then the full date its hover
// shows (timeLinkWords): [5 days ago](dispatch-time:2026-11-18T11:35:00Z) is "5 days ago (18 Nov
// 2026, 11:35 UTC)". A time link whose words are an issue's key and nothing else, which the bar
// draws as the issue's chip with the time on hover where it is the first link to that issue, is
// the words of the issue's chip between square brackets and then that date:
// [DEMO-12](dispatch-time:2026-10-10T09:00:00Z) is "[DEMO-12 · In progress · Export: CSV and
// PDF] (10 Oct 2026, 09:00 UTC)", and the bare key in brackets for an issue items does not hold;
// a later one is its words and then that date. Every other link - a web address, a picture, a
// reference the bar does not read - and all other text, code included, stays as written.
//
// The links are markdown's inline links, [words](href), and its autolinks, <dispatch://...>; a
// dashboard path names its item as it does on the dashboard's own origin. A web address names no
// item: the bar draws one as a chip only on its own origin, which an answer gives as a path.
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
