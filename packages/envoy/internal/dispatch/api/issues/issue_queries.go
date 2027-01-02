package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
)

const ListingClosedAskedAtCut = `($9::timestamptz is not null or $10::timestamptz is not null)`

//carry:part issue_list.go

//carry:part issue_list_rows.go

//carry:part issue_read.go

var IssueListOrder = issuekit.IssueStatusCase + `, i.rank asc, i.created_at asc, i.key asc`

//carry:part issue_list.go

//carry:part issue_list_rows.go

//carry:part issue_read.go
