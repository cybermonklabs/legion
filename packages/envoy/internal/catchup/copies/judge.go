package copies

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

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
	Channels map[string][]string
	// Move is the number of the session's newest move.
	Move uint64
	// MayFollow holds the patterns of what a program may follow, as in calls.Settings.
	MayFollow []string
}

// Judged is what a page does with one entry. Disposition is the word of mailrules.PageStep, and empty where the entry
// has to wait. Copy is set for the word copy alone, without HandledElsewhere, which only the session's record shows.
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
	case e.Removed != nil:
		out.FirstAt, out.OriginProject = published(e.Removed.FirstAt, e.Header), e.Removed.OriginProject
		return Judged{Disposition: "copy", Copy: out}
	}

	projects, known := projectsOf(v, e)
	subject := addressOf(e.Body.OriginSubject)
	verdict := visible.Judge(v.Reader, v.Private, visible.Copy{
		Subject: subject, Origin: subject, Text: frameprojects.Read([]byte(e.Body.Body)),
		Projects: projects, ProjectsKnown: known, TopicClosed: v.closes(subject),
	})
	switch verdict.Answer {
	case visible.Whole, visible.Cut:
		out.FirstAt, out.PublicationDigest, out.Publisher = published(e.Body.FirstAt, e.Header), e.Body.PublicationDigest, e.Body.Publisher
		out.MentionDedupeKeys, out.OriginSubject, out.OriginProject = e.Body.MentionDedupeKeys, e.Body.OriginSubject, e.Body.OriginProject
		out.Body = string(without(verdict.Data, "github_body"))
		return Judged{Disposition: "copy", Copy: out}
	case visible.Withheld:
		return Judged{Disposition: "hidden"}
	case visible.AnotherSession:
		return Judged{Disposition: "daemon"}
	}
	return Judged{}
}

// published takes the log's time for a body that states 0: a stored body may, and a page with such a copy cannot be read.
func published(stated uint64, header native.CopyHeader) uint64 {
	return cmp.Or(stated, uint64(header.LogTime/int64(time.Millisecond)))
}

// addressOf names the session in place of its subagent. That mail is the session's own, and visible tells it by the
// session's name alone.
func addressOf(subject string) string {
	if session, ok := contracts.TaskSubagentTopicOwner(subject); ok {
		return contracts.LegacyAgentSubject(session)
	}
	return subject
}

// closes reports whether the deployment does not let a program follow subject. Mail to the session or to a role comes
// without a follow, and so do the daemon's notices to a controller.
func (v Viewer) closes(subject string) bool {
	if to := visible.SessionOf(subject); to != "" && (to == v.Reader.Session || slices.Contains(v.Reader.Replaced, to)) {
		return false
	}
	if _, controller := bus.ControllerNoticeRole(subject); controller || strings.HasPrefix(subject, contracts.RoleTopicPrefix) {
		return false
	}
	return !slices.ContainsFunc(v.MayFollow, func(pattern string) bool { return contracts.FilterCovers(pattern, subject) })
}

// projectsOf looks for private projects alone, since nothing names the channels of a public one.
func projectsOf(v Viewer, e Entry) (projects []string, known bool) {
	if e.Header.Kind == native.CopyKindTooLarge && e.Body.OriginProject != "" {
		projects = append(projects, e.Body.OriginProject)
	}
	event, slack := strings.CutPrefix(e.Body.OriginSubject, "notifications.slack.")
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

// without writes nothing again: a host gets the stored text byte for byte.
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
