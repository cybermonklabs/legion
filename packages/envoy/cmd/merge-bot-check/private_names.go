package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func privateNamesCommand() subcommand {
	command := newSubcommand("private-names", "Checks whether a named check caused incorrect omissions from the day's recorded groups.\nEvidence: Dispatch groups, GitHub base-change and force-push timelines and check runs at each omitted head. An unchanged omission is also judged at the next recorded group; unrecorded passes are not judged.",
		collectPrivateNames, checkPrivateNames)
	command.flags = func(fs *flag.FlagSet, o *options) {
		fs.StringVar(&o.day, "day", "", "UTC date, YYYY-MM-DD")
		fs.StringVar(&o.checkName, "check-name", "", "exact check name used for the staging exemption")
	}
	command.liveArgs = func(o *options, _ *flag.FlagSet) error {
		if _, err := time.Parse(time.DateOnly, o.day); err != nil {
			return errors.New("--day must be YYYY-MM-DD")
		}
		return nil
	}
	command.prepare = func(data any, o options, _ *flag.FlagSet) error {
		r := data.(*privateNamesRecord)
		if r.Repo == "" {
			r.Repo = o.repo
		}
		if err := replayRepo(r.Repo, o); err != nil {
			return err
		}
		var err error
		r.Day, err = replaySelector(r.Day, o.day, "--day")
		if err != nil {
			return err
		}
		if r.CheckName != "" && o.checkName != "" && r.CheckName != o.checkName {
			return fmt.Errorf("--check-name %q differs from the recorded check name %q", o.checkName, r.CheckName)
		}
		if r.CheckName == "" {
			r.CheckName = o.checkName
		}
		return nil
	}
	return command
}

type privateNamesGroup struct {
	ID      string    `json:"id"`
	PassAt  time.Time `json:"pass_at"`
	Members []struct {
		Number int    `json:"number"`
		Head   string `json:"head"`
	} `json:"members"`
	LeftOut []struct {
		Number int    `json:"number"`
		Head   string `json:"head"`
		Reason string `json:"reason"`
		Check  string `json:"check"`
	} `json:"left_out"`
}

type privateNamesBaseEvent struct {
	Type            string    `json:"__typename"`
	CreatedAt       time.Time `json:"createdAt"`
	PreviousRefName string    `json:"previousRefName,omitempty"`
	CurrentRefName  string    `json:"currentRefName,omitempty"`
	OldBase         string    `json:"oldBase,omitempty"`
	NewBase         string    `json:"newBase,omitempty"`
}

type privateNamesBase struct {
	BaseRefName string                  `json:"base_ref_name"`
	Events      []privateNamesBaseEvent `json:"events"`
	Error       string                  `json:"error,omitempty"`
}

