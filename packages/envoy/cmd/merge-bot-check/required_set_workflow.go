package main

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"gopkg.in/yaml.v3"
)

const stagingBranches = "automation/merge-bot/**"

const (
	ciReadyCondition = "github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft"
	ciReadyName      = "${{ (" + ciReadyCondition + ") && 'ci' || 'ci (not run)' }}"
)

var defaultPullRequestTypes = []string{"opened", "synchronize", "reopened"}

func readWorkflow(text string) (evidence, error) {
	decoder := yaml.NewDecoder(strings.NewReader(text))
	var doc, next yaml.Node
	if err := decoder.Decode(&doc); err != nil {
		return evidence{}, fmt.Errorf("not YAML: %w", err)
	}
	if err := decoder.Decode(&next); !errors.Is(err, io.EOF) {
		if err != nil {
			return evidence{}, fmt.Errorf("not YAML: %w", err)
		}
		return evidence{}, errors.New("it holds more than one YAML document")
	}
	return observed("", &doc), nil
}

type yamlBlock string

func (e evidence) decodeYAML(node *yaml.Node) any {
	switch node.Kind {
	case yaml.DocumentNode:
		if len(node.Content) == 1 {
			return e.decodeYAML(node.Content[0])
		}
	case yaml.AliasNode:
		return e.decodeYAML(node.Alias)
	case yaml.MappingNode:
		fields := make(map[string]any)
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := observed(e.path, node.Content[i])
			if node.Content[i].ShortTag() == "!!merge" {
				e.unread("uses a merge key (<<), which this check does not read")
			}
			read := key.read(evidenceText)
			name, scalar := read.value.(string)
			if !scalar {
				e.unread("has a key that is not a scalar string")
			}
			if !read.readable {
				key.unread("names an event that is not a non-empty string")
			}
			if _, repeated := fields[name]; repeated {
				e.unread(fmt.Sprintf("repeats the key %q", name))
			}
			fields[name] = node.Content[i+1]
		}
		return fields
	case yaml.SequenceNode:
		items := make([]any, len(node.Content))
		for i, child := range node.Content {
			items[i] = child
		}
		return items
	case yaml.ScalarNode:
		switch node.ShortTag() {
		case "!!str":
			if node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
				return yamlBlock(node.Value)
			}
			return node.Value
		case "!!null":
			return nil
		case "!!bool":
			return strings.EqualFold(node.Value, "true")
		}
	}
	return node
}

func workflowTriggers(top evidence) (events []string, config evidence) {
	on := top.field("on")
	if on.missing() {
		on.unread("it has no on: key")
	}
	config = observed(on.path, map[string]any{})
	read := on.read(evidenceShape{allowEmpty: true})
	if read.block {
		on.unread("its on: key names an event as a block scalar")
	}
	switch read.value.(type) {
	case map[string]any:
		events, config = on.keys(), on
	case []any:
		for _, item := range on.items(false, "its on: key names no event") {
			events = append(events, item.require(evidenceText, "its on: key names an event that is not a non-empty string").(string))
		}
	default:
		events = []string{on.require(evidenceText, "its on: key names an event that is not a non-empty string").(string)}
	}
	if len(events) == 0 {
		on.unread("its on: key names no event")
	}
	return events, config
}

func (target requiredSetTarget) checkPullRequestWorkflow(out *result, top evidence, triggers []string, config evidence, profile string, wantStagingPush bool) {
	var hasPullRequest, hasPush, hasStagingPush bool
	pushRead := true
	for _, event := range triggers {
		switch event {
		case "pull_request":
			hasPullRequest = true
		case "push":
			hasPush = true
			pushRead = judgeEvidence(out, func() {
				staging, alone := stagingPushFilter(config.field("push"))
				hasStagingPush = staging
				if !alone {
					out.fail("%s has a push trigger other than branches: ['%s'] alone", target.Workflow, stagingBranches)
				}
			})
		default:
			out.fail("%s has a %s trigger; the pull-request workflow permits only pull_request and pushes to %s", target.Workflow, event, stagingBranches)
		}
	}
	if !hasPullRequest {
		out.fail("%s has no pull_request trigger", target.Workflow)
	}
	switch {
	case wantStagingPush && pushRead && !hasStagingPush:
		out.fail("%s has no push trigger for %s, so no merge bot staging push starts its run", target.Workflow, stagingBranches)
	case !wantStagingPush && hasPush:
		out.fail("%s has a push trigger, but under the profile %s it has none", target.Workflow, profile)
	}
	jobs := top.field("jobs")
	for _, job := range jobs.keys() {
		fields := jobs.field(job)
		if job != mergebot.CICheck {
			out.fail("%s has unexpected job %q; a staging push's run must list ci alone, since GitHub lists a skipped job too", target.Workflow, job)
			continue
		}
		judgeEvidence(out, func() {
			if len(fields.keys()) == 0 {
				fields.unread(fmt.Sprintf("job %q enumerated no fields", job))
			}
			if !fields.field("needs").missing() {
				out.fail("%s job %q must not depend on other jobs", target.Workflow, job)
			}
		})
		draftName := false
		nameRead := judgeEvidence(out, func() {
			draftName = target.checkCIJob(out, job, fields)
		})
		if hasPullRequest {
			target.checkPullRequestTrigger(out, job, config.field("pull_request"), draftName, nameRead)
		}
	}
	if jobs.field(mergebot.CICheck).missing() {
		out.fail("%s has no job %s", target.Workflow, mergebot.CICheck)
	}
}

