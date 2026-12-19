package api

// capability_judges_uploads.go holds the judges of the uploads a capability check judges, the three
// routes of dispatch_artifact: each runs the rules uploadArtifactV2, storeUpload and storeArtifact
// run, in their order, on the check's read-only transaction, with the predicates the write calls.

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

// judgeIssueUpload judges a step of POST /api/v2/issues/{key}/artifacts as uploadIssueArtifactV2
// answers it: the issue's closed state was judged before the body (closedOwnerRefusal).
func (s *server) judgeIssueUpload(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	key := step.path.PathValue("key")
	return s.judgeUpload(ctx, q, caller, step, artifactTarget{IssueKey: &key})
}

// judgeProjectUpload judges a step of POST /api/v2/projects/{key}/artifacts as
// uploadProjectArtifactV2 answers it, once judgeStep has read the path's project.
func (s *server) judgeProjectUpload(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	return s.judgeUpload(ctx, q, caller, step, artifactTarget{Project: step.path.PathValue("key")})
}

// judgeAgentUpload judges a step of POST /api/v2/agents/{session_id}/artifacts as
// uploadAgentArtifactV2 answers it: the path's session id, then the upload.
func (s *server) judgeAgentUpload(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	session, err := requestSessionID(step.path)
	if err != nil {
		return nil, err
	}
	return s.judgeUpload(ctx, q, caller, step, artifactTarget{Session: session})
}

// judgeUpload judges the upload to target of the JSON body step carries, in the order
// uploadArtifactV2, storeUpload and storeArtifact run their rules, reading on q with no lock what
// storeArtifact reads under the owner's lock. A JSON body is a markdown document, whose text only
// the document service writes into the live document (docs.WriteDocumentText), so a step that
// sends text, or replaces a document, is at-call there; the seed of a new document from blank
// content cannot refuse. A client sends no prose to a check, so a rule the content decides is
// at-call where the check leaves the content out. The write re-reads a project document's
// retirement under its owner's lock (refuseRetiredUnderOwnerLock) for one that committed between
// its two reads, which q's one snapshot already read in uploadDestinationOf.
func (s *server) judgeUpload(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, target artifactTarget) (*ruleAtCall, error) {
	input, err := jsonUploadInput(step.decoded.body.(jsonArtifactUpload))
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
	_, sent := step.decoded.members["content"]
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
			"the document service writes the upload's text, which the check does not send, into the live document", docs.WriteDocumentText), nil
	case (destination.created || destination.converted) && input.blank:
		return nil, nil
	case destination.created || destination.converted:
		return ruleAtCallOf(apicode.InvalidMarkdown,
			"the document service seeds the upload's text into the live document, which only the call itself writes", docs.WriteDocumentText), nil
	case input.precondition != nil:
		return ruleAtCallOf(apicode.PreconditionFailed,
			"the document service checks the token the upload names against the live document, which only the call itself reads", docs.WriteDocumentText), nil
	}
	return ruleAtCallOf(apicode.InvalidMarkdown,
		"the document service replaces the live document's text, which only the call itself writes", docs.WriteDocumentText), nil
}

// blankUploadAtCall is the rule of an upload with no content at destination
// (blankUploadRefusal), for a check that does not send the content, which alone decides it.
func blankUploadAtCall(destination uploadDestination) *ruleAtCall {
	const detail = "an upload with no content is refused where its name lands, and the check does not send the content"
	switch {
	case destination.created:
		return ruleAtCallOf(apicode.ArtifactRoleName, detail, blankUploadRefusal)
	case destination.converted:
		return ruleAtCallOf(apicode.ArtifactKindMismatch, detail, blankUploadRefusal)
	}
	return ruleAtCallOf(apicode.ArtifactInput, detail, blankUploadRefusal)
}
