package copyrules

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/frameprojects"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
)

// StoredFrame carries the stored subject and bytes admitted by ReadStoredFrame.
// Its fields are private so a reader cannot substitute unchecked bytes or a role.
type StoredFrame struct {
	checked bool
	subject string
	data    []byte
	frame   roleframe.Frame
	err     error
	role    string
	lane    string
	marked  bool
}

// ReadStoredFrame is the admission boundary for every listener read of a stored frame.
// Unreadable topic or role fields and doubled envelope fields (roleframe.SingleEnvelopeFields) on
// compared subjects are forged_topic refusals. Service forms retain their decoding result for the
// reader's existing error policy. A reader that needs the envelope of an admitted frame decodes it
// by the exact keys that this read (roleframe.DecodeEnvelope).
func ReadStoredFrame(subject string, data []byte) (StoredFrame, string) {
	frame, err := roleframe.Read(data)
	compared := publishedBySender(subject) || strings.HasPrefix(subject, contracts.RoleTopicPrefix)
	if compared {
		if err != nil {
			return StoredFrame{}, ForgedTopic
		}
		if _, markErr := roleframe.FieldText("role", frame.Mark); markErr != nil {
			return StoredFrame{}, ForgedTopic
		}
		if _, topicErr := roleframe.FieldText("topic", frame.Topic); topicErr != nil {
			return StoredFrame{}, ForgedTopic
		}
		if roleframe.SingleEnvelopeFields(data) != nil {
			return StoredFrame{}, ForgedTopic
		}
	}
	name, marked, refusal := StoredRole(subject, frame.TopicText, frame.MarkText)
	if refusal != "" {
		return StoredFrame{}, refusal
	}
	role := ""
	if name != "" {
		claim, _ := contracts.RoleClaimOf(name)
		role = claim.Key
	}
	return StoredFrame{checked: true, subject: subject, data: data, frame: frame, err: err, role: role, lane: name, marked: marked}, ""
}

// Refusal prevents an empty value from standing in for a frame the door admitted.
func (f StoredFrame) Refusal() string {
	if !f.checked {
		return ForgedTopic
	}
	return ""
}

// Subject is the subject the admitted bytes were stored on.
func (f StoredFrame) Subject() string { return f.subject }

// Data borrows the admitted bytes.
func (f StoredFrame) Data() []byte { return f.data }

// Role is the canonical stored role, separate from the envelope's role interpretation.
func (f StoredFrame) Role() string { return f.role }

// Marked reports whether a service copy takes its role from the envelope's mark.
func (f StoredFrame) Marked() bool { return f.marked }

// WithoutRole returns the admitted frame with no role, for a reader that takes none from the
// envelope's topic or mark on this subject.
func (f StoredFrame) WithoutRole() StoredFrame {
	f.role, f.lane, f.marked = "", "", false
	return f
}

// RoleFrame returns the admitted frame's raw fields and their decoding result.
func (f StoredFrame) RoleFrame() (roleframe.Frame, error) { return f.frame, f.err }

// Lane is the role spelling selected from the stored subject or a service envelope.
func (f StoredFrame) Lane() string { return f.lane }

// Envelope extracts the readable fields from the admitted frame.
func (f StoredFrame) Envelope() contracts.Envelope { return f.frame.Envelope() }

// Text reads what the admitted frame says of projects, from the frame that the door read.
func (f StoredFrame) Text() frameprojects.Text {
	return frameprojects.ReadFrame(f.data, f.frame, f.err)
}
