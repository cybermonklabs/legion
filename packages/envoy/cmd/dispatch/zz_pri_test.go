package main

import (
	"bytes"
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

func TestZZTesterPriorityScale(t *testing.T) {
	for _, n := range []int{7558, 75580} {
		database, corpus := seedV1Lists(t, issuelistseed.Scale(n))
		var every []string
		if err := database.Pool.QueryRow(t.Context(), `select array_agg(key) from issues`).Scan(&every); err != nil {
			t.Fatal(err)
		}
		writeV1Priority(t, database, "zz-every", every...)
		execV1(t, database, "analyze", `analyze`)
		pair := startV1ListPair(t, database.Pool.Config().ConnString(), os.Getenv(v1CompareBaseServerEnv), startV1Roster(t, v1SessionRoutes(t, database)), corpus.PinnedBy)
		ids := []string{"zz-every"}
		for _, priority := range corpus.Priorities {
			ids = append(ids, priority.ID)
		}
		same, all, largest, most := 0, 0, 0, 0
		for _, id := range ids {
			for _, more := range []string{"", "&open=true", "&order=rank", "&own=true"} {
				q := "?advances=" + id + more
				for _, gzip := range []bool{false, true} {
					for _, trees := range []bool{false, true} {
						read := v1CompareRead{name: q, path: "/api/v1/issues" + q, gzip: gzip, trees: trees}
						head, base := pair.reader.read(t, pair.head, read), pair.reader.read(t, pair.base, read)
						all++
						keys := 0
						if head.status == 200 && head.cut == nil {
							keys = len(v1Listed(t, q, head.body))
						}
						if head.status == 200 && base.status == 200 && head.cut == nil && base.cut == nil && bytes.Equal(head.body, base.body) {
							same++
							largest, most = max(largest, len(head.body)), max(most, keys)
							continue
						}
						fmt.Printf("ZP scale %d %s gzip=%v trees=%v: head %d %v %d issues %d bytes, base %d %v %d bytes\n", n, q, gzip, trees, head.status, head.cut, keys, len(head.body), base.status, base.cut, len(base.body))
						t.Errorf("%s differs", q)
					}
				}
			}
		}
		fmt.Printf("ZP scale %d: %d priorities, %d of %d answers the same bytes; the longest %d issues, %d bytes\n", n, len(ids), same, all, most, largest)
	}
}