type privateNamesCheckRun struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	HeadSHA     string     `json:"head_sha"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
}

type privateNamesRecord struct {
	CheckName          string                            `json:"check_name,omitempty"`
	Repo               string                            `json:"repo"`
	Day                string                            `json:"day"`
	DefaultBranch      string                            `json:"default_branch"`
	DefaultBranchError string                            `json:"default_branch_error,omitempty"`
	Groups             []privateNamesGroup               `json:"groups"`
	LaterGroups        []privateNamesGroup               `json:"later_groups,omitempty"`
	Bases              map[string]privateNamesBase       `json:"bases"`
	CheckRuns          map[string][]privateNamesCheckRun `json:"check_runs"`
	CheckRunErrors     map[string]string                 `json:"check_run_errors,omitempty"`
}

func collectPrivateNames(ctx context.Context, c *apiClient, o options, r *privateNamesRecord) error {
	r.Repo, r.Day, r.CheckName = o.repo, o.day, o.checkName
	if strings.TrimSpace(r.CheckName) == "" {
		return errors.New("supply --check-name for the check being audited")
	}
	r.Bases = make(map[string]privateNamesBase)
	r.CheckRuns = make(map[string][]privateNamesCheckRun)
	r.CheckRunErrors = make(map[string]string)
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.get(ctx, "/repos/"+o.repo, &repo); err != nil {
		r.DefaultBranchError = err.Error()
	} else {
		r.DefaultBranch = repo.DefaultBranch
	}
	var groups struct {
		Groups []privateNamesGroup `json:"groups"`
	}
	if err := c.dispatchGet(ctx, "groups", o.repo, o.day, &groups); err != nil {
		return err
	}
	r.Groups = groups.Groups
	day, err := time.Parse(time.DateOnly, o.day)
	if err != nil {
		return err
	}
	hasPrivateRow := false
	if len(r.Groups) > 0 {
		for _, row := range r.Groups[len(r.Groups)-1].LeftOut {
			if row.Reason == string(mergebot.LeftOutCheckNotPassed) && row.Check == r.CheckName {
				hasPrivateRow = true
			}
		}
	}
	for day = day.AddDate(0, 0, 1); hasPrivateRow && !day.After(time.Now().UTC()); day = day.AddDate(0, 0, 1) {
		var later struct {
			Groups []privateNamesGroup `json:"groups"`
		}
		if err := c.dispatchGet(ctx, "groups", o.repo, day.Format(time.DateOnly), &later); err != nil {
			return err
		}
		if later.Groups == nil {
			return fmt.Errorf("groups for %s are unreadable", day.Format(time.DateOnly))
		}
		if len(later.Groups) != 0 {
			r.LaterGroups = later.Groups
			break
		}
	}
	readBase := func(number int) {
		if number <= 0 {
			return
		}
		key := strconv.Itoa(number)
		if _, ok := r.Bases[key]; ok {
			return
		}
		base, err := c.privateNamesBase(ctx, o.repo, number)
		if err != nil {
			base.Error = err.Error()
		}
		r.Bases[key] = base
	}
	for _, group := range r.Groups {
		for _, member := range group.Members {
			readBase(member.Number)
		}
		for _, row := range group.LeftOut {
			if row.Reason != string(mergebot.LeftOutCheckNotPassed) || row.Check != r.CheckName {
				continue
			}
			readBase(row.Number)
			if row.Head == "" {
				continue
			}
			if _, ok := r.CheckRuns[row.Head]; ok {
				continue
			}
			if _, ok := r.CheckRunErrors[row.Head]; ok {
				continue
			}
			path := "/repos/" + o.repo + "/commits/" + url.PathEscape(row.Head) + "/check-runs?check_name=" + url.QueryEscape(r.CheckName) + "&filter=all"
			runs, err := pageList[privateNamesCheckRun](ctx, c, path, "check_runs")
			if err != nil {
				r.CheckRunErrors[row.Head] = err.Error()
				continue
			}
			if runs == nil {
				runs = []privateNamesCheckRun{}
			}
			r.CheckRuns[row.Head] = runs
		}
	}
	return nil
}

func (c *apiClient) privateNamesBase(ctx context.Context, repo string, number int) (privateNamesBase, error) {
	owner, name, _ := strings.Cut(repo, "/")
	const query = `query($owner:String!,$repo:String!,$number:Int!,$after:String){repository(owner:$owner,name:$repo){pullRequest(number:$number){baseRefName timelineItems(itemTypes:[BASE_REF_CHANGED_EVENT,AUTOMATIC_BASE_CHANGE_SUCCEEDED_EVENT,HEAD_REF_FORCE_PUSHED_EVENT],first:100,after:$after){pageInfo{hasNextPage endCursor} nodes{__typename ... on BaseRefChangedEvent{createdAt previousRefName currentRefName} ... on AutomaticBaseChangeSucceededEvent{createdAt oldBase newBase} ... on HeadRefForcePushedEvent{createdAt}}}}}}`
	base := privateNamesBase{Events: []privateNamesBaseEvent{}}
	var after *string
	seen := map[string]bool{}
	for {
		var response struct {
			Repository *struct {
				PullRequest *struct {
					BaseRefName string `json:"baseRefName"`
					Timeline    *struct {
						PageInfo *struct {
							Next   *bool  `json:"hasNextPage"`
							Cursor string `json:"endCursor"`
						} `json:"pageInfo"`
						Nodes []privateNamesBaseEvent `json:"nodes"`
					} `json:"timelineItems"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := c.graphql(ctx, query, map[string]any{"owner": owner, "repo": name, "number": number, "after": after}, &response); err != nil {
			return base, err
		}
		if response.Repository == nil || response.Repository.PullRequest == nil || response.Repository.PullRequest.Timeline == nil {
			return base, fmt.Errorf("base timeline for #%d is unreadable", number)
		}
		pr := response.Repository.PullRequest
		page := pr.Timeline
		if pr.BaseRefName == "" || page.PageInfo == nil || page.PageInfo.Next == nil || page.Nodes == nil {
			return base, fmt.Errorf("base timeline for #%d is incomplete", number)
		}
		if base.BaseRefName != "" && base.BaseRefName != pr.BaseRefName {
			return base, fmt.Errorf("base changed while reading timeline for #%d", number)
		}
		base.BaseRefName = pr.BaseRefName
		base.Events = append(base.Events, page.Nodes...)
		if !*page.PageInfo.Next {
			return base, nil
		}
		cursor := page.PageInfo.Cursor
		if cursor == "" || seen[cursor] {
			return base, fmt.Errorf("base timeline for #%d has no advancing cursor", number)
		}
		seen[cursor] = true
		after = &cursor
	}
}

