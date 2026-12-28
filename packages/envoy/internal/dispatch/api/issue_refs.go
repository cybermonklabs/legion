package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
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
		return "", ambiguousIssueRef(ref, keys)
	}
}

func ambiguousIssueRef(ref string, keys []string) error {
	return errorf(apicode.AmbiguousIssueRef, "external issue reference %q is linked to multiple Dispatch issues: %s",
		strings.TrimSpace(ref), strings.Join(keys, ", "))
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
	rows, err := q.Query(ctx, `select distinct i.key from `+githubLinkHolders+` order by i.key`, externalURLs(repo, number))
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

// githubLinkHolders is each link, in any letter case, to one of the lower-case URLs of $1, with the
// issue that holds it. A policy keeps a request's condition on lower(url) out of that expression's
// index, so dispatch_external_link_keys searches it.
const githubLinkHolders = `issue_external_links l join issues i on i.key = l.issue_key
	where l.url = any(array(select found.url from public.dispatch_external_link_keys($1) found))`

type importHolder struct {
	key, project string
	hidden       bool
}

// resolveImportHolder finds the issue that already holds the GitHub reference repo#number under
// either address, or nil. An issue the caller cannot read answers as hidden, with no key or project.
func resolveImportHolder(ctx context.Context, q store.Queryer, external, repo, number string) (*importHolder, error) {
	var holders []importHolder
	read := func(q store.Queryer) error {
		rows, err := q.Query(ctx, `select distinct i.key, i.project_key from `+githubLinkHolders+` order by i.key`, externalURLs(repo, number))
		if err != nil {
			return err
		}
		holders, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (importHolder, error) {
			var holder importHolder
			err := row.Scan(&holder.key, &holder.project)
			return holder, err
		})
		return err
	}
	var err error
	if viewerHidesRows(ctx) {
		err = store.AsOwnerIn(ctx, q, store.OwnerFiltersIssueKeys, read)
	} else {
		err = read(q)
	}
	if err != nil || len(holders) == 0 {
		return nil, err
	}
	seen := projectSeen(ctx)
	visible := slices.DeleteFunc(holders, func(holder importHolder) bool { return !seen(holder.project) })
	switch len(visible) {
	case 0:
		return &importHolder{hidden: true}, nil
	case 1:
		return &visible[0], nil
	}
	keys := make([]string, len(visible))
	for index, holder := range visible {
		keys[index] = holder.key
	}
	return nil, ambiguousIssueRef(external, keys)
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
