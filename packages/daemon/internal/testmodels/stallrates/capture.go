package stallrates

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// minimumRateLeft is the part of GitHub's hourly budget a capture leaves to other work.
const minimumRateLeft = 5000

// command runs name and answers what it wrote to its standard output; a failed run is UNKNOWN.
func command(name string, args ...string) ([]byte, error) {
	var stdout bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = &stdout, io.Discard
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("UNKNOWN: %s failed (exit %d)", filepath.Base(name), exit.ExitCode())
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// variable is a GraphQL variable gh passes: an int as JSON (-F), a string as text (-f), and none
// at all for nil.
type variable struct {
	name  string
	value any
}

func variableArgs(vars []variable) []string {
	var args []string
	for _, v := range vars {
		switch value := v.value.(type) {
		case int:
			args = append(args, "-F", v.name+"="+strconv.Itoa(value))
		case string:
			args = append(args, "-f", v.name+"="+value)
		}
	}
	return args
}

// truthy says whether raw holds something: not absent, null, false, zero, "" or an empty array
// or object.
func truthy(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return true
	}
	switch value := value.(type) {
	case nil:
		return false
	case bool:
		return value
	case float64:
		return value != 0
	case string:
		return value != ""
	case []any:
		return len(value) > 0
	case map[string]any:
		return len(value) > 0
	}
	return true
}

