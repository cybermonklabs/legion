package proxy

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/fold"
)

const evidenceMarkInterval = time.Minute

func (s *Server) startEvidence() {
	s.evidenceStarted.Store(true)
	s.logProcessEvidence(audit.EvidenceStartMessage)
	next := s.evidenceClock.Now().Add(evidenceMarkInterval)
	timer := s.evidenceClock.NewTimer(evidenceMarkInterval)
	go func() {
		defer close(s.evidenceDone)
		defer timer.Stop()
		for {
			select {
			case <-s.evidenceStop:
				return
			case <-timer.C():
				s.logProcessEvidence(audit.EvidenceMarkMessage)
				next = next.Add(evidenceMarkInterval)
				timer.ResetAt(next)
			}
		}
	}()
}

func (s *Server) logProcessEvidence(message string) {
	s.evidenceMu.Lock()
	defer s.evidenceMu.Unlock()
	s.log.Info(message, "judge_evidence", audit.ProcessEvidence{
		Version: audit.EvidenceVersion, Incarnation: s.incarnation, Seq: s.seq.Load(),
	})
}

// logEvidence assigns the sequence at the write, under the same lock as process marks, so a
// mark cannot claim a call record that is still waiting to reach the logger.
func (s *Server) logEvidence(level slog.Level, message string, fields []any, evidence *audit.CallEvidence) {
	if evidence != nil {
		s.evidenceMu.Lock()
		defer s.evidenceMu.Unlock()
		evidence.Seq = s.seq.Add(1)
	}
	s.log.Log(context.Background(), level, message, fields...)
}

func (s *Server) callEvidence(w http.ResponseWriter, c call, r *http.Request, status, upstream int) *audit.CallEvidence {
	if !c.bound || !c.grant.Judged {
		return nil
	}
	request := c.request
	if request == nil {
		request = ruleRequest(r, c.host, 443)
	}
	chosen := c.chosen
	if chosen.name == "" {
		// An early refusal still belongs to a bound name of the proved grant, before any
		// value or caller-supplied placeholder needs to be read.
		pairs := candidates(c.rules, c.grant, c.host, 443)
		if len(pairs) > 0 {
			chosen = pairs[0]
		}
		if chosen.name == "" {
			// A policy may have removed the binding since CONNECT. The proved grant
			// still identifies its names; choose the first by the candidates' ordering.
			for name, entry := range c.grant.Names {
				if chosen.name != "" && name >= chosen.name {
					continue
				}
				chosen = pair{name: name}
				for slot := range entry.Slots {
					if chosen.slot == "" || slot < chosen.slot {
						chosen.slot = slot
					}
				}
			}
		}
	}
	name := c.grant.Names[chosen.name]
	e := &audit.CallEvidence{Version: audit.EvidenceVersion, Incarnation: s.incarnation,
		GrantID: c.grant.GrantID, Name: chosen.name, GrantRevision: c.grant.GrantRevision,
		TargetKind: name.TargetKind, TargetResources: name.TargetResources,
		Method: callMethod(request.Method), Host: c.host, Status: status, UpstreamStatus: upstream}
	if c.policy != nil {
		head := policy.NewHeadIdentity(c.policy.Head)
		e.Policy = audit.PolicyIdentity{Revision: head.Revision, SnapshotDigest: head.SnapshotDigest,
			ProfileGeneration: head.ProfileGeneration, ProfileFileDigest: head.ProfileFileDigest,
			ConfigurationDigest: head.ConfigurationDigest, DescriptorVersion: head.DescriptorVersion}
		e.Fingerprint = c.policy.Secrets[chosen.name].ProfileDigest
	}
	grant := proxyrules.Grant{Secret: chosen.name, Placeholder: name.Slots[chosen.slot]}
	if name.TargetKind != "" {
		grant.Target = &proxyrules.Target{Kind: name.TargetKind, Resources: name.TargetResources}
		e.ResolvedResource, e.ConfinedRoute = proxyrules.TargetEvidence(name.TargetKind, request)
		if e.ResolvedResource != "" && !audit.ValidTargetResource(name.TargetKind, e.ResolvedResource) {
			e.ResolvedResource = ""
		}
	}
	_, allow, _ := proxyrules.Admit(c.rules, grant, request)
	e.Allow = audit.AllowEvidence(allow)
	e.Code = w.Header().Get(codeHeader)
	switch w.Header().Get(forwardedHeader) {
	case "true":
		e.Outcome = audit.OutcomeForwarded
	case "unknown":
		e.Outcome = audit.OutcomeUnknown
	case "false":
		e.Outcome = audit.OutcomeFailed
		if answer.Refused(status, e.Code) {
			e.Outcome = audit.OutcomeRefused
		}
	default:
		e.Outcome = audit.OutcomeAnswered
	}
	return e
}

func callMethod(method string) audit.CallMethod {
	switch audit.CallMethod(method) {
	case audit.MethodGet, audit.MethodHead, audit.MethodPost, audit.MethodPut, audit.MethodPatch, audit.MethodDelete, audit.MethodOptions:
		return audit.CallMethod(method)
	default:
		return audit.MethodOther
	}
}

// ruleRequest is the one reading of a command's request used by both the decision and evidence.
// No body or caller classification becomes a server fact.
func ruleRequest(r *http.Request, host string, port uint16) *proxyrules.Request {
	return &proxyrules.Request{ConnectHost: host, ConnectPort: port,
		SNI: fold.ASCII(sniOf(r)), HostHeader: fold.ASCII(hostHeaderOf(r.Host)),
		Method: r.Method, Path: r.URL.Path, RawPath: r.URL.EscapedPath(),
		Headers: headersOf(r.Header), Query: r.URL.RawQuery}
}
