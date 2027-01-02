package beside

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

const (
	followsGone      = "This session follows no topic any more. Its list was lost. Follow again what you need."
	handledElsewhere = "Another session has handled this message already. It is here for you to read."
	mayBeARepeat     = "This may be a repeat: you or another session may have handled this message already."
	givenAgain       = "An operator gives this message again. You may have handled it before."
	listChanged      = "Another program of this session changed its topics, or Envoy lost a change."
	lookUp           = "Look up in Dispatch what you were waiting for."
	noAnswer         = "Envoy has not answered this change of topics yet. It is sent again by itself"

	reasonElsewhere = "changed_elsewhere"
	reasonMove      = "move"
)

var refusedBecause = map[string]string{
	"not_a_topic":             "it is not written as a topic",
	"private_lane":            "it belongs to another session, to a role or to Envoy itself",
	"name_of_another_session": "it is the direct name of another session or of its subagent",
	"private_project":         "it names a private project that this session may not see",
	"limited_member":          "this session works for a member who sees only the projects that name them",
	"raw_ci":                  "it is the raw lane of the CI",
	"ci_not_yet":              "Envoy's new path does not bring CI events yet",
	"no_right":                "this session may not follow it",
	"list_full":               "this session's list of topics is full",
	"list_too_large":          "it does not fit into this session's list of topics",
	"not_taken_over":          "it was followed before, and Envoy did not take it over. Follow it again if you need it",
}

var notBrought = map[string]string{
	"private_projects": "messages of private projects that this session may not see",
	"github_events":    "GitHub's events",
	"no_project":       "messages outside this session's projects (another public project, teams, meetings, a Slack channel)",
	"ci_events":        "the CI events of a repository",
	"direct_mail":      "messages addressed to one session, to a role or to Envoy itself",
	"not_stored": "any message, because Envoy stores none under a name that it matches. Agents publish under " +
		"notifications.team.<name>, which a session gets only if it works for a full member",
}

var withoutText = map[nativeclient.CIEventReason]string{
	nativeclient.CIEventEnded:       "its text is no longer stored",
	nativeclient.CIEventTooLarge:    "its text is too large",
	nativeclient.CIEventUnavailable: "its text cannot be read now",
}

func worded[K ~string](words map[K]string, word K) string { return firstOf(words[word], string(word)) }

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func stampOf(millis uint64) string { return stamp(time.UnixMilli(int64(millis))) }

func sinceWords(since string, orEarlier bool, whose string) string {
	if orEarlier {
		return "since " + since + " or earlier may be missing."
	}
	return "since " + since + " may be missing. Some that reached " + whose + " mailbox late can be from up to 72 hours before that."
}

func oldPathWords(session string) string {
	return "Session " + session + ", which this one replaced, is on Envoy's old path. Its unread direct messages stayed with it. Open it within three days to get them."
}

func wentToWords(session, other string) string {
	to := "another session"
	if other != "" {
		to = "session " + other
	}
	return "Messages to session " + session + ", which this one replaced, go to " + to + " now."
}

func gapWords(gap nativeclient.SessionGap, session string, topics []string) string {
	g := gap.Gap
	inherited := g.Session != "" && g.Session != session
	switch {
	case g.Kind == native.SessionMailGapKindWentBack:
		return oldPathWords(g.Session)
	case g.Kind == native.SessionMailGapKindWentTo && inherited:
		return wentToWords(g.Session, g.To)
	case g.Kind == native.SessionMailGapKindWentTo:
		return "Another session (" + g.To + ") took the place of this one at " + stampOf(g.Since) +
			". Direct messages since then went there. Messages of this session's topics from that time were not kept."
	case inherited:
		return "Messages to session " + g.Session + ", which this one replaced, " + sinceWords(stampOf(g.Since), g.OpenStart, "its")
	case gap.FollowsSlept && len(topics) > 0:
		return "Messages of some topics " + sinceWords(stampOf(g.Since), g.OpenStart, "your") +
			" This session follows them again from now on: " + strings.Join(topics, ", ") + "."
	}
	return "Messages to this session " + sinceWords(stampOf(g.Since), g.OpenStart, "your") + " " + lookUp
}

