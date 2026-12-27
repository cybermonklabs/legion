package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var (
	_ = declareCapabilityJudge("POST /api/v2/issues/{key}/artifacts", (*server).judgeIssueUpload)
	_ = declareCapabilityJudge("POST /api/v2/projects/{key}/artifacts", (*server).judgeProjectUpload)
	_ = declareCapabilityJudge("POST /api/v2/agents/{session_id}/artifacts", (*server).judgeAgentUpload)
)

func (s *server) judgeIssueUpload(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	key := step.path.PathValue("key")
	return s.judgeUpload(ctx, q, caller, step, artifactTarget{IssueKey: &key})
}

func (s *server) judgeProjectUpload(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	return s.judgeUpload(ctx, q, caller, step, artifactTarget{Project: step.path.PathValue("key")})
}

func (s *server) judgeAgentUpload(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	session, err := requestSessionID(step.path)
	if err != nil {
		return nil, err
	}
	return s.judgeUpload(ctx, q, caller, step, artifactTarget{Session: session})
}

func (s *server) judgeUpload(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, target artifactTarget) (*ruleAtCall, error) {
	input, err := jsonUploadInput(uploadBodyOf(step.decoded.body))
	if err != nil {
		return nil, err
	}
	if _, err := issueWriterOf(caller, input.supplied); err != nil {
		return nil, err
	}
	kind, _, err := uploadKind(input, target)
	if err != nil {
		return nil, err
	}
	if kind != "doc" && s.deps.Files != nil {
		if err := s.refuseUploadBeforeItsObject(ctx, q, target, input, kind); err != nil {
			return nil, err
		}
	}
	if target.Session == "" && target.IssueKey != nil {
		if err := openOwnerRefusal(ctx, q, issueOwner(*target.IssueKey), refusedWhenClosed); err != nil {
			return nil, err
		}
	}
	destination, err := s.uploadDestinationOf(ctx, q, target, input.name, kind)
	if err != nil {
		return nil, err
	}
	sent := step.memberSent("content")
	if refusal := blankUploadRefusal(destination, input.name, kind); refusal != nil {
		if !sent {
			return blankUploadAtCall(destination), nil
		}
		if input.blank {
			return nil, refusal
		}
	}
	if target.Session == "" && target.IssueKey == nil && !destination.created {
		if err := openOwnerRefusal(ctx, q, ownerForArtifact(destination.artifact), refusedWhenClosed); err != nil {
			return nil, err
		}
	}
	if err := firstUploadTokenRefusal(destination, input.name, input.precondition); err != nil {
		return nil, err
	}
	if kind != "doc" {
		return nil, fileBaseRefusal(kind, input.name, input.precondition, destination.standing())
	}
	switch {
	case !sent:
		return ruleAtCallOf(apicode.InvalidMarkdown,
			"the document service writes the upload's text, which the check does not send, into the live document"), nil
	case (destination.created || destination.converted) && input.blank:
		_, err := docs.SeedRendering(string(input.content))
		return nil, err
	case destination.created || destination.converted:
		return ruleAtCallOf(apicode.InvalidMarkdown,
			"the document service seeds the upload's text into the live document, which only the call itself writes"), nil
	case input.precondition != nil:
		return ruleAtCallOf(apicode.PreconditionFailed,
			"the document service checks the token the upload names against the live document, which only the call itself reads"), nil
	}
	return ruleAtCallOf(apicode.InvalidMarkdown,
		"the document service replaces the live document's text, which only the call itself writes"), nil
}

func blankUploadAtCall(destination uploadDestination) *ruleAtCall {
	const detail = "an upload with no content is refused where its name lands, and the check does not send the content"
	switch {
	case destination.created:
		return ruleAtCallOf(apicode.ArtifactRoleName, detail)
	case destination.converted:
		return ruleAtCallOf(apicode.ArtifactKindMismatch, detail)
	}
	return ruleAtCallOf(apicode.ArtifactInput, detail)
}
