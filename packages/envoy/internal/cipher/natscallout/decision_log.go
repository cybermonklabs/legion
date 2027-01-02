package natscallout

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/jwt/v2"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/signinlog"
	"github.com/sjawhar/envoy/internal/oidc"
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
	lines, letIn, refused := a.decisions.take()
	for _, line := range lines {
		a.logAt(slog.LevelInfo, signinlog.Message, signinlog.Member, line)
	}
	if letIn+refused > 0 {
		a.logAt(slog.LevelWarn, "natscallout: sign-ins without a line", "program", a.deps.Program, "let_in", letIn, "refused", refused)
	}
}

func (a *answerer) line(req Request, user *jwt.UserClaims, decision Decision, refused *Refusal, received receipt, answered time.Time) signinlog.Line {
	person, memberKind := req.attribution.PersonAndKind()
	line := signinlog.Line{
		At: received.at.UnixMilli(), Program: a.deps.Program, Release: a.release, Hub: a.deps.Hub,
		Connection: req.UserNkey, Server: req.ServerID, Kind: credentialKind(req),
		Person: answer.LogPersonID(person), MemberKind: memberKind,
		Level: a.level, Took: answered.Sub(received.at).Milliseconds(),
	}
	if refused != nil {
		line.Answer, line.Reason, line.Undecided = refused.Label, refused.Label, undecided(refused)
		return line
	}
	line.Answer, line.Reason, line.Unread = signinlog.Yes, signinlog.Yes, unreadOf(decision)
	line.Name, line.User, line.Account, line.Path = answer.MaskLogText(user.Name), req.User, user.Audience, string(decision.Path)
	if keyed, _ := a.deps.labelsWhereRead(record{"rights", rightsHash(user)}); len(keyed) == 1 {
		line.Rights = keyed[0]
	}
	line.Labels, line.Link, line.List = labelsHash(decision.Labels)
	line.Lasts = int64((longestLeft(req.IssuedAt, req.Received, decision) + time.Second - 1) / time.Second)
	return line
}

func undecided(refused *Refusal) bool {
	switch refused.Label {
	case labelBrokerUnreachable, labelHoldUncheckable, labelHoldUnknown, labelLoginDatabase, labelPathTryAgain,
		labelBudget, labelWaitingBound, labelServiceFailed, labelDeadlinePassed, labelNotSent:
		return true
	case labelServiceToken:
		return errors.Is(refused.Cause, oidc.ErrIssuerUnavailable)
	case labelOperatorNotHeld:
		return refused.Cause != nil
	}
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
	if decision.HoldUnread {
		unread = append(unread, "hold")
	}
	return strings.Join(unread, " ")
}

func rightsHash(user *jwt.UserClaims) string {
	rights := *user
	rights.UserPermissionLimits = user.UserPermissionLimits.Clone()
	rights.Audience, rights.Subject, rights.PublicKey, rights.Name, rights.Tags = "", "", "", "", nil
	rights.Expires, rights.NotBefore, rights.IssuedAt = 0, 0, 0
	rights.ID, rights.Issuer, rights.Type, rights.Version = "", "", "", 0
	for _, list := range [][]string{rights.Pub.Allow, rights.Pub.Deny, rights.Sub.Allow, rights.Sub.Deny, rights.Src, rights.AllowedConnectionTypes} {
		slices.Sort(list)
	}
	slices.SortFunc(rights.Times, func(a, b jwt.TimeRange) int {
		return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(a.End, b.End))
	})
	return hashOf(rights)
}

func labelsHash(labels []string) (hash, link, list string) {
	var rest []string
	for _, label := range labels {
		switch {
		case strings.HasPrefix(label, "envoy-path:"):
			link = label
		case strings.HasPrefix(label, "envoy-list:"):
			list = label
		default:
			rest = append(rest, label)
		}
	}
	if rest == nil {
		return "", link, list
	}
	slices.Sort(rest)
	return hashOf(rest), link, list
}

func hashOf(value any) string {
	encoded, _ := json.Marshal(value)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])[:32]
}
