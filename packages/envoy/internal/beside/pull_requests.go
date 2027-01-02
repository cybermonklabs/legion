package beside

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

const pullRequestsKept = 512

type pullRequestView struct {
	Skip     bool
	Text     string
	Unfollow []string
}

type pullRequests struct {
	heads   remembered[string]
	shown   remembered[string]
	decided remembered[pullRequestView]
}

func viewPullRequest(seen *pullRequests, e listenerwire.Envelope, subject string, follows []string, every bool) pullRequestView {
	tokens, ok := githubTokens(subject)
	if !ok || tokens[3] != "pr" || !digitsOnly(tokens[4]) || len(tokens) > 6 || (len(tokens) == 6 && tokens[5] != "checks") {
		return pullRequestView{}
	}
	key := firstOf(e.EventID, e.DedupeKey)
	if view, again := seen.decided.get(key); again && key != "" {
		view.Unfollow = nil
		return view
	}
	pull := strings.Join(tokens[1:5], ".")
	var view pullRequestView
	if len(tokens) == 5 {
		var event struct {
			Kind    string `json:"kind"`
			Action  string `json:"action"`
			HeadSHA string `json:"head_sha"`
		}
		if json.Unmarshal([]byte(e.Payload), &event) != nil || event.Kind != "pr" {
			return pullRequestView{}
		}
		if event.HeadSHA != "" {
			seen.heads.put(pull, event.HeadSHA)
		}
		switch event.Action {
		case "closed":
			view.Unfollow = slices.DeleteFunc(slices.Clone(follows), func(topic string) bool { return !namesPullRequest(topic, tokens) })
			if len(view.Unfollow) > 0 {
				left := slices.DeleteFunc(slices.Clone(view.Unfollow), func(topic string) bool { return slices.Contains(view.Unfollow, topic+".>") })
				view.Text = cardText(e, subject) + "\n\nThis session no longer follows this pull request, since it is closed: it left " +
					strings.Join(left, ", ") + ". To follow it again: envoy topic follow " + subject + ".>"
			}
		case "reopened", "dequeued":
		default:
			view.Skip = !every
		}
	} else {
		var sum settlement
		if json.Unmarshal([]byte(e.Payload), &sum) != nil || sum.Kind != "checks" {
			return pullRequestView{}
		}
		result, runs := sum.result()
		var failing []string
		for _, check := range sum.Failing {
			failing = append(failing, check.Name)
		}
		slices.Sort(failing)
		said, last := result+"\n"+strings.Join(failing, "\n"), pull+"@"+sum.SHA
		named := every || slices.ContainsFunc(follows, func(topic string) bool { return namesExactly(topic, subject) })
		head, known := seen.heads.get(pull)
		shown, before := seen.shown.get(last)
		switch {
		case named:
		case known && head != sum.SHA, sum.Superseded == "true" && before && shown == said:
			view.Skip = true
		default:
			short := e
			short.Payload, short.PayloadSummary = sum.short(result, runs, subject), ""
			view.Text = cardText(short, subject)
		}
		if !view.Skip {
			seen.shown.put(last, said)
		}
	}
	if key != "" {
		seen.decided.put(key, view)
	}
	return view
}

type settlement struct {
	Kind       string `json:"kind"`
	Repo       string `json:"repo"`
	Number     string `json:"number"`
	SHA        string `json:"sha"`
	Superseded string `json:"superseded_settlement"`
	Failing    []struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	} `json:"failing_checks"`
	Details   json.RawMessage `json:"check_run_details"`
	Passed    checkGroup      `json:"passed"`
	Failed    checkGroup      `json:"failed"`
	Cancelled checkGroup      `json:"cancelled"`
	Skipped   checkGroup      `json:"skipped"`
	Running   checkGroup      `json:"running"`
	Queued    checkGroup      `json:"queued"`
}

type checkGroup struct {
	Count int `json:"count"`
}

var runGroups = []string{"passed", "failed", "cancelled", "skipped", "running", "queued"}

func (s settlement) result() (string, map[string]int) {
	var details []json.RawMessage
	if json.Unmarshal(s.Details, &details) != nil || len(details) == 0 {
		return "unknown", nil
	}
	runs, current := map[string]int{}, 0
	for _, raw := range details {
		var run struct {
			Name        string          `json:"name"`
			ID          json.RawMessage `json:"id"`
			Group       string          `json:"group"`
			Disposition string          `json:"disposition"`
		}
		id := ""
		if json.Unmarshal(raw, &run) == nil {
			id = strings.Trim(string(run.ID), `"`)
		}
		switch {
		case run.Name == "" || run.Group == "" || id == "" || id == "0" || id == "null":
			return "unknown", nil
		case run.Disposition == "current":
			runs[run.Group]++
			current++
		case run.Disposition == "unresolved":
			runs["unresolved"]++
		default:
			return "unknown", nil
		}
	}
	switch {
	case runs["failed"] > 0 || runs["cancelled"] > 0:
		return "failed", runs
	case runs["unresolved"] > 0 || runs["running"] > 0 || runs["queued"] > 0:
		return "incomplete", runs
	case runs["passed"] > 0 && runs["passed"]+runs["skipped"] == current:
		return "passed", runs
	}
	return "unknown", runs
}

