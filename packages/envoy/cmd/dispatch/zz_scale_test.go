package main

import (
	"bytes"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

// the lists of one priority, head beside a built base, byte for byte
func TestZZTesterPriorityScale(t *testing.T) {
	for _, n := range []int{7558, 75580} {
		database, corpus := seedV1Lists(t, issuelistseed.Scale(n))
		roster := startV1Roster(t, v1SessionRoutes(t, database))
		pair := startV1ListPair(t, database.Pool.Config().ConnString(), os.Getenv(v1CompareBaseServerEnv), roster, corpus.PinnedBy)
		for _, priority := range corpus.Priorities {
			for _, q := range []string{"?advances=" + priority.ID, "?advances=" + priority.ID + "&open=true", "?advances=" + priority.ID + "&order=rank"} {
				for _, gzip := range []bool{false, true} {
					for _, trees := range []bool{false, true} {
						read := v1CompareRead{name: q, path: "/api/v1/issues" + q, gzip: gzip, trees: trees}
						head, base := pair.reader.read(t, pair.head, read), pair.reader.read(t, pair.base, read)
						same := head.status == base.status && head.cut == nil && base.cut == nil && bytes.Equal(head.body, base.body)
						fmt.Printf("ZP scale %d %s gzip=%v trees=%v: head %d %v %d bytes, base %d %v %d bytes, same %v\n", n, q, gzip, trees, head.status, head.cut, len(head.body), base.status, base.cut, len(base.body), same)
						if !same && base.status == 200 && base.cut == nil {
							t.Errorf("%s differs", q)
						}
					}
				}
			}
		}
	}
}

// every value of route_status at ten times, with statistics
func TestZZTesterRouteTenfold(t *testing.T) {
	database, corpus := seedV1Lists(t, issuelistseed.Tenfold)
	roster := startV1Roster(t, v1SessionRoutes(t, database))
	servers := []struct{ name, binary string }{{"head", os.Getenv(v1CompareHeadServerEnv)}, {"base", os.Getenv(v1CompareBaseServerEnv)}}
	if os.Getenv("ZZ_HEAD_ALONE") != "" {
		servers = servers[:1]
	}
	for i, side := range servers {
		server := startV1ListServer(t, database.Pool.Config().ConnString(), side.binary, roster)
		reads := []int{100, 5}[i]
		for _, status := range v1RouteStatuses {
			for _, more := range []string{"", "&limit=50", "&limit=250", "&order=rank", "&order=rank&limit=50", "&project=" + corpus.LargestProject, "&open=true"} {
				q := "route_status=" + status + more
				var ms []float64
				bad, keys := 0, 0
				for k := range reads + 1 {
					read := readV1List(t, server, q, fmt.Sprintf("zz-route/%s/%s/%d", side.name, q, k))
					if read.status != 200 || read.firstMS <= 0 && read.wholeMS <= 0 {
						bad++
					}
					keys = max(keys, read.keys)
					if k > 0 {
						ms = append(ms, read.wholeMS)
					}
				}
				slices.Sort(ms)
				fmt.Printf("ZP tenfold %s %s: %d issues, %d reads, %d not 200, whole ms p50 %.0f p95 %.0f max %.0f\n", side.name, q, keys, reads, bad, ms[len(ms)/2], ms[len(ms)*95/100], ms[len(ms)-1])
			}
		}
		_ = time.Now
	}
}