func roleGapWords(role string, before time.Time) string {
	return "Messages to role " + role + " from before " + stamp(before) + " may be missing. " + lookUp
}

func unreadableWords(message string, isNewer bool, format float64) string {
	text := "This program cannot read message " + message
	if format != 0 {
		text += fmt.Sprintf(": it has format %v", format)
	}
	text += ". Its sender was told."
	if isNewer {
		text += " Update this program."
	}
	return text
}

func ciEventWords(event nativeclient.CIEvent) string {
	which := event.Kind + " " + event.Action
	if event.Context != "" {
		which += " " + event.Context
	} else if event.ObjectID != 0 {
		which += fmt.Sprint(" ", event.ObjectID)
	}
	if event.Attempt != 0 {
		which += fmt.Sprint(", attempt ", event.Attempt)
	}
	return "CI event " + which + " in " + event.Repository + " at commit " + event.HeadSHA + ": " + worded(withoutText, event.Reason) + ". Look it up on GitHub."
}

func refusedReason(reason, instead string) string {
	text := worded(refusedBecause, reason)
	if instead != "" {
		text += ". Follow " + instead + " instead"
	}
	return text
}

func goneWords(topic, reason string) string {
	if reason == reasonElsewhere {
		return "This session no longer follows " + topic + ". " + listChanged + " Messages of this topic may be missing. Follow it again if you need it."
	}
	return "This session does not follow " + topic + ": " + reason + "."
}

func takenOnWords(added []nativeclient.TopicNotice) []string {
	var words, moved []string
	for _, one := range added {
		if one.Reason == reasonMove {
			moved = append(moved, one.Topic)
			continue
		}
		words = append(words, "This session follows "+one.Topic+". "+listChanged+" Unfollow it if you do not need it.")
	}
	if len(moved) > 0 {
		words = append(words, "This session follows these topics too, from Envoy's old path: "+strings.Join(moved, ", ")+".")
	}
	return words
}

func leavesOutWords(topic string, what []string) string {
	named := make([]string, len(what))
	for i, kind := range what {
		named[i] = worded(notBrought, kind)
	}
	return topic + " is followed. It does not bring " + strings.Join(named, ", or ") + "."
}

func missingWords(m nativeclient.MissingMail) string {
	switch {
	case m.Since.IsZero():
		return "Messages of the last three days may be missing, if this session could not see a project for a time."
	case m.Until.IsZero() && m.Project != "":
		return "This session can no longer see project " + m.Project + ". Messages of it that were waiting do not show."
	}
	stretch := "from " + stamp(m.Since)
	if m.Until.After(m.Since) {
		stretch += " to " + stamp(m.Until)
	}
	rest := stretch + " may be missing, and any that this session had not read at " + stamp(m.Since) + "."
	if m.Project == "" {
		return "For a time, this session could not see everything that it may see. Messages " + rest
	}
	return "This session can see project " + m.Project + " again. Messages of it " + rest
}

func (a asked) replacedWords(r nativeclient.ReplacedSession) string {
	switch r.Answer {
	case nativeclient.ReplacedHeld:
		return wentToWords(r.Session, r.By)
	case nativeclient.ReplacedUnknown:
		if since := a.Mail[r.Session].ListConfirmedAt; !since.IsZero() {
			return "Messages to session " + r.Session + ", which this one replaced, " + sinceWords(stamp(since), true, "its")
		}
		if slices.Contains(a.Conversations, r.Session) {
			return "Messages to session " + r.Session + ", which this one replaced, may be missing."
		}
	}
	return ""
}

func leftOutWords(l nativeclient.LeftOutSessions) string {
	return fmt.Sprintf("This session follows on more than 1,000 others. Messages to the oldest %d do not come here. The newest of those was replaced at %s.", l.Count, stampOf(l.Since))
}
