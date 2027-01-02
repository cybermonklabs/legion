package daemon

import (
	"encoding/json"
	"fmt"
	"net/url"
)

type listPage[T any] struct {
	Items []T     `json:"items"`
	Total *int    `json:"total"`
	Limit *int    `json:"limit"`
	Next  *string `json:"next"`
}

type wholeList[T any] []T

func (l *wholeList[T]) UnmarshalJSON(answer []byte) error {
	var page listPage[T]
	if err := json.Unmarshal(answer, &page); err != nil {
		return err
	}
	if page.Items == nil || page.Total == nil {
		return fmt.Errorf("the answer is no page of a list: %.300s", answer)
	}
	if page.Next != nil || page.Limit != nil && len(page.Items) >= *page.Limit && *page.Total > len(page.Items) {
		return fmt.Errorf("the page holds %d of %d items and is not the whole list: %.300s", len(page.Items), *page.Total, answer)
	}
	*l = page.Items
	return nil
}

type pageRows[T any] []T

func (l *pageRows[T]) UnmarshalJSON(answer []byte) error {
	var page listPage[T]
	if err := json.Unmarshal(answer, &page); err != nil {
		return err
	}
	if page.Items == nil || page.Limit == nil {
		return fmt.Errorf("the answer is no page of a list: %.300s", answer)
	}
	*l = page.Items
	return nil
}

func documentWithSlug(issue, slug string, read func(path string, into any) error) (string, error) {
	var documents wholeList[struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
	}]
	if err := read("/api/v2/artifacts?issue="+issue+"&slug="+url.QueryEscape(slug), &documents); err != nil {
		return "", fmt.Errorf("read the documents of %s: %w", issue, err)
	}
	for _, document := range documents {
		if document.Slug == slug {
			return document.ID, nil
		}
	}
	return "", fmt.Errorf("the documents of %s are %+v, want one of the slug %s", issue, documents, slug)
}
