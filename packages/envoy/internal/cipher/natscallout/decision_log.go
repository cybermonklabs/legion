package natscallout

import (
	"strings"
	"sync"
	"time"

	"github.com/nats-io/jwt/v2"

	"github.com/sjawhar/envoy/internal/cipher/signinlog"
)

const labelNotSent = "not_sent"

const maxLinesLetIn = 1 << 15

const maxLinesRefused = 100

type waitingLines struct {
	mu             sync.Mutex
	lines          []signinlog.Line
	letIn, refused lineRoom
}

type lineRoom struct {
	most, held int
	past       int64
}

func newWaitingLines(letIn, refused int) *waitingLines {
	return &waitingLines{letIn: lineRoom{most: letIn}, refused: lineRoom{most: refused}}
}

func (d *waitingLines) add(line signinlog.Line) {
	d.mu.Lock()
	defer d.mu.Unlock()
	room := &d.refused
	if line.Answer == signinlog.Yes {
		room = &d.letIn
	}
	if room.held == room.most {
		room.past++
		return
	}
	room.held++
	d.lines = append(d.lines, line)
}

func (d *waitingLines) take() (lines []signinlog.Line, letIn, refused int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	lines, letIn, refused = d.lines, d.letIn.past, d.refused.past
	d.lines, d.letIn, d.refused = nil, lineRoom{most: d.letIn.most}, lineRoom{most: d.refused.most}
	return lines, letIn, refused
}

func (a *answerer) reportDecisions() {

}

func (a *answerer) line(req Request, user *jwt.UserClaims, decision Decision, refused *Refusal, received receipt, answered time.Time) signinlog.Line {
	line := signinlog.Line{
		At: received.at.UnixMilli(), Program: a.deps.Program, Release: a.release, Hub: a.deps.Hub,
		Connection: req.UserNkey, Server: req.ServerID, Kind: credentialKind(req),
		Level: a.level, Took: answered.Sub(received.at).Milliseconds(),
	}
	if refused != nil {
		line.Answer, line.Undecided = refused.Label, undecided(refused)
		return line
	}
	line.Answer, line.Unread = signinlog.Yes, unreadOf(decision)
	line.Name, line.User, line.Account, line.Path = user.Name, req.User, user.Audience, string(decision.Path)
	line.Rights = rightsHash(user)
	line.Labels, line.Link, line.List = labelsHash(decision.Labels)
	line.Lasts = int64((longestLeft(req.IssuedAt, req.Received, decision) + time.Second - 1) / time.Second)
	return line
}

func undecided(refused *Refusal) bool {
	return false
}

func unreadOf(decision Decision) string {
	var unread []string
	if decision.EndUnread {
		unread = append(unread, "ends")
	}
	if decision.LabelsUnread != "" {
		unread = append(unread, "labels")
	}
	return strings.Join(unread, " ")
}

func rightsHash(user *jwt.UserClaims) string {
	return ""
}

func labelsHash(labels []string) (hash, link, list string) {
	return "", "", ""
}
