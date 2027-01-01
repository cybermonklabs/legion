package legion

import (
	"cmp"
	"context"
	apicontext "context"
	"errors"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	apidocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/issues/{key}/artifacts", func(s *core.Server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
		return Of(s).judgeIssueUpload(ctx, q, caller, step)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/projects/{key}/artifacts", func(s *core.Server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
		return Of(s).judgeProjectUpload(ctx, q, caller, step)
	})
)

func (s *Server) judgeIssueUpload(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	key := step.Path.PathValue("key")
	return s.judgeUpload(ctx, q, caller, step, core.ArtifactTarget{IssueKey: &key})
}

func (s *Server) judgeProjectUpload(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	return s.judgeUpload(ctx, q, caller, step, core.ArtifactTarget{Project: step.Path.PathValue("key")})
}

func (s *Server) judgeUpload(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, target core.ArtifactTarget) (*core.RuleAtCall, error) {
	if step.File {
		return s.judgeFileUpload(ctx, q, caller, step, target)
	}
	input, err := documentkit.JsonUploadInput(step.Decoded.Body.(documentkit.JsonArtifactUpload))
	if err != nil {
		return nil, err
	}
	input.NeedsToken = step.Route.Called != (core.RowAddress{})
	writer, err := issuekit.IssueWriterOf(ctx, q, caller, input.Supplied)
	if err != nil {
		return nil, err
	}
	input.Sender = writer.Actor
	kind, _, err := apidocuments.UploadKind(input, target)
	if err != nil {
		return nil, err
	}
	destination, err := s.judgeUploadDestination(ctx, q, target, input.Name, kind)
	if err != nil {
		return nil, err
	}
	sent := step.MemberSent("content")
	if refusal := documentkit.BlankUploadRefusal(destination, input.Name, kind); refusal != nil {
		if !sent {
			return blankUploadAtCall(destination), nil
		}
		if input.Blank {
			return nil, refusal
		}
	}
	if err := judgeUploadReplacing(ctx, q, writer, target, destination, input, kind); err != nil {
		return nil, err
	}
	switch {
	case !sent:
		return core.RuleAtCallOf(apicode.InvalidMarkdown,
			"the document service writes the upload's text, which the check does not send, into the live document"), nil
	case (destination.Created || destination.Converted) && input.Blank:
		_, err := docs.SeedRendering(string(input.Content))
		return nil, err
	case destination.Created || destination.Converted:
		return core.RuleAtCallOf(apicode.InvalidMarkdown,
			"the document service seeds the upload's text into the live document, which only the call itself writes"), nil
	case input.Precondition == nil && input.NeedsToken:
		return core.RuleAtCallOf(apicode.PreconditionRequired,
			"the document service asks for the token of the live document, where it has one and is not the caller's alone, which only the call itself reads"), nil
	case input.Precondition != nil:
		return core.RuleAtCallOf(apicode.PreconditionFailed,
			"the document service checks the token the upload names against the live document, which only the call itself reads"), nil
	}
	return core.RuleAtCallOf(apicode.InvalidMarkdown,
		"the document service replaces the live document's text, which only the call itself writes"), nil
}

func (s *Server) judgeUploadDestination(ctx context.Context, q core.Queryer, target core.ArtifactTarget, name, kind string) (documentkit.UploadDestination, error) {
	if target.IssueKey != nil {
		if err := core.OpenOwnerRefusal(ctx, q, core.IssueOwner(*target.IssueKey), core.RefusedWhenClosed); err != nil {
			return documentkit.UploadDestination{}, err
		}
	}
	return documentkit.Of(s.Server).UploadDestinationOf(ctx, q, target, name, kind)
}

