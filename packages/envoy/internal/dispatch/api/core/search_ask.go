package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

var SearchShownPostsQuery = `
		select 'comment', c.id::text, c.edited_at, c.deleted_at, c.deleted_by, c.author, ` + refs.ScopeColumn("comment", "c.id", "$4") + ` from comments c
		where c.id = any($1::uuid[]) and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$3") + `
		union all
		select 'message', m.id::text, m.edited_at, m.deleted_at, m.deleted_by, m.author, ` + refs.ScopeColumn("message", "m.id", "$4") + ` from messages m
		where m.id = any($2::uuid[]) and ` + access.IssueProjectClause("m.issue_key", "$3")
