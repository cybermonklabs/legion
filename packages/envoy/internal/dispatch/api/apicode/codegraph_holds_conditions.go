package apicode

import "net/http"

var (
	CodegraphTestBucketsUnverified  = Condition{"the configured CodeGraph test buckets could not be verified"}
	CodegraphTestBucketsUnavailable = both("CODEGRAPH_TEST_BUCKETS_UNVERIFIED", http.StatusServiceUnavailable)
)
