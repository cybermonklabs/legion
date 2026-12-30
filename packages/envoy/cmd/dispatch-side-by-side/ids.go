package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// rewrite answers the request as this side sends it: each id the recorder's own server made, and each
// time it stamped, in its target, its headers and its body, replaced by the one this side's server made
// in its place, as the answers to the same earlier request showed (learn).
func (s *sideServers) rewrite(request sidebyside.Request) sidebyside.Request {
	request.Target = s.rewriteText(request.Target)
	header := http.Header{}
	for name, values := range request.Header {
		for _, value := range values {
			if own, known := s.ids[value]; known {
				value = own
			}
			header.Add(name, s.rewriteText(value))
		}
	}
	request.Header = header
	if request.Body != nil {
		request.Body = []byte(s.rewriteText(string(request.Body)))
	}
	for _, member := range sidebyside.NumberMembers {
		request.Body = member.Written.ReplaceAllFunc(request.Body, func(found []byte) []byte {
			parts := member.Written.FindSubmatch(found)
			if own, known := s.serials[member.Table+".id"][string(parts[2])]; known {
				return append(slices.Clone(parts[1]), own...)
			}
			return found
		})
	}
	return request
}

// learnRows learns, for each row of the recorder's that a line names and no earlier line taught, the
// id of the row this side wrote in its place: the one that holds the most columns alike, each id this
// side is known to have made in place of the recorder's rewritten to its own. It answers each row it
// finds none for, or finds two it cannot tell apart.
func (s *sideServers) learnRows(ctx context.Context, names []sidebyside.Name) ([]string, error) {
	var unheld []string
	for _, name := range names {
		number := !sidebyside.Generated.MatchString(name.Value)
		if _, known := s.ids[name.Value]; known && !number {
			continue
		}
		recorded, err := decodeRow([]byte(s.rewriteText(string(name.Row))))
		if err != nil {
			return nil, err
		}
		rows, err := s.pool.Query(ctx, `select new from side_by_side.changes where tbl = $1 and op = 'INSERT' order by seq`, name.Table)
		if err != nil {
			return nil, fmt.Errorf("read the rows of %s: %w", name.Table, err)
		}
		written, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (map[string]any, error) {
			var encoded []byte
			if err := row.Scan(&encoded); err != nil {
				return nil, err
			}
			return decodeRow(encoded)
		})
		if err != nil {
			return nil, fmt.Errorf("read the rows of %s: %w", name.Table, err)
		}
		own, alone := inPlaceOf(recorded, written)
		switch {
		case !alone:
			unheld = append(unheld, name.Table+" "+string(name.Row))
		case number:
			if s.serials[name.Table+".id"] == nil {
				s.serials[name.Table+".id"] = map[string]string{}
			}
			s.serials[name.Table+".id"][name.Value] = own
		default:
			s.ids[name.Value] = own
		}
	}
	return unheld, nil
}

// inPlaceOf answers the id of the one row of written that holds more columns as recorded does than
// any other.
func inPlaceOf(recorded map[string]any, written []map[string]any) (string, bool) {
	best, alone, own := 0, false, ""
	for _, row := range written {
		alike := 0
		for column, value := range recorded {
			if other, held := row[column]; held && column != "id" && sidebyside.RenderComparisonValue(other) == sidebyside.RenderComparisonValue(value) {
				alike++
			}
		}
		switch {
		case alike > best:
			best, alone, own = alike, true, sidebyside.PlainComparisonValue(row["id"])
		case alike == best:
			alone = false
		}
	}
	return own, alone
}

func (s *sideServers) rewriteText(text string) string {
	return sidebyside.Generated.ReplaceAllStringFunc(text, func(found string) string {
		if mapped, ok := s.ids[found]; ok {
			return mapped
		}
		if page, err := sidebyside.PageToken(found); err == nil {
			if list, known := s.pages[page.ID]; known {
				recorded, own := list[0], list[1]
				own.Place, own.Expires = page.Place, own.Expires.Add(page.Expires.Sub(recorded.Expires))
				return pageKey + own.Encode()
			}
		}
		return found
	})
}

const pageKey = "page_token="

// learn reads, from the recorder's answer to a request and this side's answer to it, each id and each
// time this side made in place of one the recorder made, where it first appears.
func (s *sideServers) learn(recorded *sidebyside.Answer, got answer) {
	if recorded == nil {
		return
	}
	for name, values := range recorded.Header {
		if theirs, ok := got.Header[name]; ok && len(theirs) == len(values) {
			for k := range values {
				if sidebyside.IsQuestionMapTag(values[k]) {
					s.ids[values[k]] = theirs[k]
				}
				s.learnText(values[k], theirs[k])
			}
		}
	}
	mine, merr := sidebyside.DecodeComparisonJSON(recorded.Body)
	theirs, terr := sidebyside.DecodeComparisonJSON(got.Body)
	if merr != nil || terr != nil {
		s.learnText(string(recorded.Body), string(got.Body))
		return
	}
	s.learnValue(mine, theirs)
}

func (s *sideServers) learnValue(recorded, got any) {
	switch r := recorded.(type) {
	case map[string]any:
		if g, ok := got.(map[string]any); ok {
			for key, value := range r {
				if theirs, ok := g[key]; ok {
					s.learnValue(value, theirs)
				}
			}
		}
	case []any:
		if g, ok := got.([]any); ok && len(g) == len(r) {
			for k := range r {
				s.learnValue(r[k], g[k])
			}
		}
	case string:
		if g, ok := got.(string); ok {
			s.learnText(r, g)
		}
	}
}

func (s *sideServers) learnText(recorded, got string) {
	if recorded == got {
		return
	}
	mine, theirs := sidebyside.ComparisonTextSegments(recorded), sidebyside.ComparisonTextSegments(got)
	if len(mine) != len(theirs) {
		return
	}
	for k := range mine {
		if mine[k].Kind == "" || mine[k].Kind != theirs[k].Kind || mine[k].Text == theirs[k].Text {
			continue
		}
		if page, err := sidebyside.PageToken(mine[k].Text); err == nil {
			own, err := sidebyside.PageToken(theirs[k].Text)
			if _, known := s.pages[page.ID]; !known && err == nil {
				s.pages[page.ID], s.ids[page.ID.String()] = [2]continuation.Token{page, own}, own.ID.String()
			}
			continue
		}
		if _, known := s.ids[mine[k].Text]; !known {
			s.ids[mine[k].Text] = theirs[k].Text
		}
	}
}
