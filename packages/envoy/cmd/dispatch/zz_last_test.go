package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/testwait"
)

func zzTimes(name string, bad int, ms []float64, more string) {
	slices.Sort(ms)
	fmt.Printf("ZL %s: %d reads, %d not as wanted, ms p50 %.0f p95 %.0f max %.0f %s\n", name, len(ms), bad, ms[len(ms)/2], ms[len(ms)*95/100], ms[len(ms)-1], more)
}

func TestZZTesterEveryPriority(t *testing.T) {
	for _, n := range []int{7558, 75580} {
		database, corpus := seedV1Lists(t, issuelistseed.Scale(n))
		writeV1Priority(t, database, "zz-every")
		execV1(t, database, "every issue advances it", `insert into priority_members (priority_id, issue_key, own, inherited, project_key, status, closed_at, claimed, last_seq, last_event_at, last_event_at_seq, rank, created_at)
			select 'zz-every', key, true, false, project_key, status, closed_at, claimed_by is not null, last_seq, last_event_at, last_event_at_seq, rank, created_at from issues`)
		execV1(t, database, "analyze", `analyze`)
		pair := startV1ListPair(t, database.Pool.Config().ConnString(), os.Getenv(v1CompareBaseServerEnv), startV1Roster(t, v1SessionRoutes(t, database)), corpus.PinnedBy)
		for _, q := range []string{"?advances=zz-every", "?advances=zz-every&open=true", "?advances=zz-every&order=rank", "?advances=zz-every&own=true"} {
			for _, gzip := range []bool{false, true} {
				for _, trees := range []bool{false, true} {
					read := v1CompareRead{name: q, path: "/api/v1/issues" + q, gzip: gzip, trees: trees}
					head, base := pair.reader.read(t, pair.head, read), pair.reader.read(t, pair.base, read)
					same := head.status == base.status && head.cut == nil && base.cut == nil && bytes.Equal(head.body, base.body)
					keys := 0
					if head.status == 200 && head.cut == nil {
						keys = len(v1Listed(t, q, head.body))
					}
					fmt.Printf("ZL every %d %s gzip=%v trees=%v: head %d %v %d issues %d bytes, base %d %v %d bytes, same %v\n", n, q, gzip, trees, head.status, head.cut, keys, len(head.body), base.status, base.cut, len(base.body), same)
					if !same {
						t.Errorf("%s differs: base %.200s; base line %s", q, base.body[:min(200, len(base.body))], v1RequestLine(t, pair.base, base.agent))
					}
				}
			}
		}
	}
}

func TestZZTesterTenfoldForms(t *testing.T) {
	database, corpus := seedV1Lists(t, issuelistseed.Tenfold)
	roster := startV1Roster(t, v1SessionRoutes(t, database))
	server := startV1ListServer(t, database.Pool.Config().ConnString(), os.Getenv(v1CompareHeadServerEnv), roster)
	get := func(path string) (int, []byte, float64, http.Header) {
		start := time.Now()
		answer, err := server.trySend(http.MethodGet, path, "", asUser("person-0"))
		if err != nil {
			t.Fatal(err)
		}
		return answer.status, answer.body, float64(time.Since(start).Microseconds()) / 1000, answer.header
	}
	for _, open := range []string{"", "&open=true"} {
		for _, limit := range []int{50, 250} {
			var ms []float64
			bad, after, seen := 0, "", map[string]bool{}
			for range 120 {
				path := fmt.Sprintf("/api/v1/issues?advances=%s%s&limit=%d", corpus.Priorities[0].ID, open, limit)
				if after != "" {
					path += "&after=" + url.QueryEscape(after)
				}
				status, body, took, _ := get(path)
				var page struct {
					Issues    []struct{ Key string }
					NextAfter string `json:"next_after"`
				}
				if status != 200 || json.Unmarshal(body, &page) != nil || len(page.Issues) != limit && page.NextAfter != "" {
					bad++
				}
				for _, issue := range page.Issues {
					if seen[issue.Key] {
						bad++
					}
					seen[issue.Key] = true
				}
				if after != "" {
					ms = append(ms, took)
				}
				if after = page.NextAfter; after == "" {
					break
				}
			}
			zzTimes(fmt.Sprintf("after= pages of %d of the largest priority%s", limit, open), bad, ms, fmt.Sprintf("%d issues seen once each", len(seen)))
		}
	}

	var wg sync.WaitGroup
	for client := range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			request, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/v1/issues", server.port), nil)
			request.Header.Set("X-Dispatch-User", "person-0")
			request.Header.Set("Accept-Encoding", "identity")
			start := time.Now()
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Error(err)
				return
			}
			defer response.Body.Close()
			var total int64
			var end error
			tail := []byte{}
			buffer := make([]byte, 256*1024)
			for {
				if ahead := time.Duration(float64(total)/float64(1800*1024)*float64(time.Second)) - time.Since(start); ahead > 0 {
					time.Sleep(ahead)
				}
				got, err := response.Body.Read(buffer)
				total += int64(got)
				tail = append(tail, buffer[:got]...)
				tail = tail[max(0, len(tail)-3):]
				if err != nil {
					if err != io.EOF {
						end = err
					}
					break
				}
			}
			fmt.Printf("ZL slow client %d of all issues: status %d, %d bytes in %.1f s, cut %v, ends %q\n", client, response.StatusCode, total, time.Since(start).Seconds(), end, tail)
			if end != nil {
				t.Error("cut")
			}
		}()
	}
	wg.Wait()

	roster.down.Store(true)
	testwait.Until(t, "the server to see the listener down", func() (string, bool) {
		status, body, _, _ := get("/api/v1/issues?route_status=live")
		return fmt.Sprintf("%d %.100s", status, body), status == http.StatusServiceUnavailable
	})
	small := smallestProject(t, corpus)
	for _, form := range []struct {
		query string
		want  []int
	}{
		{"route_status=live", []int{503}}, {"route_status=no_holder&limit=50", []int{503}}, {"route_status=holder_unresponsive&order=rank", []int{503}},
		{"route_status=live&status=done", []int{200}}, {"route_status=no_holder&project=" + small, []int{200, 503}}, {"route_status=live&parent=NOPE-1", []int{200}},
		{"route_status=unknown", []int{200}}, {"route_status=unknown&limit=50", []int{200}}, {"route_status=unknown&order=rank", []int{200}}, {"route_status=unknown&project=" + corpus.LargestProject, []int{200}},
	} {
		var ms []float64
		bad, last, size := 0, 0, 0
		for k := range 101 {
			status, body, took, _ := get("/api/v1/issues?" + form.query)
			if !slices.Contains(form.want, status) {
				bad++
			}
			last, size = status, len(body)
			if k > 0 {
				ms = append(ms, took)
			}
		}
		zzTimes("no listener, "+form.query, bad, ms, fmt.Sprintf("status %d, %d bytes", last, size))
	}
}
