package copies

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Viewer is a session with its rights of this moment and what is known of the private projects.
type Viewer struct {
	Reader  visible.Reader
	Private visible.PrivateList
	// Move is the number of the newest move of the session whose mailbox is read.
	Move uint64
	// MayFollow holds the patterns of what a program may follow, as in calls.Settings. It holds back no mail to the session
	// or to a role, and no notice of the daemon to a controller, since these come without a follow.
	MayFollow []string
	// Listed holds, for a page of mail, the topics of the session's list. A copy of a topic that stands there and that
	// MayFollow does not give waits. It does not go out, since a right that was taken back leaves its topic on the list
	// until a heartbeat with a mail part, and no program has to send that part. It is not passed over either, since
	// another replica can have taken the topic by newer settings than this one has read.
	Listed []string
}

// RemovedForAnother is the disposition of a word that a project is gone, for every reader but the session whose mailbox
// holds it. The word speaks of the rights of that session. For any other it says that mail can be missing since then.
const RemovedForAnother = "removed_for_another"

// Judged is what a page does with one entry. Disposition is the word of mailrules.PageStep or RemovedForAnother, and
// empty where the entry has to wait. Copy is set for the word copy alone, without HandledElsewhere, which only the
// session's record shows. NotGiven says that the entry waits for its topic alone, as Viewer.Listed says.
type Judged struct {
	Disposition string
	Copy        native.SessionMailCopy
	NotGiven    bool
}

// Judge says what a page of v does with e now. A gap entry is no copy: it has no word here. Nothing names the project of a
// Slack channel, so a copy from Slack is one of no project.
//
// An instruction of the daemon that was stored again under another subject is for nobody but the session that its first
// subject names, also where the reader does not know that session.
//
// Direct mail to another session goes out with nothing of its sender but the id (copyrules.SenderByIDAlone).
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

	subject := e.Body.OriginSubject
	first, firstKnown := e.FirstSubject(subject)
	if to := visible.InputSession(first); first != subject && to != "" && to != v.Reader.Session {
		return Judged{Disposition: "daemon"}
	}
	frame, _ := copyrules.ReadStoredFrame(subject, []byte(e.Body.Body))
	copied := visible.CopyOf(frame, first)
	copied.OriginUnknown, copied.TooLarge = !firstKnown, e.Header.Kind == native.SessionMailCopyKindTooLarge
	copied.Projects, copied.ProjectsKnown, copied.TopicClosed = projectsOf(e), true, v.closes(subject)
	copied.Login, copied.SourceProjects = e.Body.ProtectedProjects.Login, e.Body.SourceProjects
	verdict := visible.Judge(v.Reader, v.Private, copied)
	switch verdict.Answer {
	case visible.Whole, visible.Cut:
		if v.waits(subject) {
			return Judged{NotGiven: true}
		}
		text := without(verdict.Data, "github_body")
		if to := visible.Addressee(subject); to != "" && to != v.Reader.Session {
			alone, err := copyrules.SenderByIDAlone(text)
			if err != nil {
				out.Fault = err.Error()
				return Judged{Disposition: "copy", Copy: out}
			}
			text = alone
		}
		out.FirstAt, out.PublicationDigest, out.Publisher = e.Body.FirstAt, e.Body.PublicationDigest, e.Body.Publisher
		out.MentionDedupeKeys, out.OriginSubject, out.OriginProject = v.OwnMentionKeys(e.Body.MentionDedupeKeys), e.Body.OriginSubject, e.Body.OriginProject
		out.Body = string(text)
		return Judged{Disposition: "copy", Copy: out}
	case visible.Withheld:
		return Judged{Disposition: "hidden"}
	case visible.AnotherSession:
		return Judged{Disposition: "daemon"}
	}
	return Judged{}
}

// OwnMentionKeys is what the reader gets of the mention keys of a message: its own one and those of the sessions that it
// replaced. Every other one names a session that is no business of the reader.
func (v Viewer) OwnMentionKeys(keys map[string]string) map[string]string {
	if len(keys) == 0 {
		return keys
	}
	reader := frameprojects.Reader{Session: v.Reader.Session, Replaced: v.Reader.Replaced}
	out := maps.Clone(keys)
	maps.DeleteFunc(out, func(session, _ string) bool { return !reader.Is(session) })
	return out
}

func (v Viewer) closes(subject string) bool { return !v.gives(subject) && !v.lists(subject) }

func (v Viewer) waits(subject string) bool { return !v.gives(subject) && v.lists(subject) }

func (v Viewer) lists(subject string) bool {
	return topics.Cover(v.Listed, contracts.PublicForm(subject))
}

func (v Viewer) gives(subject string) bool {
	subject = contracts.PublicForm(subject)
	_, controller := bus.ControllerNoticeRole(subject)
	return controller || v.Reader.IsAddressedBy(subject) || topics.Cover(v.MayFollow, subject)
}

func projectsOf(e Entry) []string {
	if e.Header.Kind != native.SessionMailCopyKindTooLarge || e.Body.OriginProject == "" {
		return e.Body.ProtectedProjects.Projects
	}
	return append(slices.Clone(e.Body.ProtectedProjects.Projects), e.Body.OriginProject)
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
