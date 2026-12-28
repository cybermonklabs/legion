package main

import (
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

const (
	connectionsTable = "github_connections"
	sealedMatch      = "sealed under a random nonce: the run opens it with the worlds' key, as the server does for the row's own connection, and " +
		"compares the token it holds, a token GitHub's fake minted at random as a generated id; a value that does not open differs from every other"
)

// sealedTokens are the columns of github_connections that hold a sealed token, each with the token's kind.
var sealedTokens = map[string]string{"access_token": "access", "refresh_token": "refresh"}

// opened answers the changes with each sealed token replaced by the token it holds.
func (c *comparer) opened(changes []change) []change {
	if !slices.ContainsFunc(changes, func(written change) bool { return written.Table == connectionsTable }) {
		return changes
	}
	changes = slices.Clone(changes)
	for k, written := range changes {
		if written.Table == connectionsTable {
			changes[k].Old, changes[k].New = c.openTokens(written.Old), c.openTokens(written.New)
		}
	}
	return changes
}

func (c *comparer) openTokens(row map[string]any) map[string]any {
	row = maps.Clone(row)
	of := sidebyside.GitHubConnection{Issuer: plain(row["issuer"]), Subject: plain(row["subject"]), UserID: plain(row["github_user_id"])}
	for column, kind := range sealedTokens {
		sealed, held := row[column].(string)
		if !held {
			continue
		}
		if token, err := sidebyside.OpenGitHubToken(c.gitHubTokenKey, kind, of, sealed); err == nil {
			row[column] = map[string]any{"opened": token}
		} else {
			row[column] = map[string]any{"unopened": sealed, "why": err.Error()}
		}
	}
	return row
}
