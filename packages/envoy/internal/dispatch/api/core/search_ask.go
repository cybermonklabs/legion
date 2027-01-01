package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var SearchShownPostsQuery = `
		select 'comment', c.id::text, c.edited_at, c.deleted_at, c.deleted_by, c.author, ` + refs.ScopeColumn("comment", "c.id", "$3") + ` from comments c
		where c.id = any($1::uuid[]) and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$2")
