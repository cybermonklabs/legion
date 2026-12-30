package apicode

import "net/http"

var (
	CodegraphTestBucketsUnverified  = Condition{"the configured CodeGraph test buckets could not be verified"}
	CodegraphTestBucketsUnavailable = v2Only("CODEGRAPH_TEST_BUCKETS_UNVERIFIED", http.StatusServiceUnavailable, "This deployment does not configure the CodeGraph test bucket check, or the check could not verify the configured test buckets.")
)
