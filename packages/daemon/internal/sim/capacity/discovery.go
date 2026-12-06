package capacity

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

const (
	DiscoveryNotCollected = "not_collected"
	DiscoveryComplete     = "complete"
	DiscoveryIncomplete   = "incomplete"
)

// PullRequestDiscovery is the population handoff, independent of whether any
// candidate can prove its historical base or entry gates. It gates accepting N.
type PullRequestDiscovery struct {
	Status       string               `json:"status"`
	Repositories []string             `json:"repositories"`
	Pages        []DiscoveryPage      `json:"pages"`
	Candidates   []DiscoveryCandidate `json:"candidates"`
	Reasons      []DiscoveryReason    `json:"reasons"`
}

type DiscoveryPage struct {
	Repository string  `json:"repository"`
	Query      string  `json:"query"`
	Page       int     `json:"page"`
	RawPath    string  `json:"raw_path"`
	SHA256     string  `json:"sha256"`
	Next       *string `json:"next"`
}

type DiscoveryCandidate struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
}

type DiscoveryReason struct {
	Code       string `json:"code"`
	Repository string `json:"repository"`
	Source     string `json:"source"`
}

func notCollectedDiscovery() *PullRequestDiscovery {
	return &PullRequestDiscovery{Status: DiscoveryNotCollected, Repositories: []string{}, Pages: []DiscoveryPage{}, Candidates: []DiscoveryCandidate{},
		Reasons: []DiscoveryReason{{Code: "pull_request_discovery_not_collected", Source: raw.RawDiscoveryFile}}}
}

var inventoryNextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// discoveryFromFacts derives the population of the one census repository the raw manifest
// names, and nothing of any other repository: another repository's pull requests, skips and
// unread files are no part of that population. A manifest that names no census repository
// collected no population, however many repositories the directory holds.
func discoveryFromFacts(facts raw.CapacityFacts) *PullRequestDiscovery {
	census := facts.Manifest.CensusRepository
	if census == "" {
		return &PullRequestDiscovery{Status: DiscoveryNotCollected, Repositories: []string{}, Pages: []DiscoveryPage{}, Candidates: []DiscoveryCandidate{},
			Reasons: []DiscoveryReason{{Code: "census_repository_not_collected", Source: raw.RawManifestFile}}}
	}
	d := &PullRequestDiscovery{Status: DiscoveryComplete, Repositories: []string{census}, Pages: []DiscoveryPage{}, Candidates: []DiscoveryCandidate{}, Reasons: []DiscoveryReason{}}
	ofCensus := func(repo string) bool { return repo == "" || repo == census }
	switch scope := facts.DiscoveryScope; {
	case scope == nil:
		d.Reasons = append(d.Reasons, DiscoveryReason{Code: "discovery_scope_missing", Source: raw.RawDiscoveryFile})
	case !slices.Equal(scope.Repositories, d.Repositories):
		d.Reasons = append(d.Reasons, DiscoveryReason{"discovery_scope_mismatch", census, raw.RawDiscoveryFile})
	default:
		for _, reason := range scope.Reasons {
			if ofCensus(reason.Repository) {
				d.Reasons = append(d.Reasons, DiscoveryReason{reason.Code, reason.Repository, reason.Source})
			}
		}
	}
	for _, reason := range facts.DiscoveryProblems {
		if ofCensus(reason.Repository) {
			d.Reasons = append(d.Reasons, DiscoveryReason{reason.Code, reason.Repository, reason.Source})
		}
	}
	if r := facts.Repositories[census]; r != nil {
		from := facts.Manifest.From.Add(-time.Duration(facts.Manifest.Before))
		end := facts.Manifest.To.Add(time.Duration(facts.Manifest.After))
		known := map[int]bool{}
		keep := func(p raw.PullRequest) {
			if p.Number > 0 && p.Created.Before(end) && (p.Closed.IsZero() || !p.Closed.Before(from)) {
				known[p.Number] = true
			}
		}
		for _, p := range r.Pulls {
			keep(p)
		}
		for _, p := range r.Census {
			keep(p)
		}
		for _, number := range slices.Sorted(maps.Keys(known)) {
			d.Candidates = append(d.Candidates, DiscoveryCandidate{census, number})
		}
		file := path.Join(raw.RawCapacityDir, raw.RepoDir(census), "inventory.jsonl")
		if digest, held := facts.Manifest.Files[file]; r.Inventory != nil && (!held || !inputDigest(digest)) {
			d.Reasons = append(d.Reasons, DiscoveryReason{"inventory_source_unmanifested", census, file})
		} else if r.Inventory != nil {
			for at, page := range r.Inventory.Pages {
				var next *string
				if match := inventoryNextLink.FindStringSubmatch(page.Link); match != nil {
					next = &match[1]
				}
				d.Pages = append(d.Pages, DiscoveryPage{Repository: census, Query: page.Path, Page: at + 1, RawPath: file, SHA256: digest, Next: next})
			}
		}
	}
	d.Reasons = append(d.Reasons, d.chainReasons()...)
	if len(d.Reasons) > 0 {
		d.Status = DiscoveryIncomplete
	}
	slices.SortFunc(d.Reasons, compareDiscoveryReason)
	d.Reasons = slices.Compact(d.Reasons)
	return d
}

