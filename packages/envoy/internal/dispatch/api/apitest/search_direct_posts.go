//go:build testhooks

package apitest

import (
	"net/url"
)

func SearchPhraseTarget(body string) string {
	return "/api/v1/search/results?" + url.Values{
		"q": {`"` + body + `"`}, "project": {"REL"}, "keywords_only": {"true"}, "limit": {"50"},
	}.Encode()
}

func SearchHitsAsComment(answer any, id string) any {
	var kinds []any
	WalkJSON(answer, func(value any) {
		if object, ok := value.(map[string]any); ok && object["id"] == id {
			kinds = append(kinds, object["kind"])
		}
	})
	for _, kind := range kinds {
		if kind != "comment" {
			return map[string]any{"kinds of the hits that name the post": kinds}
		}
	}
	if len(kinds) > 1 {
		return map[string]any{"hits that name the post": len(kinds)}
	}
	return answer
}
