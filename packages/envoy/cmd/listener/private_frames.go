package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/visible"
)

const withheldPrivateProject = "private_project_not_named"

const withheldFrameUnread = "frame_unread"

const mailProjectCheckLifetime = 9 * time.Minute

const privateSwitchSettles = 10 * time.Second

func newPrivateWithheldCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_private_frames_withheld_total",
		"Frames the listener acknowledged undelivered to a session, by reason: private_project_not_named, a frame of a private project the token the session registered with does not name, or an event whose list of protecting projects asks for a project of the session's login, public ones too, of which that token names none; project_not_held, a frame under a private subject that is no record's subject; ambiguous_key, prototype_key, frame_unread and dispatch_project_unread, a frame the listener cannot place in a project while a private project is one that token does not name, and at any time a frame under a private subject that is no valid record of its project, and, as frame_unread, an event whose list of protecting projects cannot be read; another_session_form, a copy on a per-session form that names another session or none; session_list, a session's list of topics and rights, the session's own included; forged_topic, a frame whose topic or role mark names what the subject it is stored on does not, or cannot be read, or whose envelope holds a doubled field; dispatch_project_unread too, a role.undelivered of an event whose projects it does not say or that token does not name")
}

func (m *sessionRelays) privateCheckedWithholds(sessionID, origin string, frame copyrules.StoredFrame) frameVerdict {
	return m.private.frameVerdict(sessionID, origin, frame, func() (mailAccess, visible.PrivateList) { return m.privateScope(sessionID) })
}

func (p *privateProjects) frameVerdict(sessionID, origin string, frame copyrules.StoredFrame, access func() (mailAccess, visible.PrivateList)) frameVerdict {
	if refusal := frame.Refusal(); refusal != "" {
		return frameDrops(refusal)
	}
	if p == nil && !visible.HasPrivateName(frame.Subject(), origin) && frame.Text().Login == "" {
		return framePasses()
	}
	held, private := access()
	verdict := privateFrameVerdict(held, private, checkedCopyScope(sessionID, origin, frame))
	verdict.unnamedRole = verdict.reason == withheldPrivateProject && unnamedPrivateRole(held, private, frame.Role())
	return verdict
}

func (p *privateProjects) mailAccessOf(entry session.SessionEntry) (mailAccess, visible.PrivateList) {
	return p.against(p.unsettled(entry))
}

func (t sendTarget) mailAccess(p *privateProjects) (mailAccess, visible.PrivateList) {
	held := p.unsettled(t.entry)
	if t.away.last != nil {
		held.checkedAt = t.away.last.at
	}
	return p.against(held)
}

func (p *privateProjects) unsettled(entry session.SessionEntry) mailAccess {
	now := time.Now
	if p != nil {
		now = p.now
	}
	return mailScope(entry, now())
}

func frameToStore(sessionID, subject string, item contracts.Envelope) (copyrules.StoredFrame, error) {
	data, err := json.Marshal(item)
	if err != nil {
		return copyrules.StoredFrame{}, fmt.Errorf("encode the message to %s: %w", sessionID, err)
	}
	frame, _ := copyrules.ReadStoredFrame(subject, data)
	return frame, nil
}

func (p *privateProjects) withholdsPost(target sendTarget, subject string, item contracts.Envelope) (bool, error) {
	if !target.namesProjects() || target.mayHaveAnotherReader() || item.Source != "dispatch" || item.Role != "" {
		return false, nil
	}
	frame, err := frameToStore(target.sessionID, subject, item)
	if err != nil {
		return false, err
	}
	verdict := p.frameVerdict(target.sessionID, subject, frame, func() (mailAccess, visible.PrivateList) { return target.mailAccess(p) })
	return verdict.reason == withheldPrivateProject, nil
}

func (d *listenerDeps) refusesPost(ctx context.Context, target sendTarget, subject string, item contracts.Envelope) (bool, error) {
	withheld, err := d.privateProjects.withholdsPost(target, subject, item)
	if !withheld || !target.hasEntry {
		return withheld, err
	}
	ctx, cancel := clock.WithShownTimeout(d.clk(), ctx, sendRequestBound(sendSessionReadTimeout))
	defer cancel()
	if target.entry, err = d.sessions.RefreshFromLeader(ctx, target.sessionID); err != nil {
		return false, nil
	}
	return d.privateProjects.withholdsPost(target, subject, item)
}

func unnamedPrivateRole(held mailAccess, private visible.PrivateList, role string) bool {
	project, _ := contracts.ParseRoleClaimKey(role)
	return held.known && slices.Contains(private.Projects, project) && !slices.Contains(held.receives, project)
}

func privateFrameVerdict(held mailAccess, private visible.PrivateList, scope copyScope) frameVerdict {
	verdict := visible.Judge(privateReader(scope.reader, held), private, scope.copied)
	if verdict.Answer == visible.Cut {
		projected := json.RawMessage(verdict.Data)
		return frameVerdict{action: framePass, projected: &projected}
	}
	return privateAnswerVerdict(verdict.Answer, verdict.Err)
}

func privateReader(sessionID string, held mailAccess) visible.Reader {
	return visible.Reader{
		Session: sessionID, Projects: held.receives, RightsKnown: held.known, Member: visible.FullMember, ScopeOpensMail: true,
		TokenProjects: held.named, CheckTooOld: held.stale, NoToken: held.noToken, AwaitingCheck: held.awaiting,
	}
}

func privateAnswerVerdict(answer visible.Answer, err error) frameVerdict {
	switch {
	case answer == visible.Whole, answer == visible.Cut:
		return framePasses()
	case err != nil:
		return frameUnread(err)
	case answer == visible.NotNow:
		return frameGivesBack()
	}
	return frameDrops(withheldPrivateProject)
}

func (p *privateProjects) handOffVerdict(scope copyScope) frameVerdict {
	private := visible.PrivateList{State: visible.ListUnread}
	if p != nil {
		private = p.visibilityList()
	}
	return privateAnswerVerdict(visible.JudgeHandOff(scope.reader, private, scope.copied))
}

func (m *sessionRelays) privateScope(sessionID string) (mailAccess, visible.PrivateList) {
	if m.sessions == nil {
		return m.private.against(mailAccess{})
	}
	entry, err := m.sessions.Get(sessionID)
	if err != nil {
		return m.private.against(mailAccess{})
	}
	return m.private.mailAccessOf(entry)
}

func mailScope(entry session.SessionEntry, now time.Time) mailAccess {
	if !entry.BrokerToken {
		return mailAccess{known: entry.CredentialRecorded(), noToken: true}
	}
	if entry.ProjectsCheckedAt <= 0 || now.Sub(time.UnixMilli(entry.ProjectsCheckedAt)) >= mailProjectCheckLifetime {
		return mailAccess{named: entry.Projects, stale: true}
	}
	held := entryScope(entry).mail()
	held.checkedAt = time.UnixMilli(entry.ProjectsCheckedAt)
	return held
}

func (p *privateProjects) against(held mailAccess) (mailAccess, visible.PrivateList) {
	private, switched, behind := p.listing()
	return held.settledBy(switched, behind), private
}

func (m mailAccess) settledBy(switched map[string]time.Time, behind bool) mailAccess {
	settled := make([]string, 0, len(m.receives))
	for _, project := range m.receives {
		if at, private := switched[project]; behind || private && m.checkedAt.Before(at.Add(privateSwitchSettles)) {
			m.awaiting = append(m.awaiting, project)
		} else {
			settled = append(settled, project)
		}
	}
	m.receives = settled
	return m
}