// compareDiscoveryReason is the order a discovery's reasons are kept in, in the capacity
// input and in the census reading's header: by repository, then source, then code.
func compareDiscoveryReason(a, b DiscoveryReason) int {
	if order := strings.Compare(a.Repository, b.Repository); order != 0 {
		return order
	}
	if order := strings.Compare(a.Source, b.Source); order != 0 {
		return order
	}
	return strings.Compare(a.Code, b.Code)
}

func compareDiscoveryCandidate(a, b DiscoveryCandidate) int {
	if order := strings.Compare(a.Repository, b.Repository); order != 0 {
		return order
	}
	if a.Number < b.Number {
		return -1
	}
	if a.Number > b.Number {
		return 1
	}
	return 0
}

// linkNamesQuery compares the observed link with the next actual request without
// decoding or normalizing its query. No URL is fetched by this reader.
func linkNamesQuery(link, query string) bool {
	if link == query {
		return true
	}
	scheme, rest, held := strings.Cut(link, "://")
	if !held || (scheme != "http" && scheme != "https") {
		return false
	}
	slash := strings.IndexByte(rest, '/')
	return slash > 0 && rest[slash:] == query
}

// chainReasons holds each repository's retained pages to one chain: the collector's
// first request names the repository by owner and name, and GitHub's Link may name a
// later page under /repositories/<id>/ instead (githubrest.PathUnder). Every page keeps
// the first page's API prefix and inventory query, and every numeric page names the
// one id the chain learned from GitHub's own link.
func (d PullRequestDiscovery) chainReasons() []DiscoveryReason {
	var reasons []DiscoveryReason
	at := 0
	for _, repo := range d.Repositories {
		start := at
		for at < len(d.Pages) && d.Pages[at].Repository == repo {
			at++
		}
		pages := d.Pages[start:at]
		if len(pages) == 0 {
			reasons = append(reasons, DiscoveryReason{"inventory_missing", repo, path.Join(raw.RawCapacityDir, raw.RepoDir(repo), "inventory.jsonl")})
			continue
		}
		prefix, id := "", ""
		for i, page := range pages {
			source := page.RawPath + "#page=" + strconv.Itoa(page.Page)
			request, query, held := strings.Cut(page.Query, "?")
			api, numeric, named := inventoryTarget(repo, request)
			if i == 0 {
				prefix = api
			}
			if id == "" {
				id = numeric
			}
			switch {
			case !held || !named || api != prefix || i == 0 && numeric != "" || !isInventoryQuery(query, page.Page):
				reasons = append(reasons, DiscoveryReason{"inventory_query_invalid", repo, source})
			case numeric != "" && numeric != id:
				reasons = append(reasons, DiscoveryReason{"inventory_repository_changed", repo, source})
			}
			if page.Page != i+1 {
				reasons = append(reasons, DiscoveryReason{"inventory_page_missing", repo, page.RawPath + "#page=" + strconv.Itoa(i+1)})
			}
			if i > 0 && (pages[i-1].Next == nil || !linkNamesQuery(*pages[i-1].Next, page.Query)) {
				reasons = append(reasons, DiscoveryReason{"inventory_page_chain_invalid", repo, source})
			}
		}
		last := pages[len(pages)-1]
		if last.Next != nil {
			reasons = append(reasons, DiscoveryReason{"inventory_page_chain_unfinished", repo, last.RawPath + "#page=" + strconv.Itoa(last.Page+1)})
		}
	}
	return reasons
}

