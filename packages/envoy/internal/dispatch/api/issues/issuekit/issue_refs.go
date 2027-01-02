package issuekit

import (
	"context"

	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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
		var held bool
		if err := q.QueryRow(ctx, core.IssueHeldQuery, ref).Scan(&held); err != nil || !held {
			return []string{}, err
		}
		return []string{ref}, nil
	}
	repo, number, err := ExternalRef(ref)
	if err != nil {
		return nil, err
	}
	return externalLinkHolders(ctx, q, repo, number)
}

// ExternalLinkHoldersSQL reads the issues that hold a link to one of the addresses in its argument.
const ExternalLinkHoldersSQL = `
		select distinct issue_key from issue_external_links where lower(url) = any($1) order by issue_key
	`

func externalLinkHolders(ctx context.Context, q core.Queryer, repo, number string) ([]string, error) {
	rows, err := q.Query(ctx, ExternalLinkHoldersSQL, externalURLs(repo, number))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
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