func (s settlement) short(result string, runs map[string]int, subject string) string {
	var out strings.Builder
	fmt.Fprintf(&out, "repository: %s\npull_request: %s\nsha: %s\nresult: %s\n", s.Repo, s.Number, s.SHA, result)
	counted, what := runs, "runs"
	if runs == nil {
		counted, what = map[string]int{}, "checks"
		for at, group := range []checkGroup{s.Passed, s.Failed, s.Cancelled, s.Skipped, s.Running, s.Queued} {
			counted[runGroups[at]] = group.Count
		}
	}
	var counts []string
	for _, group := range append(slices.Concat(runGroups, otherGroups(counted)), "unresolved") {
		if counted[group] > 0 {
			counts = append(counts, fmt.Sprint(counted[group], " ", group))
		}
	}
	if len(counts) > 0 {
		fmt.Fprintf(&out, "%s: %s\n", what, strings.Join(counts, ", "))
	}
	if len(s.Failing) > 0 {
		out.WriteString("failing_checks:\n")
		for _, check := range s.Failing {
			fmt.Fprintf(&out, "- %s: %s\n", check.Name, firstOf(check.URL, "no link"))
		}
	}
	if s.Superseded == "true" {
		out.WriteString("This result replaces an earlier one for the same commit.\n")
	}
	out.WriteString("This is the result alone. To get every run, follow the topic by its own name: envoy topic follow " + subject)
	return out.String()
}

func otherGroups(counted map[string]int) []string {
	var others []string
	for group := range counted {
		if !slices.Contains(runGroups, group) && group != "unresolved" {
			others = append(others, group)
		}
	}
	slices.Sort(others)
	return others
}

func githubTokens(topic string) ([]string, bool) {
	tokens := strings.Split(strings.TrimPrefix(topic, bus.NotificationTopicPrefix), ".")
	return tokens, len(tokens) >= 5 && tokens[0] == "github"
}

func namesPullRequest(topic string, pull []string) bool {
	tokens, ok := githubTokens(topic)
	return ok && slices.Equal(tokens[1:3], pull[1:3]) && tokens[4] == pull[4] && slices.Contains([]string{"pr", "pr_workflow", "stream"}, tokens[3])
}

func namesExactly(topic, subject string) bool {
	return strings.TrimSuffix(strings.TrimPrefix(topic, bus.NotificationTopicPrefix), ".>") == strings.TrimPrefix(subject, bus.NotificationTopicPrefix)
}

func pullRequestBase(topic string) (string, bool) {
	tokens, ok := githubTokens(topic)
	if !ok || len(tokens) < 6 || (tokens[3] != "pr" && tokens[3] != "pr_workflow") || !digitsOnly(tokens[4]) ||
		tokens[1] == "" || tokens[2] == "" || strings.ContainsAny(tokens[1]+tokens[2], "*>") {
		return "", false
	}
	return bus.NotificationTopicPrefix + strings.Join([]string{"github", tokens[1], tokens[2], "pr", tokens[4]}, "."), true
}

func withPullRequests(added, already, had []string) ([]string, []string) {
	added, already = slices.Clone(added), slices.Clone(already)
	for _, topic := range slices.Concat(added, already) {
		base, pull := pullRequestBase(topic)
		switch {
		case !pull, slices.Contains(added, base), slices.Contains(already, base):
		case slices.Contains(had, base):
			already = append(already, base)
		default:
			added = append(added, base)
		}
	}
	return added, already
}

func digitsOnly(text string) bool {
	return text != "" && strings.Trim(text, "0123456789") == ""
}

type remembered[V any] struct {
	values map[string]V
	order  []string
}

func (k *remembered[V]) get(key string) (V, bool) {
	value, there := k.values[key]
	return value, there
}

func (k *remembered[V]) put(key string, value V) {
	if k.values == nil {
		k.values = map[string]V{}
	}
	if _, there := k.values[key]; !there {
		k.order = append(k.order, key)
	}
	k.values[key] = value
	if len(k.order) > pullRequestsKept {
		delete(k.values, k.order[0])
		k.order = slices.Delete(k.order, 0, 1)
	}
}
