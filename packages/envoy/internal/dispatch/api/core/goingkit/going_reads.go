package goingkit

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const goingListReads = 3

// GoingPages reads a whole list through read, which sends the query of one page. A row can move or
// leave between two pages, as a session does at a heartbeat or its end, so a reading of the list counts
// only where nothing moved in it, and is made again otherwise. The rows come with the last answer, and
// only where that is a whole 200.
func GoingPages[T any](query url.Values, key func(T) string, read func(url.Values) (agentwire.CallAnswer, error)) ([]T, agentwire.CallAnswer, error) {
	for range goingListReads {
		rows, answer, err := readGoingPages(query, key, read)
		if err != nil || answer.Status != http.StatusOK || answer.Cut {
			return nil, answer, err
		}
		if rows != nil {
			answer.Body, answer.ETag = nil, ""
			return rows, answer, nil
		}
	}
	return nil, agentwire.CallAnswer{}, fmt.Errorf("a list changed in each of the %d times that it was read", goingListReads)
}

// readGoingPages reads the list once. Each page after the first starts at the last row of the page
// before it, which shows that no row moved over that edge. It answers no rows where the list changed.
func readGoingPages[T any](query url.Values, key func(T) string, read func(url.Values) (agentwire.CallAnswer, error)) ([]T, agentwire.CallAnswer, error) {
	asked := url.Values{"limit": {strconv.Itoa(routing.MaxListLimit)}}
	maps.Copy(asked, query)
	rows, seen, total := []T{}, make(map[string]bool), 0
	for {
		asked.Set("offset", strconv.Itoa(max(len(rows)-1, 0)))
		answer, err := read(asked)
		if answer.Cut {
			answer.Body = nil
		}
		if err != nil || answer.Status != http.StatusOK || answer.Cut {
			return nil, answer, err
		}
		var page wirekit.Page[T]
		if err := json.Unmarshal(answer.Body, &page); err != nil {
			return nil, agentwire.CallAnswer{}, fmt.Errorf("decode a page of a list: %w", err)
		}
		added := page.Items
		if len(rows) == 0 {
			total = page.Total
		} else {
			if len(added) == 0 || key(added[0]) != key(rows[len(rows)-1]) {
				return nil, answer, nil
			}
			added = added[1:]
		}
		for _, row := range added {
			seen[key(row)] = true
		}
		rows = append(rows, added...)
		switch {
		case page.Total != total || len(seen) != len(rows) || len(rows) > total:
			return nil, answer, nil
		case len(rows) == total:
			return rows, answer, nil
		case len(added) == 0:
			return nil, answer, nil
		}
	}
}

// GoingPeople reads everyone who has signed in through read, which sends the query of one page. A person's place in
// the list never changes, so each page goes on behind the one before it, whoever joined or left between them.
func GoingPeople(read func(url.Values) (agentwire.CallAnswer, error)) ([]DirectoryPerson, agentwire.CallAnswer, error) {
	var people []DirectoryPerson
	asked := url.Values{"limit": {strconv.Itoa(routing.MaxListLimit)}}
	for {
		answer, err := read(asked)
		if answer.Cut {
			answer.Body = nil
		}
		if err != nil || answer.Status != http.StatusOK || answer.Cut {
			return nil, answer, err
		}
		var page dispatchwire.List[DirectoryPerson]
		if err := json.Unmarshal(answer.Body, &page); err != nil {
			return nil, agentwire.CallAnswer{}, fmt.Errorf("decode a page of the people: %w", err)
		}
		people = append(people, page.Items...)
		if page.Next == nil {
			answer.Body, answer.ETag = nil, ""
			return people, answer, nil
		}
		next, err := url.Parse(*page.Next)
		if err != nil {
			return nil, agentwire.CallAnswer{}, fmt.Errorf("read the address of the next page of the people: %w", err)
		}
		asked = next.Query()
	}
}