func privateNamesBaseAt(base privateNamesBase, pass time.Time) (string, error) {
	if base.Error != "" || base.Events == nil || base.BaseRefName == "" {
		return "", fmt.Errorf("base timeline is unreadable: %s", base.Error)
	}
	pass = pass.Truncate(time.Second)
	var first time.Time
	old := ""
	for _, event := range base.Events {
		if event.CreatedAt.IsZero() {
			return "", fmt.Errorf("base-change event has no time")
		}
		if event.Type == "HeadRefForcePushedEvent" {
			continue
		}
		if event.CreatedAt.Truncate(time.Second).Equal(pass) {
			return "", fmt.Errorf("base changed at the pass")
		}
		if !event.CreatedAt.Truncate(time.Second).After(pass) || (!first.IsZero() && !event.CreatedAt.Before(first)) {
			continue
		}
		first = event.CreatedAt
		switch event.Type {
		case "BaseRefChangedEvent":
			old = event.PreviousRefName
		case "AutomaticBaseChangeSucceededEvent":
			old = event.OldBase
		default:
			return "", fmt.Errorf("unrecognized base-change event %q", event.Type)
		}
	}
	if !first.IsZero() {
		if old == "" {
			return "", fmt.Errorf("base-change event has no previous base")
		}
		return old, nil
	}
	return base.BaseRefName, nil
}

func privateNamesRecentDeparture(base privateNamesBase, defaultBranch string, pass time.Time) bool {
	for _, event := range base.Events {
		old := ""
		switch event.Type {
		case "BaseRefChangedEvent":
			old = event.PreviousRefName
		case "AutomaticBaseChangeSucceededEvent":
			old = event.OldBase
		}
		if old == defaultBranch && !event.CreatedAt.Before(pass.Add(-delivery.WindowReconcileInterval)) && event.CreatedAt.Before(pass.Truncate(time.Second)) {
			return true
		}
	}
	return false
}

