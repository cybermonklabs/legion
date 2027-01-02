package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// checkPlantedMembers fails a planted staging of fewer than two different pull requests: with one,
// the bot's refusal cannot show that it finds the member that broke the group.
func checkPlantedMembers(out *result, s shadowStaging) {
	in := map[int]bool{}
	for _, m := range s.Members {
		in[m.Number] = true
	}
	if len(in) >= 2 {
		return
	}
	held := "no pull request"
	if len(in) == 1 {
		held = listed(slices.Sorted(maps.Keys(in)))
	}
	out.fail("the planted staging %s holds %s; it must hold at least two pull requests, so that the bot shows which member broke the group", s.ID, held)
}

func checkShadowPlanted(out *result, r *buildShadowRecord, a *shadowAnalysis, commentsRead bool) {
	s := a.s
	switch a.verdict {
	case "":
		return
	case "passed":
		out.fail("the bot passed the planted group %s", s.ID)
		return
	}
	var own []dispatchStagingLeft
	for _, l := range s.Left {
		if l.Reason == mergebot.LeftOwnFailure || l.Reason == mergebot.LeftFailedAlone {
			own = append(own, l)
		}
	}
	switch {
	case len(own) == 0:
		out.fail("the bot failed the planted group %s and named no member", s.ID)
		return
	case len(own) > 1:
		numbers := make([]int, len(own))
		for i, l := range own {
			numbers[i] = l.Number
		}
		slices.Sort(numbers)
		out.fail("the bot failed the planted group %s with members %s", s.ID, listed(numbers))
		return
	case own[0].Test == "":
		out.fail("the bot failed the planted group %s with #%d and named no failed test", s.ID, own[0].Number)
		return
	}
	m := own[0]
	if !slices.ContainsFunc(s.Members, func(member goalMember) bool { return member.Number == m.Number && member.Head == m.Head }) {
		out.fail("the bot failed the planted group %s with #%d at %s, which is not a member of the staging", s.ID, m.Number, m.Head)
		return
	}
	if a.leftKnown && !slices.Contains(a.left, m.Test) {
		out.fail("the bot named %s, which did not fail in the second run of the planted group %s", m.Test, s.ID)
		return
	}
	if !commentsRead {
		return
	}
	start := s.StartedAt.UTC().Format(time.RFC3339)
	var reasons []string
	for _, c := range r.Comments {
		if !c.CreatedAt.Before(s.StartedAt) {
			continue
		}
		member, test := shadowNamesMember(c.Body, m.Number), shadowNamesWord(c.Body, m.Test)
		switch {
		case c.IssueKey == nil:
			reasons = append(reasons, fmt.Sprintf("comment %s names no issue", c.ID))
		case *c.IssueKey != r.Issue:
			reasons = append(reasons, fmt.Sprintf("comment %s is on %s, not %s", c.ID, *c.IssueKey, r.Issue))
		case c.DeletedAt != nil:
			reasons = append(reasons, fmt.Sprintf("comment %s was deleted at %s", c.ID, c.DeletedAt.UTC().Format(time.RFC3339)))
		case c.EditedAt != nil && !c.EditedAt.Before(s.StartedAt):
			reasons = append(reasons, fmt.Sprintf("comment %s was edited at %s, at or after the start", c.ID, c.EditedAt.UTC().Format(time.RFC3339)))
		case member && test:
			out.summary = append(out.summary, fmt.Sprintf("comment %s on %s, written at %s before the planted group %s started at %s, names #%d and %s",
				c.ID, r.Issue, c.CreatedAt.UTC().Format(time.RFC3339), s.ID, start, m.Number, m.Test))
			return
		case test:
			reasons = append(reasons, fmt.Sprintf("comment %s names %s but not #%d", c.ID, m.Test, m.Number))
		case member:
			reasons = append(reasons, fmt.Sprintf("comment %s names #%d but not %s", c.ID, m.Number, m.Test))
		default:
			reasons = append(reasons, fmt.Sprintf("comment %s names neither #%d nor %s", c.ID, m.Number, m.Test))
		}
	}
	fault := fmt.Sprintf("no comment on %s written before the planted group %s started at %s names #%d and %s", r.Issue, s.ID, start, m.Number, m.Test)
	if len(reasons) > 0 {
		fault += ": " + strings.Join(reasons, "; ")
	}
	out.fail("%s", fault)
}

