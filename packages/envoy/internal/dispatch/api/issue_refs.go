package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type issueRefResolved struct {
	Key string `json:"key"`
}

func (s *server) resolveIssue(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	key, err := s.resolveIssueRef(r.Context(), r.URL.Query().Get("ref"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, issueRefResolved{Key: key})
}

func (s *server) resolveIssueRef(ctx context.Context, ref string) (string, error) {
	keys, err := s.issueRefKeys(ctx, ref)
	if err != nil {
		return "", err
	}
	switch len(keys) {
	case 0:
		return "", pgx.ErrNoRows
	case 1:
		return keys[0], nil
	default:
		return "", errorf(
			apicode.AmbiguousIssueRef,
			"external issue reference %q is linked to multiple Dispatch issues: %s",
			strings.TrimSpace(ref),
			strings.Join(keys, ", "),
		)
	}
}

func (s *server) issueRefKeys(ctx context.Context, ref string) ([]string, error) {
	return issueRefKeysOn(ctx, s.deps.Store.Pool, ref)
}

func issueRefKeysOn(ctx context.Context, q queryer, ref string) ([]string, error) {
	ref = strings.TrimSpace(ref)
	if text.IsIssueKey(ref) {
		var key string
		err := q.QueryRow(ctx, `select key from issues where key = $1`, ref).Scan(&key)
		if errors.Is(err, pgx.ErrNoRows) {
			return []string{}, nil
		}
		if err != nil {
			return nil, err
		}
		return []string{key}, nil
	}
	repo, number, err := externalRef(ref)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `
		select distinct i.key from issue_external_links l join issues i on i.key=l.issue_key
		where l.url = any($1) order by i.key
	`, externalURLs(repo, number))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	keys := []string{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return keys, nil
}

func refuseHiddenExternalImport(ctx context.Context, q store.Queryer, external, repo, number, project string) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	var held bool
	if err := store.AsOwnerIn(ctx, q, store.OwnerFiltersIssueKeys, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select exists (
			select 1 from issue_external_links l join issues i on i.key = l.issue_key
			where l.url = any($1) and i.project_key <> $2
		)`, externalURLs(repo, number), project).Scan(&held)
	}); err != nil {
		return err
	}
	if held {
		return externalImportMismatch(external, hiddenIssueHolder, project)
	}
	return nil
}

func validateExternalURL(raw string) error {
	value, err := url.ParseRequestURI(strings.TrimSpace(raw))
	if err != nil || !value.IsAbs() || value.Host == "" || (value.Scheme != "http" && value.Scheme != "https") {
		return errorf(apicode.InvalidURL, "external link URL must be an absolute HTTP(S) URL")
	}
	return nil
}

func externalRef(ref string) (repo string, number string, err error) {
	repo, number, ok := refs.ParseExternalRef(ref)
	if !ok {
		return "", "", errorf(apicode.InvalidIssueRef, "invalid issue reference %q", ref)
	}
	return repo, number, nil
}

func externalURL(repo, number string) string {
	return "https://github.com/" + repo + "/issues/" + number
}

func externalURLs(repo, number string) []string {
	return []string{
		externalURL(repo, number),
		"https://github.com/" + repo + "/pull/" + number,
	}
}
