package config

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// WatchedWorkflow is one entry of a project's `watched_workflows`: a workflow file of one
// repository, and the trigger events whose completed runs on that repository's default branch the
// controller hears, never empty once loaded (`schedule` alone for an entry that names none).
type WatchedWorkflow struct {
	Repository ghrepo.Repository
	File       string
	Events     []string
}

// String is the entry as the file writes it, with the events it resolved to:
// `<owner>/<repo>/<file>@<event>,<event>`.
func (w WatchedWorkflow) String() string {
	return w.Repository.String() + "/" + w.File + "@" + strings.Join(w.Events, ",")
}

var (
	workflowFilePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+\.(yml|yaml)$`)
	gitHubTriggerEvents = []string{
		"branch_protection_rule", "check_run", "check_suite", "create", "delete", "deployment",
		"deployment_status", "discussion", "discussion_comment", "fork", "gollum", "image_version",
		"issue_comment", "issues", "label", "merge_group", "milestone", "page_build", "public",
		"pull_request", "pull_request_review", "pull_request_review_comment", "pull_request_target",
		"push", "registry_package", "release", "repository_dispatch", "schedule", "status", "watch",
		"workflow_call", "workflow_dispatch", "workflow_run",
	}
)

const gitHubTriggerEventsURL = "https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows"

const defaultWatchedEvent = "schedule"

const watchedWorkflowForm = `"<owner>/<repo>/<file>", optionally followed by "@" and the trigger events that count, comma-separated`

func readWatchedWorkflows(value *yaml.Node, key string) ([]WatchedWorkflow, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s is %s, not a list of entries, each %s", key, watchedWorkflowsValueText(value), watchedWorkflowForm)
	}
	if len(value.Content) == 0 {
		return nil, nil
	}
	workflows := make([]WatchedWorkflow, 0, len(value.Content))
	for index, entry := range value.Content {
		field := fmt.Sprintf("%s[%d]", key, index)
		if entry.Kind != yaml.ScalarNode || entry.Tag != "!!str" {
			return nil, fmt.Errorf("%s is %s, not a string: an entry is %s", field, watchedWorkflowsValueText(entry), watchedWorkflowForm)
		}
		workflow, err := parseWatchedWorkflow(field, entry.Value)
		if err != nil {
			return nil, err
		}
		for earlier, named := range workflows {
			if named.File == workflow.File && strings.EqualFold(named.Repository.String(), workflow.Repository.String()) {
				return nil, fmt.Errorf("%s and %s name one workflow: GitHub compares an owner and a repository without case, and a file with it; name the workflow once, with every event it watches",
					watchedWorkflowNamed(fmt.Sprintf("%s[%d]", key, earlier), value.Content[earlier].Value), watchedWorkflowNamed(field, entry.Value))
			}
		}
		workflows = append(workflows, workflow)
	}
	return workflows, nil
}

func parseWatchedWorkflow(field, entry string) (WatchedWorkflow, error) {
	at := watchedWorkflowNamed(field, entry)
	path, events, named := strings.Cut(entry, "@")
	parts := strings.Split(path, "/")
	if len(parts) != 3 {
		return WatchedWorkflow{}, fmt.Errorf("%s is not %s", at, watchedWorkflowForm)
	}
	repository, err := parseRepository(at+": the repository", parts[0]+"/"+parts[1])
	if err != nil {
		return WatchedWorkflow{}, err
	}
	if !workflowFilePattern.MatchString(parts[2]) {
		return WatchedWorkflow{}, fmt.Errorf(`%s: the workflow file is not a file name of .github/workflows: letters, digits, ".", "_" and "-", ending in ".yml" or ".yaml"`, at)
	}
	workflow := WatchedWorkflow{Repository: repository, File: parts[2], Events: []string{defaultWatchedEvent}}
	if !named {
		return workflow, nil
	}
	workflow.Events = strings.Split(events, ",")
	for index, event := range workflow.Events {
		switch {
		case event == "":
			return WatchedWorkflow{}, fmt.Errorf(`%s: "@" must be followed by trigger events, comma-separated, none of them empty; an entry with no "@" watches %s runs alone`, at, defaultWatchedEvent)
		case !slices.Contains(gitHubTriggerEvents, event) && !keyShape(event):
			return WatchedWorkflow{}, shapelessWord(fmt.Sprintf("%s event %d", at, index+1),
				`one of GitHub's trigger events, which a workflow's "on:" names in lower case (`+gitHubTriggerEventsURL+")")
		case !slices.Contains(gitHubTriggerEvents, event):
			return WatchedWorkflow{}, fmt.Errorf(`%s: %q is not one of GitHub's trigger events, which a workflow's "on:" names in lower case (%s)`, at, event, gitHubTriggerEventsURL)
		case slices.Contains(workflow.Events[:index], event):
			return WatchedWorkflow{}, fmt.Errorf("%s names the event %q twice", at, event)
		}
	}
	return workflow, nil
}

func watchedWorkflowShape(entry string) bool {
	path, events, _ := strings.Cut(entry, "@")
	parts := strings.Split(path, "/")
	if len(parts) != 3 || !repositoryShape.MatchString(parts[0]+"/"+parts[1]) || !workflowFilePattern.MatchString(parts[2]) || tokenShaped(entry) {
		return false
	}
	for event := range strings.SplitSeq(events, ",") {
		if event != "" && !keyShape(event) {
			return false
		}
	}
	return true
}

func watchedWorkflowNamed(field, entry string) string {
	if watchedWorkflowShape(entry) {
		return field + " " + strconv.Quote(entry)
	}
	return field
}

func watchedWorkflowsValueText(node *yaml.Node) string {
	switch node.Kind {
	case yaml.MappingNode:
		return "a mapping"
	case yaml.SequenceNode:
		return "a list"
	case yaml.AliasNode:
		return "an alias"
	}
	switch node.Tag {
	case "!!str":
		if watchedWorkflowShape(node.Value) {
			return strconv.Quote(node.Value)
		}
		return "a string"
	case "!!null":
		return "null"
	case "!!bool":
		return "a boolean"
	case "!!int", "!!float":
		return "a number"
	case "!!timestamp":
		return "a timestamp"
	}
	return "a scalar of another tag"
}