func (target requiredSetTarget) checkCIJob(out *result, job string, fields evidence) bool {
	name, condition := fields.field("name"), fields.field("if")
	text := name.optionalText()
	draftName := text == ciReadyName
	if hasCondition := !condition.missing(); hasCondition {
		value := condition.require(evidenceShape{}, "is not a readable condition")
		if value == ciReadyCondition && !draftName && (text == "" || text == mergebot.CICheck) {
			out.fail("%s job %q skips a draft under the check name %q, which GitHub reports as a passing check; name it %s", target.Workflow, job, mergebot.CICheck, ciReadyName)
			return draftName
		}
	}
	switch {
	case draftName:
		if condition.missing() || condition.require(evidenceShape{}, "is not a readable condition") != ciReadyCondition {
			out.fail("%s job %q is named %s only on a staging push or a pull request that is not a draft, so it must run with if: %s", target.Workflow, job, mergebot.CICheck, ciReadyCondition)
		}
	case text != "" && text != mergebot.CICheck:
		out.fail("%s job %q must keep the check name %q, or skip only a draft under the name %s", target.Workflow, job, mergebot.CICheck, ciReadyName)
	case !condition.missing():
		out.fail("%s job %q must run on every pull request and every push to %s, with no if, or skip only a draft with if: %s", target.Workflow, job, stagingBranches, ciReadyCondition)
	}
	return draftName
}

func (target requiredSetTarget) checkPullRequestTrigger(out *result, job string, trigger evidence, draftName, nameRead bool) {
	judgeEvidence(out, func() {
		if trigger.missing() || trigger.null() {
			trigger = observed(trigger.path, map[string]any{})
		}
		if !trigger.read(objectValue).readable {
			out.unread("%s's pull_request trigger: not a YAML mapping (%s)", target.Workflow, trigger.path)
			return
		}
		for _, key := range trigger.keys() {
			switch key {
			case "types":
			case "branches", "branches-ignore", "paths", "paths-ignore":
				out.fail("%s's pull_request trigger has a %s filter, but job %q must run for every pull request into %s, so the trigger takes no branch or path filter", target.Workflow, key, job, target.Branch)
			default:
				out.unread("%s's pull_request trigger has the key %q, which this check does not read", target.Workflow, key)
			}
		}
		judgeEvidence(out, func() {
			types := defaultPullRequestTypes
			if field := trigger.field("types"); !field.missing() {
				types = field.workflowTypes(target.Workflow)
			}
			if !nameRead {
				return
			}
			want := slices.Clone(defaultPullRequestTypes)
			if draftName {
				want = append(want, "ready_for_review")
			}
			var missing []string
			for _, event := range want {
				if !slices.Contains(types, event) {
					missing = append(missing, event)
				}
			}
			if len(missing) > 0 {
				out.fail("%s job %q must run on the pull_request types %s, but the trigger leaves out %s", target.Workflow, job, strings.Join(want, ", "), strings.Join(missing, ", "))
			}
		})
	})
}

func (e evidence) workflowTypes(workflow string) []string {
	switch e.read(evidenceShape{allowEmpty: true}).value.(type) {
	case string:
		return []string{e.text()}
	case []any:
		return e.textList(false, "pull_request trigger enumerated no types")
	default:
		panic(unreadEvidence(fmt.Sprintf("%s's pull_request trigger: its types are not a string or a list of strings (%s)", workflow, e.path)))
	}
}

func stagingPushFilter(push evidence) (staging, alone bool) {
	if push.missing() || push.null() {
		return true, false
	}
	names := push.keys()
	branches := push.field("branches")
	if branches.missing() {
		return false, false
	}
	list := branches.textList(false, "push trigger enumerated no branches")
	staging = slices.Contains(list, stagingBranches)
	return staging, staging && len(names) == 1 && len(list) == 1
}
