package mailrules

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// TopicFacts supplies rights and project-family facts known by the caller.
// OwnSubagent says that the topic is the name of a subagent of Session. That name holds the session's id in another form,
// so only the caller can read it there.
type TopicFacts struct {
	Session                string
	OwnSubagent            bool
	Allowed                []string
	Member                 string
	ProjectAccess          string
	NoProjectTopic         bool
	SlackInSessionProject  bool
	ReachesNoProject       bool
	ReachesPrivateProjects bool
}

// TopicVerdict omits own names without treating their direct mail as a follow.
// Later is only for what could not be read: a text that is no topic gets a Reason, and the caller names a verdict for each topic.
type TopicVerdict struct {
	Topic     string
	Reason    string
	Instead   string
	Later     bool
	Omit      bool
	LeavesOut []string
}

// JudgeTopic judges topics, never the visibility of a stored copy.
func JudgeTopic(topic string, f TopicFacts) TopicVerdict {
	out := TopicVerdict{Topic: topic}
	if !validTopic(topic) || !strings.HasPrefix(topic, "notifications.") {
		out.Reason = "not_a_topic"
		return out
	}
	parts := strings.Split(topic, ".")
	if subset(topic, "notifications.agent.>") {
		own := parts[len(parts)-1] == f.Session || f.OwnSubagent
		if own && len(parts) == 3 && !strings.ContainsAny(topic, "*>") {
			out.Omit = true
		} else {
			out.Reason = "name_of_another_session"
		}
		return out
	}
	mergeState := subset(topic, native.GithubMergeStatePrefix+">")
	private := subset(topic, "notifications.role.>") || subset(topic, "notifications.legion.>") || subset(topic, "notifications.envoy.>") || subset(topic, native.DispatchAgentPrefix+">")
	ownNotice := strings.HasPrefix(topic, native.NoticePrefix) && len(parts) == 5 && parts[4] == f.Session && !strings.ContainsAny(topic, "*>")
	if ownNotice {
		out.Omit = true
		return out
	}
	if private {
		out.Reason = "private_lane"
		return out
	}
	if subset(topic, "notifications.ci.>") {
		out.Reason = "raw_ci"
		out.Instead = "notifications.github.<owner>.<repo>.ci.>"
		return out
	}
	slack := subset(topic, "notifications.slack.>")
	if f.Member != "full" && (subset(topic, "notifications.github.>") || (slack && !f.SlackInSessionProject) || (!slack && f.NoProjectTopic)) {
		out.Reason = "limited_member"
		return out
	}
	if !mergeState && len(parts) >= 5 && parts[1] == "github" && parts[4] == "ci" {
		out.Reason = "ci_not_yet"
		return out
	}
	allowed := false
	for _, grant := range f.Allowed {
		if validTopic(grant) && subset(topic, grant) {
			allowed = true
			break
		}
	}
	if !allowed {
		out.Reason = "no_right"
		return out
	}
	if f.ProjectAccess == "closed" {
		out.Reason = "private_project"
		return out
	}
	if f.ProjectAccess != "open" {
		out.Later = true
		return out
	}
	if f.ReachesPrivateProjects {
		out.LeavesOut = append(out.LeavesOut, "private_projects")
	}
	if f.Member != "full" && overlap(topic, "notifications.github.>") {
		out.LeavesOut = append(out.LeavesOut, "github_events")
	}
	if f.Member != "full" && f.ReachesNoProject {
		out.LeavesOut = append(out.LeavesOut, "no_project")
	}
	if overlap(topic, "notifications.github.*.*.ci.>") {
		out.LeavesOut = append(out.LeavesOut, "ci_events")
	}
	if overlap(topic, "notifications.agent.*") || overlap(topic, "notifications.role.>") || overlap(topic, "notifications.envoy.>") || overlap(topic, native.DispatchAgentPrefix+">") {
		out.LeavesOut = append(out.LeavesOut, "direct_mail")
	}
	return out
}

func validTopic(topic string) bool {
	if topic == "" || len(topic) > native.SubjectMaxBytes {
		return false
	}
	parts := strings.Split(topic, ".")
	for i, part := range parts {
		if part == ">" {
			if i != len(parts)-1 {
				return false
			}
			continue
		}
		if part != "*" && !native.ValidSubjectToken(part) {
			return false
		}
	}
	return true
}

func subset(topic, grant string) bool {
	a, b := strings.Split(topic, "."), strings.Split(grant, ".")
	for i, part := range a {
		if i >= len(b) {
			return false
		}
		if b[i] == ">" {
			return true
		}
		if part == ">" {
			return false
		}
		if b[i] != "*" && b[i] != part {
			return false
		}
	}
	return len(a) == len(b)
}

func overlap(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(x), len(y)) {
		if x[i] == ">" || y[i] == ">" {
			return true
		}
		if x[i] != "*" && y[i] != "*" && x[i] != y[i] {
			return false
		}
	}
	return len(x) == len(y)
}