func privateNamesWrong(runs []privateNamesCheckRun, checkName, head string, pass time.Time) (bool, error) {
	var deciding *privateNamesCheckRun
	for i := range runs {
		run := &runs[i]
		if run.ID <= 0 || run.Status == "" {
			return false, fmt.Errorf("check run lacks id or status")
		}
		if run.Name != checkName || run.HeadSHA != head {
			return false, fmt.Errorf("check run %d does not match %s at the judged head", run.ID, checkName)
		}
		if run.StartedAt != nil && run.StartedAt.Truncate(time.Second).After(pass.Truncate(time.Second)) {
			continue
		}
		if deciding == nil || run.ID > deciding.ID {
			deciding = run
		}
	}
	if deciding != nil && deciding.StartedAt != nil && deciding.StartedAt.Truncate(time.Second).Equal(pass.Truncate(time.Second)) {
		return false, fmt.Errorf("check run %d started in the pass's second", deciding.ID)
	}
	if deciding == nil || deciding.StartedAt == nil || deciding.Status != "completed" || cievidence.Conclusion(deciding.Conclusion).Class() != cievidence.ClassPass {
		return false, nil
	}
	if deciding.CompletedAt == nil || deciding.CompletedAt.IsZero() {
		return false, fmt.Errorf("successful check run %d has no completion time", deciding.ID)
	}
	return !deciding.CompletedAt.Add(time.Second).After(pass.Add(-delivery.WindowReconcileInterval)), nil
}

func privateNamesBound(next *privateNamesGroup, base privateNamesBase, pass time.Time, number int, head string) (time.Time, bool) {
	if next == nil || !next.PassAt.After(pass) {
		return time.Time{}, false
	}
	matches := false
	for _, member := range next.Members {
		matches = matches || member.Number == number && member.Head == head
	}
	for _, row := range next.LeftOut {
		matches = matches || row.Number == number && row.Head == head
	}
	if !matches {
		return time.Time{}, false
	}
	for _, event := range base.Events {
		if event.CreatedAt.IsZero() || (!event.CreatedAt.Before(pass.Truncate(time.Second)) && !event.CreatedAt.After(next.PassAt)) {
			return time.Time{}, false
		}
	}
	return next.PassAt, true
}

