package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// readCensusInventory deliberately has no updated_at or current-base cutoff.
// Retargets and readiness transitions need not update the listing's timestamp.
func (c *collection) readCensusInventory(ctx context.Context, r *repoReads) error {
	name := capacityPath(r.name, "inventory.jsonl")
	kept, held, err := c.reuseLines(name)
	if err != nil {
		return err
	}
	var pages []json.RawMessage
	var evidence []raw.CensusPage
	if held {
		var previous *raw.CensusPage
		for _, line := range kept {
			record, _, err := raw.ParseCensusPageRecord(line)
			if err != nil {
				return err
			}
			if previous != nil && previous.Next != record.Path {
				return fmt.Errorf("collect: %s inventory has a missing or extra page", r.name)
			}
			evidence = append(evidence, record.CensusPage)
			previous = &evidence[len(evidence)-1]
			pages = append(pages, record.Pulls)
		}
		if len(evidence) == 0 || evidence[len(evidence)-1].Next != "" {
			return fmt.Errorf("collect: %s inventory did not exhaust its recorded page chain", r.name)
		}
	} else {
		first := paged(c.repository(r.name).JoinPath("pulls"))
		q := first.Query()
		q.Set("state", "all")
		q.Set("sort", "created")
		q.Set("direction", "asc")
		first.RawQuery = q.Encode()
		before := c.counts.GitHubReads
		pages, err = c.github.pageListing(ctx, r.owner, first, func(path, link string) {
			evidence = append(evidence, raw.CensusPage{Path: path, Link: link, ReadAt: c.github.clock().UTC()})
		})
		fmt.Fprintf(c.stderr(), "collect: GET %s: %d requests\n", first.RequestURI(), c.counts.GitHubReads-before)
		if err != nil {
			return err
		}
		for i := range evidence {
			if match := nextPage.FindStringSubmatch(evidence[i].Link); match != nil {
				next, err := url.Parse(match[1])
				if err != nil {
					return err
				}
				evidence[i].Next = next.RequestURI()
			}
		}
	}
	seen := map[int]bool{}
	for _, page := range pages {
		pulls, err := raw.ParsePulls(page)
		if err != nil {
			return err
		}
		for _, pull := range pulls {
			if seen[pull.Number] {
				return fmt.Errorf("collect: %s inventory repeats pull request %d", r.name, pull.Number)
			}
			seen[pull.Number] = true
		}
	}
	if err := c.keepCensusPages(r, pages); err != nil {
		return err
	}
	if !held {
		for i, page := range pages {
			record := raw.CensusPageRecord{CensusPage: evidence[i], Pulls: page}
			body, err := json.Marshal(record)
			if err != nil {
				return err
			}
			pages[i] = body
		}
		return c.putLines(name, pages, true)
	}
	return nil
}

// keepCensusPages unions discovery sources by canonical repository and number,
// keeping the actual current base and full timeline for later frozen membership.
func (c *collection) keepCensusPages(r *repoReads, pages []json.RawMessage) error {
	for _, page := range pages {
		pulls, err := raw.ParsePulls(page)
		if err != nil {
			return err
		}
		var bodies []json.RawMessage
		if err := json.Unmarshal(page, &bodies); err != nil {
			return err
		}
		for i, pull := range pulls {
			if !pull.Created.Before(c.end) || !pull.Closed.IsZero() && pull.Closed.Before(c.reach) {
				continue
			}
			if pull.BaseRepo != "" && c.canonicalRepo(pull.BaseRepo) != r.name {
				return fmt.Errorf("collect: inventory of %s names a pull request of %s", r.name, pull.BaseRepo)
			}
			r.numbers = append(r.numbers, pull.Number)
			if _, read := r.pulls[pull.Number]; read {
				continue
			}
			name := rawPath(raw.RawPullsDir, raw.RepoDir(r.name), strconv.Itoa(pull.Number)+".json")
			if body, reused, err := c.reuse(name); err != nil {
				return err
			} else if reused {
				pull, err = raw.ParsePullRequest(body)
				if err != nil {
					return err
				}
			} else if err := c.put(name, bodies[i]); err != nil {
				return err
			}
			r.pulls[pull.Number] = pull
		}
	}
	return nil
}