func (d PullRequestDiscovery) validate() error {
	switch d.Status {
	case DiscoveryNotCollected, DiscoveryComplete, DiscoveryIncomplete:
	default:
		return fmt.Errorf("discovery status %q is not supported", d.Status)
	}
	if d.Repositories == nil || d.Pages == nil || d.Candidates == nil || d.Reasons == nil {
		return errors.New("discovery lacks its repositories, pages, candidates or reasons")
	}
	for i, repo := range d.Repositories {
		if !raw.IsRepositoryName(repo) || i > 0 && d.Repositories[i-1] >= repo {
			return errors.New("discovery repositories are not canonical, sorted and unique")
		}
	}
	for i, candidate := range d.Candidates {
		if candidate.Number < 1 || !slices.Contains(d.Repositories, candidate.Repository) || i > 0 && compareDiscoveryCandidate(d.Candidates[i-1], candidate) >= 0 {
			return errors.New("discovery candidates are invalid, unsorted or duplicated")
		}
	}
	for i, page := range d.Pages {
		if !slices.Contains(d.Repositories, page.Repository) || !strings.HasPrefix(page.Query, "/") || page.Page < 1 || !filepath.IsLocal(page.RawPath) || path.Clean(page.RawPath) != page.RawPath || !inputDigest(page.SHA256) || page.Next != nil && *page.Next == "" {
			return errors.New("discovery page lacks a valid repository, query, page, raw path, digest or next link")
		}
		if i > 0 && (d.Pages[i-1].Repository > page.Repository || d.Pages[i-1].Repository == page.Repository && d.Pages[i-1].Page >= page.Page) {
			return errors.New("discovery pages are not ordered and unique")
		}
	}
	for _, reason := range d.Reasons {
		if reason.Code == "" || reason.Source == "" || reason.Repository != "" && !raw.IsRepositoryName(reason.Repository) {
			return errors.New("discovery has a malformed reason")
		}
	}
	if d.Status == DiscoveryComplete && (len(d.Reasons) > 0 || len(d.chainReasons()) > 0) {
		return errors.New("complete discovery is not supported by its retained page chains")
	}
	if d.Status != DiscoveryComplete && len(d.Reasons) == 0 {
		return errors.New("non-complete discovery lacks its reasons")
	}
	if d.Status == DiscoveryNotCollected && len(d.Pages) > 0 {
		return errors.New("not-collected discovery carries inventory pages")
	}
	return nil
}

// inventoryTarget splits the path of an inventory request into the API's path prefix
// and, where GitHub named the repository by its numeric id, that id. named is false
// for any path other than the pull request listing of repository in either form.
func inventoryTarget(repository, request string) (prefix, id string, named bool) {
	request, named = strings.CutSuffix(request, "/pulls")
	if !named {
		return "", "", false
	}
	if prefix, named = strings.CutSuffix(request, "/repos/"+repository); named {
		return prefix, "", true
	}
	at := strings.LastIndex(request, "/repositories/")
	if at < 0 {
		return "", "", false
	}
	id = request[at+len("/repositories/"):]
	if n, err := strconv.ParseInt(id, 10, 64); err != nil || n < 1 || strconv.FormatInt(n, 10) != id {
		return "", "", false
	}
	return request[:at], id, true
}

// isInventoryQuery accepts the exact unfiltered created-order query, in any field
// order, with its page number where the page is not the first.
func isInventoryQuery(query string, page int) bool {
	seen, number := 0, 1
	for field := range strings.SplitSeq(query, "&") {
		bit := 0
		switch field {
		case "direction=asc":
			bit = 1
		case "per_page=100":
			bit = 2
		case "sort=created":
			bit = 4
		case "state=all":
			bit = 8
		default:
			value, present := strings.CutPrefix(field, "page=")
			if !present {
				return false
			}
			var err error
			number, err = strconv.Atoi(value)
			if err != nil {
				return false
			}
			bit = 16
		}
		if seen&bit != 0 {
			return false
		}
		seen |= bit
	}
	return seen&15 == 15 && number == page
}
