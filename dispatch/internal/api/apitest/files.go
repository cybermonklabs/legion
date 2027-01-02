//go:build testhooks

package apitest

import (
	"fmt"
	"time"
)

type Uploaded struct {
	Artifact struct {
		ID string `json:"id"`
	} `json:"artifact"`
	Version struct {
		Number int    `json:"number"`
		SHA256 string `json:"sha256"`
		Size   int    `json:"size"`
	} `json:"version"`
}

const IssueOwnerLockKey = `l.locktype = 'advisory' and l.objsubid = 2
			and l.database = (select oid from pg_database where datname = current_database())
			and l.classid = ($2::bigint & 4294967295)::oid
			and l.objid = (hashtext($1)::bigint & 4294967295)::oid`

type IssueOwnerLockHolder struct {
	Pid       int32
	State     string
	XactStart *time.Time
	Query     string
}

func (h IssueOwnerLockHolder) String() string {
	start := "null"
	if h.XactStart != nil {
		start = h.XactStart.Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("backend %d, state %q, xact_start %s, query %q", h.Pid, h.State, start, h.Query)
}