func (c *apiClient) shadowComments(ctx context.Context, issue string) ([]shadowComment, error) {
	name := "comments of " + issue
	comments := []shadowComment{}
	for offset, total := 0, -1; total < 0 || offset < total; {
		var b []byte
		query := url.Values{"limit": {"200"}, "offset": {strconv.Itoa(offset)}}
		if err := c.dispatchAnswer(ctx, "/api/v2/issues/"+url.PathEscape(issue)+"/comments", name, query, func(body io.Reader) error {
			read, err := io.ReadAll(io.LimitReader(body, inputLimit+1))
			if err != nil || len(read) > inputLimit {
				//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
				return fmt.Errorf("Dispatch %s: response unreadable", name)
			}
			b = read
			return nil
		}); err != nil {
			return nil, err
		}
		page, g := decodeStrict[struct {
			Items []json.RawMessage `json:"items"`
			Total int               `json:"total"`
		}]("Dispatch "+name, b, false)
		if len(g) != 0 {
			return nil, buildReadError(g)
		}
		if len(page.Items) == 0 {
			if offset < page.Total {
				//nolint:staticcheck // ST1005: Dispatch is the service's proper name.
				return nil, fmt.Errorf("Dispatch %s: the page at offset %d is empty, but the list holds %d", name, offset, page.Total)
			}
			break
		}
		for i, raw := range page.Items {
			comment, g := decodeStrict[shadowComment]("Dispatch "+name, raw, false)
			if len(g) != 0 {
				return nil, buildReadError(g.under(fmt.Sprintf("items[%d]", offset+i)))
			}
			comments = append(comments, comment)
		}
		offset, total = offset+len(page.Items), page.Total
	}
	return comments, nil
}

func shadowNamesMember(body string, number int) bool {
	needle := "#" + strconv.Itoa(number)
	for i := 0; ; {
		k := strings.Index(body[i:], needle)
		if k < 0 {
			return false
		}
		at, end := i+k, i+k+len(needle)
		before, _ := utf8.DecodeLastRuneInString(body[:at])
		after, _ := utf8.DecodeRuneInString(body[end:])
		if (at == 0 || unicode.IsSpace(before) || strings.ContainsRune("`([", before)) &&
			(end == len(body) || unicode.IsSpace(after) || strings.ContainsRune("`.,;:!?)]", after)) {
			return true
		}
		i = at + 1
	}
}

func shadowNamesWord(body, word string) bool {
	for i := 0; word != ""; {
		k := strings.Index(body[i:], word)
		if k < 0 {
			return false
		}
		at, end := i+k, i+k+len(word)
		before, _ := utf8.DecodeLastRuneInString(body[:at])
		if (at == 0 || shadowBoundsWord(before)) && shadowClosesWord(body[end:]) {
			return true
		}
		i = at + 1
	}
	return false
}

func shadowBoundsWord(r rune) bool {
	return unicode.IsSpace(r) || r == '`'
}

func shadowClosesWord(rest string) bool {
	if rest == "" {
		return true
	}
	first, size := utf8.DecodeRuneInString(rest)
	if first != '.' {
		return shadowBoundsWord(first)
	}
	next, _ := utf8.DecodeRuneInString(rest[size:])
	return size == len(rest) || unicode.IsSpace(next)
}

func plantedCommentCandidate(body string, planted shadowStaging) bool {
	for _, m := range planted.Members {
		if shadowNamesMember(body, m.Number) {
			return true
		}
	}
	for _, l := range planted.Left {
		if shadowNamesMember(body, l.Number) || l.Test != "" && shadowNamesWord(body, l.Test) {
			return true
		}
	}
	return false
}