func judgeUploadReplacing(ctx context.Context, q core.Queryer, writer core.IssueWriter, target core.ArtifactTarget, destination documentkit.UploadDestination, input documentkit.ArtifactUploadInput, kind string) error {
	if target.IssueKey == nil && !destination.Created {
		if err := core.OpenOwnerRefusal(ctx, q, core.OwnerForArtifact(destination.Artifact), core.RefusedWhenClosed); err != nil {
			return err
		}
	}
	if err := documentkit.FirstUploadTokenRefusal(destination, input); err != nil {
		return err
	}
	if _, err := documentkit.PlanDocumentWriteRefusal(ctx, q, writer, destination.Uploaded(target, kind)); err != nil {
		return err
	}
	if destination.Converted && input.NeedsToken {
		return apidocuments.FileTokenRefusal(ctx, input, destination.Artifact, destination.Standing())
	}
	return nil
}

// oneFileOfEachKind holds a file of each kind an upload stores (artifactKind).
var oneFileOfEachKind = []core.UploadFile{
	{ContentType: "text/markdown"},
	{ContentType: "image/png", Content: []byte("\x89PNG\r\n\x1a\n")},
	{ContentType: "application/octet-stream"},
}

// judgeFileUpload judges an upload of a file that the check does not see, once for each kind the
// file can have. It is refused only where each kind meets one refusal: any other answer rests on
// the file.
func (s *Server) judgeFileUpload(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, target core.ArtifactTarget) (*core.RuleAtCall, error) {
	body := step.Decoded.Body.(documentkit.JsonArtifactUpload)
	var writer core.IssueWriter
	var refused error
	type answer struct {
		status        int
		code, message string
	}
	var answers []answer
	for index := range oneFileOfEachKind {
		input, err := apidocuments.FormUploadInput(body, &oneFileOfEachKind[index])
		if err != nil {
			return nil, err
		}
		input.NeedsToken = step.Route.Called != (core.RowAddress{})
		if index == 0 {
			if writer, err = issuekit.IssueWriterOf(ctx, q, caller, input.Supplied); err != nil {
				return nil, err
			}
		}
		input.Sender = writer.Actor
		err = s.fileUploadRefusal(ctx, q, writer, target, input)
		if err == nil {
			continue
		}
		var given answer
		given.status, given.code, given.message = step.RefusalOf(err)
		if given.status >= http.StatusInternalServerError {
			return nil, err
		}
		answers, refused = append(answers, given), cmp.Or(refused, err)
	}
	if len(answers) == len(oneFileOfEachKind) && len(slices.Compact(answers)) == 1 {
		return nil, refused
	}
	code := apicode.CapExceededTooLarge
	var refusal *apicode.Refused
	if errors.As(refused, &refusal) {
		code = refusal.Code
	}
	return core.RuleAtCallOf(code, "the upload's kind, size and text are those of its file, which the check does not see"), nil
}

func (s *Server) fileUploadRefusal(ctx context.Context, q core.Queryer, writer core.IssueWriter, target core.ArtifactTarget, input documentkit.ArtifactUploadInput) error {
	kind, _, err := apidocuments.UploadKind(input, target)
	if err != nil {
		return err
	}
	if kind != "doc" && s.Deps.Files != nil {
		if err := apidocuments.Of(s.Server).RefuseUploadBeforeItsObject(ctx, q, target, input, kind); err != nil {
			return err
		}
	}
	destination, err := s.judgeUploadDestination(ctx, q, target, input.Name, kind)
	if err != nil {
		return err
	}
	if err := judgeUploadReplacing(ctx, q, writer, target, destination, input, kind); err != nil || kind == "doc" {
		return err
	}
	return apidocuments.FileTokenRefusal(ctx, input, destination.Artifact, destination.Standing())
}

func blankUploadAtCall(destination documentkit.UploadDestination) *core.RuleAtCall {
	const detail = "an upload with no content is refused where its name lands, and the check does not send the content"
	switch {
	case destination.Created:
		return core.RuleAtCallOf(apicode.ArtifactRoleName, detail)
	case destination.Converted:
		return core.RuleAtCallOf(apicode.ArtifactKindMismatch, detail)
	}
	return core.RuleAtCallOf(apicode.ArtifactInput, detail)
}
