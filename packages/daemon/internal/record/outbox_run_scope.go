package record

import "github.com/sjawhar/legion/daemon/internal/claim"

func (r OutboxRow) RunScoped() bool { return r.runScoped }

func (r *OutboxRow) BindRunEpoch(epoch int64) { r.runEpoch = epoch }

func (r *OutboxRow) scopeRun(payload OutboxPayload) {
	r.runScoped = true
	switch p := payload.(type) {
	case SuperviseRequest:
		r.runScoped = p.Op == "start"
		r.runGeneration = p.Generation
		r.runClaim = r.recipient(p.Claim, p.Role)
		r.retroStart = p.RetroRun != 0 || p.RetroWake
	case Notice:
		r.runScoped = p.Kind != "child-status" && p.Kind != "child-closed"
		if p.Kind == CoreObligationOwnerNotice {
			r.runClaim = p.Claim
		} else {
			r.runClaim = r.recipient("", claim.RoleArchitect)
			r.runClaimRoot = NoticeStartsAtParent(p.Kind, p.Role)
		}
	case ControllerNotice:
		class, _ := ControllerNoticeClass(p.Kind)
		r.runScoped = class != ClassAlert && claim.IsIssueKey(r.Issue)
	case RoleMessage:
		r.runClaim = claim.Token(p.Role)
	case AgentMessage:
		r.runClaim = r.recipient(p.Claim, p.Role)
	case PhaseEnded:
		r.runClaim = r.recipient(p.Claim, p.Role)
	case HookPrompt:
		r.runClaim = r.recipient(p.Claim, p.Role)
	case CapPrompt:
		r.runClaim = r.recipient(p.Claim, p.Role)
	case UpdateAsk:
		r.runClaim = r.recipient(p.Claim, p.Role)
	case WaitDue:
		r.runClaim = p.Claim
	case MergeForwardMessage:
		r.runClaim = r.recipient(p.Claim, p.Role)
	case EngineRequestPost, MergeQueueRead, MergeQueueRemoval, ConflictConfirm:
	default:
		r.runScoped = false
	}
}

func (r OutboxRow) recipient(named claim.Token, role claim.Role) claim.Token {
	if named != "" {
		return named
	}
	if !r.runScoped || role == "" {
		return ""
	}
	project, err := claim.ProjectToken(claim.ProjectOfKey(r.Issue))
	if err != nil {
		return ""
	}
	token, _ := claim.NewToken(project, r.Issue, role)
	return token
}
