package issuekit

import (
	"context"
	"errors"

	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func (s *Server) ResolveIssueRef(ctx context.Context, ref string) (string, error) {
	return resolveIssueRefOn(ctx, s.Deps.Store.Pool, ref)
}

func resolveIssueRefOn(ctx context.Context, q core.Queryer, ref string) (string, error) {
	keys, err := IssueRefKeysOn(ctx, q, ref)
	if err != nil {
		return "", err
	}
	return importedIssueKey(ctx, ref, keys)
}

func importedIssueKey(ctx context.Context, ref string, holders []string) (string, error) {
	if len(holders) < 2 {
		return OneIssueRefKey(ref, holders)
	}
	seen := core.IssueKeySeen(ctx)
	named := slices.DeleteFunc(slices.Clone(holders), func(key string) bool { return !seen(key) })
	if len(named) < len(holders) {
		named = append(named, core.HiddenLinkHolder)
	}
	return "", core.AmbiguousIssueRef(ref, named)
}

// OneIssueRefKey applies the same missing and ambiguous reference rules to reads and imports.
func OneIssueRefKey(ref string, keys []string) (string, error) {
	switch len(keys) {
	case 0:
		return "", pgx.ErrNoRows
	case 1:
		return keys[0], nil
	default:
		return "", core.AmbiguousIssueRef(ref, keys)
	}
}

func IssueRefKeysOn(ctx context.Context, q core.Queryer, ref string) ([]string, error) {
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
	repo, number, err := ExternalRef(ref)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `
		select distinct issue_key from issue_external_links where lower(url) = any($1) order by issue_key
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

func validateExternalURL(raw string) error {
	value, err := url.ParseRequestURI(strings.TrimSpace(raw))
	if err != nil || !value.IsAbs() || value.Host == "" || (value.Scheme != "http" && value.Scheme != "https") {
		return core.Errorf(apicode.InvalidURL, "external link URL must be an absolute HTTP(S) URL")
	}
	return nil
}

func ExternalRef(ref string) (repo string, number string, err error) {
	repo, number, ok := refs.ParseExternalRef(ref)
	if !ok {
		return "", "", core.Errorf(apicode.InvalidIssueRef, "invalid issue reference %q", ref)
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

type IssueRefResolved struct {
	Key string `json:"key"`
}
