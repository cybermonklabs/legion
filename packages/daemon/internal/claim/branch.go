package claim

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const issueBranchPrefix = "legion/"

const JoinBranchSuffix = ".join"

func IssueBranch(issue string) string { return issueBranchPrefix + issue }

func BranchIssue(branch string) (string, bool) {
	issue, _, ok := BranchTask(branch)
	return issue, ok
}

func MadeBranchIssue(branch string) (string, bool) {
	return BranchIssue(JoinedBranch(branch))
}

func JoinedBranch(branch string) string {
	if joined, ok := strings.CutSuffix(branch, JoinBranchSuffix); ok {
		if _, named := BranchIssue(joined); named {
			return joined
		}
	}
	return branch
}

var taskSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

var notSlugs = []string{
	"lock",
	"removing",
	strings.TrimPrefix(JoinBranchSuffix, "."),
}

var laterGive = regexp.MustCompile(`^([^.]+)\.([2-9]|[1-9][0-9]+)$`)

func IsTaskSlug(slug string) bool {
	return taskSlug.MatchString(slug) && !slices.Contains(notSlugs, slug)
}

func TaskBranch(issue, slug string) string {
	if slug == "" {
		return IssueBranch(issue)
	}
	return IssueBranch(issue) + "." + slug
}

func TaskBranchOfGive(issue, slug string, give int) string {
	if give <= 1 {
		return TaskBranch(issue, slug)
	}
	return TaskBranch(issue, slug) + "." + strconv.Itoa(give)
}

func BranchTask(branch string) (issue, part string, ok bool) {
	name, ok := strings.CutPrefix(branch, issueBranchPrefix)
	if !ok {
		return "", "", false
	}
	key, part, dotted := strings.Cut(name, ".")
	if !IsIssueKey(key) || dotted && !isTaskPart(part) {
		return "", "", false
	}
	return key, part, true
}

func BranchName(branch string) (issue, name string, ok bool) {
	issue, _, ok = BranchTask(branch)
	if !ok {
		return "", "", false
	}
	return issue, strings.TrimPrefix(branch, issueBranchPrefix), true
}

func isTaskPart(part string) bool {
	if IsTaskSlug(part) {
		return true
	}
	given := laterGive.FindStringSubmatch(part)
	return given != nil && IsTaskSlug(given[1])
}
