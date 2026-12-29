package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var (
	_ = declareCapabilityJudge("POST /api/v2/issues/{key}/artifacts", (*server).judgeIssueUpload)
	_ = declareCapabilityJudge("POST /api/v2/projects/{key}/artifacts", (*server).judgeProjectUpload)
)

func (s *server) judgeIssueUpload(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	key := step.path.PathValue("key")
	return s.judgeUpload(ctx, q, caller, step, artifactTarget{IssueKey: &key})
}

func (s *server) judgeProjectUpload(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	return s.judgeUpload(ctx, q, caller, step, artifactTarget{Project: step.path.PathValue("key")})
}

func (s *server) judgeUpload(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, target artifactTarget) (*ruleAtCall, error) {
	if step.file {
		return s.judgeFileUpload(ctx, q, caller, step, target)
	}
	input, err := jsonUploadInput(step.decoded.body.(jsonArtifactUpload))
	if err != nil {
		return nil, err
	}
	writer, err := issueWriterOf(ctx, q, caller, input.supplied)
	if err != nil {
		return nil, err
	}
	kind, _, err := uploadKind(input, target)
	if err != nil {
		return nil, err
	}
	destination, err := s.judgeUploadDestination(ctx, q, target, input.name, kind)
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
	if err := judgeUploadReplacing(ctx, q, writer, target, destination, input, kind); err != nil {
		return nil, err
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

func (s *server) judgeUploadDestination(ctx context.Context, q queryer, target artifactTarget, name, kind string) (uploadDestination, error) {
	if target.IssueKey != nil {
		if err := openOwnerRefusal(ctx, q, issueOwner(*target.IssueKey), refusedWhenClosed); err != nil {
			return uploadDestination{}, err
		}
	}
	return s.uploadDestinationOf(ctx, q, target, name, kind)
}

func judgeUploadReplacing(ctx context.Context, q queryer, writer issueWriter, target artifactTarget, destination uploadDestination, input artifactUploadInput, kind string) error {
	if target.IssueKey == nil && !destination.created {
		if err := openOwnerRefusal(ctx, q, ownerForArtifact(destination.artifact), refusedWhenClosed); err != nil {
			return err
		}
	}
	if err := firstUploadTokenRefusal(destination, input.name, input.precondition); err != nil {
		return err
	}
	_, err := planDocumentWriteRefusal(ctx, q, writer, destination.uploaded(target, kind))
	return err
}

// oneFileOfEachKind holds a file of each kind an upload stores (artifactKind).
var oneFileOfEachKind = []uploadFile{
	{ContentType: "text/markdown"},
	{ContentType: "image/png", Content: []byte("\x89PNG\r\n\x1a\n")},
	{ContentType: "application/octet-stream"},
}

// judgeFileUpload judges an upload of a file that the check does not see, once for each kind the
// file can have. It is refused only where each kind meets one refusal: any other answer rests on
// the file.
func (s *server) judgeFileUpload(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, target artifactTarget) (*ruleAtCall, error) {
	body := step.decoded.body.(jsonArtifactUpload)
	var writer issueWriter
	var refused error
	var answers []handlerRefusal
	for index := range oneFileOfEachKind {
		input, err := formUploadInput(body, &oneFileOfEachKind[index])
		if err != nil {
			return nil, err
		}
		if index == 0 {
			if writer, err = issueWriterOf(ctx, q, caller, input.supplied); err != nil {
				return nil, err
			}
		}
		err = s.fileUploadRefusal(ctx, q, writer, target, input)
		if err == nil {
			continue
		}
		answer := s.handlerRefusalOf(nil, err)
		if answer.status >= http.StatusInternalServerError {
			return nil, err
		}
		answers, refused = append(answers, answer), cmp.Or(refused, err)
	}
	if len(answers) == len(oneFileOfEachKind) && len(slices.Compact(answers)) == 1 {
		return nil, refused
	}
	code := apicode.CapExceededTooLarge
	var refusal *apiError
	if errors.As(refused, &refusal) {
		code = refusal.code
	}
	return ruleAtCallOf(code, "the upload's kind, size and text are those of its file, which the check does not see"), nil
}

func (s *server) fileUploadRefusal(ctx context.Context, q queryer, writer issueWriter, target artifactTarget, input artifactUploadInput) error {
	kind, _, err := uploadKind(input, target)
	if err != nil {
		return err
	}
	if kind != "doc" && s.deps.Files != nil {
		if err := s.refuseUploadBeforeItsObject(ctx, q, target, input, kind); err != nil {
			return err
		}
	}
	destination, err := s.judgeUploadDestination(ctx, q, target, input.name, kind)
	if err != nil {
		return err
	}
	if err := judgeUploadReplacing(ctx, q, writer, target, destination, input, kind); err != nil || kind == "doc" {
		return err
	}
	return fileBaseRefusal(kind, input.name, input.precondition, destination.standing())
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