func checkPrivateNames(r *privateNamesRecord, o options) result {
	var out result
	if r.Groups == nil {
		out.unread("groups for %s are unreadable", r.Day)
		return out
	}
	rows := 0
	for _, group := range r.Groups {
		rows += len(group.Members) + len(group.LeftOut)
	}
	if rows == 0 {
		out.unread("no row read for %s", r.Day)
		return out
	}
	if r.CheckName != "" && o.checkName != "" && r.CheckName != o.checkName {
		out.unread("--check-name %q differs from the recorded check name %q", o.checkName, r.CheckName)
		return out
	}
	checkName := r.CheckName
	if checkName == "" {
		checkName = o.checkName
	}
	if strings.TrimSpace(checkName) == "" {
		out.unread("the group record for %s names no check to audit; supply --check-name", r.Day)
		return out
	}
	mainRead, mainWrong, mainUnknown := 0, 0, 0
	stackedStaged, stackedWrong, stackedUnknown := 0, 0, 0
	noBound := 0
	type omission struct {
		number int
		head   string
	}
	var previousWrong map[omission]bool
	baseAt := func(group privateNamesGroup, number int, head string) (string, error) {
		if number <= 0 || head == "" || group.PassAt.IsZero() {
			return "", fmt.Errorf("missing pull request number, head or pass time")
		}
		if r.DefaultBranch == "" || r.DefaultBranchError != "" {
			return "", fmt.Errorf("default branch is unreadable: %s", r.DefaultBranchError)
		}
		base, ok := r.Bases[strconv.Itoa(number)]
		if !ok {
			return "", fmt.Errorf("base timeline was not read")
		}
		return privateNamesBaseAt(base, group.PassAt)
	}
	for i, group := range r.Groups {
		var currentWrong map[omission]bool
		var next *privateNamesGroup
		if i+1 < len(r.Groups) {
			next = &r.Groups[i+1]
		} else if len(r.LaterGroups) != 0 {
			next = &r.LaterGroups[0]
		}
		for _, member := range group.Members {
			base, err := baseAt(group, member.Number, member.Head)
			if err != nil {
				stackedUnknown++
				out.unread("group %s member #%d: %v", group.ID, member.Number, err)
			} else if base != r.DefaultBranch {
				stackedStaged++
			}
		}
		for _, row := range group.LeftOut {
			if row.Reason != string(mergebot.LeftOutCheckNotPassed) {
				continue
			}
			if row.Check == "" {
				mainUnknown++
				out.unread("group %s left-out #%d: check is unreadable", group.ID, row.Number)
				continue
			}
			if row.Check != checkName {
				continue
			}
			key := omission{row.Number, row.Head}
			alreadyWrong := previousWrong[key]
			if alreadyWrong {
				_, alreadyWrong = privateNamesBound(&group, r.Bases[strconv.Itoa(row.Number)], r.Groups[i-1].PassAt, row.Number, row.Head)
			}
			bound, bounded := privateNamesBound(next, r.Bases[strconv.Itoa(row.Number)], group.PassAt, row.Number, row.Head)
			if !bounded {
				noBound++
			}
			base, err := baseAt(group, row.Number, row.Head)
			if err != nil {
				mainUnknown++
				out.unread("group %s left-out #%d: %v", group.ID, row.Number, err)
				continue
			}
			if base != r.DefaultBranch {
				if privateNamesRecentDeparture(r.Bases[strconv.Itoa(row.Number)], r.DefaultBranch, group.PassAt) {
					mainUnknown++
					out.unread("group %s left-out #%d: base changed from default branch within the observation margin", group.ID, row.Number)
					continue
				}
				if !alreadyWrong {
					stackedWrong++
					out.fail("group %s stacked #%d was left out for %s", group.ID, row.Number, checkName)
				}
				if currentWrong == nil {
					currentWrong = make(map[omission]bool)
				}
				currentWrong[key] = true
				continue
			}
			runs, ok := r.CheckRuns[row.Head]
			if !ok || runs == nil || r.CheckRunErrors[row.Head] != "" {
				mainUnknown++
				out.unread("group %s left-out #%d: check runs are unreadable: %s", group.ID, row.Number, r.CheckRunErrors[row.Head])
				continue
			}
			wrong, err := privateNamesWrong(runs, checkName, row.Head, group.PassAt)
			if err != nil {
				mainUnknown++
				out.unread("group %s left-out #%d: %v", group.ID, row.Number, err)
				continue
			}
			if !wrong && bounded {
				wrong, err = privateNamesWrong(runs, checkName, row.Head, bound)
				if err != nil {
					mainUnknown++
					out.unread("group %s left-out #%d at bound: %v", group.ID, row.Number, err)
					continue
				}
			}
			mainRead++
			if wrong && !alreadyWrong {
				mainWrong++
				out.fail("group %s main-based #%d was left out after %s passed", group.ID, row.Number, checkName)
			}
			if wrong || alreadyWrong {
				if currentWrong == nil {
					currentWrong = make(map[omission]bool)
				}
				currentWrong[key] = true
			}
		}
		previousWrong = currentWrong
	}
	out.summary = append(out.summary,
		fmt.Sprintf("main-based %s left-outs: %d read, %d wrong, %d UNKNOWN", checkName, mainRead, mainWrong, mainUnknown),
		fmt.Sprintf("stacked heads: %d staged, %d left out for %s, %d UNKNOWN", stackedStaged, stackedWrong, checkName, stackedUnknown),
		fmt.Sprintf("rows with no bounding row: %d", noBound))
	if mainRead+mainWrong+mainUnknown+stackedStaged+stackedWrong+stackedUnknown == 0 {
		out.unread("no %s row or stacked member to judge for %s", checkName, r.Day)
	}
	return out
}
