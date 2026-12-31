package copies

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Viewer is a session with its rights of this moment and what is known of the private projects.
type Viewer struct {
	Reader  visible.Reader
	Private visible.PrivateList
	// Channels are the Slack channels of each private project. A project whose channels are not known stands in it with nil.
	// Nothing names the channels of a public project.
	Channels map[string][]string
	// Move is the number of the newest move of the session whose mailbox is read.
	Move uint64
	// MayFollow holds the patterns of what a program may follow, as in calls.Settings. It holds back no mail to the
	// session or to a role, and no notice of the daemon to a controller, since these come without a follow.
	MayFollow []string
}

// RemovedForAnother is the disposition of a word that a project is gone, for every reader but the session whose mailbox
// holds it. The word speaks of the rights of that session. For any other it says that mail can be missing since then.
const RemovedForAnother = "removed_for_another"

// Judged is what a page does with one entry. Disposition is the word of mailrules.PageStep or RemovedForAnother, and
// empty where the entry has to wait. Copy is set for the word copy alone, without HandledElsewhere, which only the
// session's record shows.
type Judged struct {
	Disposition string
	Copy        native.SessionMailCopy
}

// Judge says what a page of v does with e now. A gap entry is no copy: it has no word here.
func Judge(v Viewer, e Entry) Judged {
	out := native.SessionMailCopy{
		Session: e.Session, Seq: e.Seq, Before: e.Header.MailboxBefore, LogID: e.Header.LogID, LogSeq: e.Header.LogSeq,
		ListSeq: e.Header.ListSeq, MessageID: e.Header.MessageID, Kind: e.Header.Kind,
	}
	switch {
	case e.Gap != nil:
		return Judged{}
	case e.Header.Change < v.Move:
		return Judged{Disposition: "before_move"}
	case e.Fault != nil:
		out.Fault = e.Fault.Error()
		return Judged{Disposition: "copy", Copy: out}
	case e.Removed != nil && e.Session != v.Reader.Session:
		return Judged{Disposition: RemovedForAnother}
	case e.Removed != nil:
		out.FirstAt, out.OriginProject = e.Removed.FirstAt, e.Removed.OriginProject
		return Judged{Disposition: "copy", Copy: out}
	}

	projects, known := projectsOf(v, e)
	subject := e.Body.OriginSubject
	first, firstKnown := e.FirstSubject(subject)
	verdict := visible.Judge(v.Reader, v.Private, visible.Copy{
		Subject: subject, Origin: first, OriginUnknown: !firstKnown, Text: frameprojects.Read([]byte(e.Body.Body)),
		Projects: projects, ProjectsKnown: known, TopicClosed: v.closes(subject),
	})
	switch verdict.Answer {
	case visible.Whole, visible.Cut:
		out.FirstAt, out.PublicationDigest, out.Publisher = e.Body.FirstAt, e.Body.PublicationDigest, e.Body.Publisher
		out.MentionDedupeKeys, out.OriginSubject, out.OriginProject = v.mentions(e.Body.MentionDedupeKeys), e.Body.OriginSubject, e.Body.OriginProject
		out.Body = string(without(verdict.Data, "github_body"))
		return Judged{Disposition: "copy", Copy: out}
	case visible.Withheld:
		return Judged{Disposition: "hidden"}
	case visible.AnotherSession:
		return Judged{Disposition: "daemon"}
	}
	return Judged{}
}

func (v Viewer) mentions(keys map[string]string) map[string]string {
	if len(keys) == 0 {
		return keys
	}
	out := map[string]string{}
	for session, key := range keys {
		if session == v.Reader.Session || slices.Contains(v.Reader.Replaced, session) {
			out[session] = key
		}
	}
	return out
}

func (v Viewer) closes(subject string) bool {
	to := visible.Addressee(subject)
	if to != "" && (to == v.Reader.Session || slices.Contains(v.Reader.Addressed, to)) {
		return false
	}
	if _, controller := bus.ControllerNoticeRole(subject); controller || strings.HasPrefix(subject, contracts.RoleTopicPrefix) {
		return false
	}
	return !slices.ContainsFunc(v.MayFollow, func(pattern string) bool { return contracts.FilterCovers(pattern, subject) })
}

func projectsOf(v Viewer, e Entry) (projects []string, known bool) {
	if e.Header.Kind == native.SessionMailCopyKindTooLarge && e.Body.OriginProject != "" {
		projects = append(projects, e.Body.OriginProject)
	}
	first, _ := e.FirstSubject(e.Body.OriginSubject)
	event, slack := strings.CutPrefix(first, "notifications.slack.")
	if !slack {
		return projects, true
	}
	if v.Private.State != visible.ListWhole {
		return projects, false
	}
	_, event, _ = strings.Cut(event, ".")
	channel, _, _ := strings.Cut(event, ".")
	known = true
	for _, project := range v.Private.Projects {
		channels := v.Channels[project]
		known = known && channels != nil
		if slices.Contains(channels, channel) {
			projects = append(projects, project)
		}
	}
	return projects, known
}

func without(text []byte, field string) []byte {
	fields := json.NewDecoder(bytes.NewReader(text))
	if open, err := fields.Token(); err != nil || open != json.Delim('{') {
		return text
	}
	var kept []byte
	from, start, follows := 0, int(fields.InputOffset()), false
	for fields.More() {
		name, err := fields.Token()
		var value json.RawMessage
		if err != nil || fields.Decode(&value) != nil {
			return text
		}
		end := int(fields.InputOffset())
		if name != field {
			start, follows = end, true
			continue
		}
		if !follows && fields.More() {
			end += bytes.IndexByte(text[end:], ',') + 1
		}
		kept = append(kept, text[from:start]...)
		from, start = end, end
	}
	if from == 0 {
		return text
	}
	return append(kept, text[from:]...)
}