// graphql asks GitHub's GraphQL API through gh and answers its data, refusing an answer with
// errors and one that leaves less than minimumRateLeft of the budget.
func graphql(gh, query string, vars ...variable) (json.RawMessage, error) {
	out, err := command(gh, append([]string{"api", "graphql", "-f", "query=" + query}, variableArgs(vars)...)...)
	if err != nil {
		return nil, err
	}
	var response struct {
		Data   json.RawMessage `json:"data"`
		Errors json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(out, &response); err != nil {
		return nil, err
	}
	if truthy(response.Errors) || !truthy(response.Data) {
		return nil, errors.New("UNKNOWN: GitHub GraphQL refused the query")
	}
	var limit struct {
		RateLimit struct {
			Remaining int `json:"remaining"`
		} `json:"rateLimit"`
	}
	if err := json.Unmarshal(response.Data, &limit); err != nil {
		return nil, err
	}
	if limit.RateLimit.Remaining < minimumRateLeft {
		return nil, errors.New("UNKNOWN: leaving the last 5,000 GitHub calls for other work")
	}
	return response.Data, nil
}

const eventFields = `filteredCount pageInfo{hasNextPage endCursor} nodes{
 __typename ... on ClosedEvent{createdAt} ... on ReopenedEvent{createdAt}
 ... on MergedEvent{createdAt} ... on BaseRefChangedEvent{createdAt previousRefName currentRefName}
 ... on AutomaticBaseChangeSucceededEvent{createdAt oldBase newBase}}`

const eventTypes = "[CLOSED_EVENT,REOPENED_EVENT,MERGED_EVENT,BASE_REF_CHANGED_EVENT,AUTOMATIC_BASE_CHANGE_SUCCEEDED_EVENT]"

const pullRequestsQuery = `query($cursor:String){rateLimit{remaining} repository(owner:"cybermonklabs",name:"legion"){
          pullRequests(first:100,after:$cursor,orderBy:{field:CREATED_AT,direction:ASC}){
          totalCount pageInfo{hasNextPage endCursor} nodes{number headRefName baseRefName createdAt
          timelineItems(first:100,itemTypes:` + eventTypes + "){ " + eventFields + "}}}}}"

const timelineQuery = `query($n:Int!,$cursor:String){rateLimit{remaining} repository(owner:"cybermonklabs",name:"legion"){
                  pullRequest(number:$n){timelineItems(first:100,after:$cursor,itemTypes:` + eventTypes + "){ " + eventFields + "}}}}"

type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type timeline struct {
	FilteredCount int               `json:"filteredCount"`
	PageInfo      pageInfo          `json:"pageInfo"`
	Nodes         []json.RawMessage `json:"nodes"`
}

// Capture writes into directory the captures Summarize reads: the window's merged pull requests,
// the history of each pull request a measure reads, the phase sample's opening times and its four
// Dispatch step histories. gh is the gh command to call. A capture checks each count it reads
// against GitHub's: an empty, capped or partly read population is UNKNOWN and an error.
func Capture(directory, gh string, log io.Writer) error {
	if err := os.MkdirAll(directory, 0o777); err != nil {
		return err
	}
	// The research's population query; its cap is checked, not silently accepted.
	out, err := command(gh, "pr", "list", "-R", repository, "--state", "merged", "--search", "merged:"+startText+".."+endText,
		"--limit", "1000", "--json", "number,headRefName,createdAt,mergedAt")
	if err != nil {
		return err
	}
	var listed []object
	var mergedPRs []merged
	if err := json.Unmarshal(out, &listed); err != nil {
		return err
	}
	if err := json.Unmarshal(out, &mergedPRs); err != nil {
		return err
	}
	if len(mergedPRs) == 0 || len(mergedPRs) >= 1000 {
		return errors.New("UNKNOWN: empty or capped merged population")
	}
	order := make([]int, 0, len(mergedPRs))
	for i, pr := range mergedPRs {
		if inWindow(pr.MergedAt.at) {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return mergedPRs[a].Number - mergedPRs[b].Number })
	records := make([]object, len(order))
	numbers := map[int]bool{}
	for i, at := range order {
		records[i] = listed[at]
		numbers[mergedPRs[at].Number] = true
	}
	if err := writeRecords(filepath.Join(directory, "merged.json"), records); err != nil {
		return err
	}

	var prs []object
	var histories []history
	var cursor any
	total := 0
	for {
		data, err := graphql(gh, pullRequestsQuery, variable{"cursor", cursor})
		if err != nil {
			return err
		}
		var page struct {
			Repository struct {
				PullRequests struct {
					TotalCount int               `json:"totalCount"`
					PageInfo   pageInfo          `json:"pageInfo"`
					Nodes      []json.RawMessage `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
		}
		if err := json.Unmarshal(data, &page); err != nil {
			return err
		}
		connection := page.Repository.PullRequests
		total = connection.TotalCount
		for _, raw := range connection.Nodes {
			var node struct {
				Number        int      `json:"number"`
				CreatedAt     instant  `json:"createdAt"`
				TimelineItems timeline `json:"timelineItems"`
			}
			if err := json.Unmarshal(raw, &node); err != nil {
				return err
			}
			if node.CreatedAt.at >= windowEnd {
				continue
			}
			items := node.TimelineItems
			events := append([]json.RawMessage{}, items.Nodes...)
			for items.PageInfo.HasNextPage {
				data, err := graphql(gh, timelineQuery, variable{"n", node.Number}, variable{"cursor", items.PageInfo.EndCursor})
				if err != nil {
					return err
				}
				var more struct {
					Repository struct {
						PullRequest struct {
							TimelineItems timeline `json:"timelineItems"`
						} `json:"pullRequest"`
					} `json:"repository"`
				}
				if err := json.Unmarshal(data, &more); err != nil {
					return err
				}
				items = more.Repository.PullRequest.TimelineItems
				events = append(events, items.Nodes...)
			}
			if len(events) != items.FilteredCount {
				return fmt.Errorf("UNKNOWN: #%d event enumeration incomplete", node.Number)
			}
			var record object
			if err := json.Unmarshal(raw, &record); err != nil {
				return err
			}
			record = append(record.without("timelineItems"), field{key: "events", value: events})
			encoded, err := json.Marshal(record)
			if err != nil {
				return err
			}
			var h history
			if err := json.Unmarshal(encoded, &h); err != nil {
				return err
			}
			prs = append(prs, record)
			histories = append(histories, h)
		}
		if !connection.PageInfo.HasNextPage {
			break
		}
		cursor = connection.PageInfo.EndCursor
	}
	data, err := graphql(gh, `query{rateLimit{remaining} search(query:"repo:`+repository+` is:pr created:<`+endText+`",type:ISSUE,first:1){issueCount}}`)
	if err != nil {
		return err
	}
	var search struct {
		Search struct {
			IssueCount int `json:"issueCount"`
		} `json:"search"`
	}
	if err := json.Unmarshal(data, &search); err != nil {
		return err
	}
	distinct := map[int]bool{}
	for _, h := range histories {
		distinct[h.Number] = true
	}
	if len(prs) == 0 || len(prs) != search.Search.IssueCount || len(distinct) != len(prs) {
		return fmt.Errorf("UNKNOWN: PR enumeration read %d of %d historical PRs", len(prs), search.Search.IssueCount)
	}
	// The measures read a PR open on main in the window, and a merged PR, whose base history says
	// whether its merge pushed main; any other PR changes no number, so the capture leaves it out.
	var read []object
	for i, h := range histories {
		keep := numbers[h.Number]
		if !keep {
			spans, err := mainIntervals(h)
			if err != nil {
				return err
			}
			keep = len(spans) > 0
		}
		if keep {
			read = append(read, prs[i])
		}
	}
	if err := writeRecords(filepath.Join(directory, "concurrency.json"), read); err != nil {
		return err
	}

	aliases := make([]string, len(phasePRs))
	for i, sample := range phasePRs {
		aliases[i] = fmt.Sprintf("p%d:pullRequest(number:%d){number createdAt}", sample.number, sample.number)
	}
	data, err = graphql(gh, `query{rateLimit{remaining} repository(owner:"cybermonklabs",name:"legion"){`+strings.Join(aliases, " ")+`}}`)
	if err != nil {
		return err
	}
	var opened struct {
		Repository object `json:"repository"`
	}
	if err := json.Unmarshal(data, &opened); err != nil {
		return err
	}
	byNumber := object{}
	for _, alias := range opened.Repository {
		raw := alias.value.(json.RawMessage)
		if !truthy(raw) {
			return fmt.Errorf("UNKNOWN: GitHub answered no pull request for %s", alias.key)
		}
		var pr struct {
			Number int `json:"number"`
		}
		if err := json.Unmarshal(raw, &pr); err != nil {
			return err
		}
		var members object
		if err := json.Unmarshal(raw, &members); err != nil {
			return err
		}
		byNumber = append(byNumber, field{key: strconv.Itoa(pr.Number), value: members})
	}
	phaseText, err := capturedJSON(byNumber, "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(directory, "phase-prs.json"), append(phaseText, '\n'), 0o666); err != nil {
		return err
	}
	for _, sample := range phasePRs {
		steps, err := command("dispatch", "steps", "--issue", sample.issue)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(directory, sample.issue+".steps"), steps, 0o666); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(log, "Captured %d merged PRs; %d historical PRs (repository total %d); four Dispatch histories\n", len(records), len(prs), total)
	return err
}
