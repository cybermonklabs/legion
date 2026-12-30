package core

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
	_ = DeclareCapabilityJudge("POST /api/v2/issues/{key}/artifacts", (*Server).judgeIssueUpload)
	_ = DeclareCapabilityJudge("POST /api/v2/projects/{key}/artifacts", (*Server).judgeProjectUpload)
)

func (s *Server) judgeIssueUpload(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	key := step.Path.PathValue("key")
	return s.judgeUpload(ctx, q, caller, step, ArtifactTarget{IssueKey: &key})
}

func (s *Server) judgeProjectUpload(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	return s.judgeUpload(ctx, q, caller, step, ArtifactTarget{Project: step.Path.PathValue("key")})
}

func (s *Server) judgeUpload(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep, target ArtifactTarget) (*RuleAtCall, error) {
	if step.File {
		return s.judgeFileUpload(ctx, q, caller, step, target)
	}
	input, err := jsonUploadInput(step.Decoded.Body.(JsonArtifactUpload))
	if err != nil {
		return nil, err
	}
	writer, err := IssueWriterOf(ctx, q, caller, input.Supplied)
	if err != nil {
		return nil, err
	}
	kind, _, err := uploadKind(input, target)
	if err != nil {
		return nil, err
	}
	destination, err := s.judgeUploadDestination(ctx, q, target, input.name, kind, nil)
	if err != nil {
		return nil, err
	}
	sent := step.MemberSent("content")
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
		return RuleAtCallOf(apicode.InvalidMarkdown,
			"the document service writes the upload's text, which the check does not send, into the live document"), nil
	case (destination.created || destination.converted) && input.blank:
		_, err := docs.SeedRendering(string(input.content))
		return nil, err
	case destination.created || destination.converted:
		return RuleAtCallOf(apicode.InvalidMarkdown,
			"the document service seeds the upload's text into the live document, which only the call itself writes"), nil
	case input.precondition != nil:
		return RuleAtCallOf(apicode.PreconditionFailed,
			"the document service checks the token the upload names against the live document, which only the call itself reads"), nil
	}
	return RuleAtCallOf(apicode.InvalidMarkdown,
		"the document service replaces the live document's text, which only the call itself writes"), nil
}

func (s *Server) judgeUploadDestination(ctx context.Context, q Queryer, target ArtifactTarget, name, kind string, planned plannedArtifacts) (uploadDestination, error) {
	if target.IssueKey != nil {
		if err := OpenOwnerRefusal(ctx, q, IssueOwner(*target.IssueKey), RefusedWhenClosed); err != nil {
			return uploadDestination{}, err
		}
	}
	return s.uploadDestinationOf(ctx, q, target, name, kind, planned)
}

func judgeUploadReplacing(ctx context.Context, q Queryer, writer IssueWriter, target ArtifactTarget, destination uploadDestination, input artifactUploadInput, kind string) error {
	if target.IssueKey == nil && !destination.created {
		if err := OpenOwnerRefusal(ctx, q, OwnerForArtifact(destination.artifact), RefusedWhenClosed); err != nil {
			return err
		}
	}
	if err := firstUploadTokenRefusal(destination, input.name, input.precondition); err != nil {
		return err
	}
	_, err := PlanDocumentWriteRefusal(ctx, q, writer, destination.uploaded(target, kind))
	return err
}

// oneFileOfEachKind holds a file of each kind an upload stores (artifactKind).
var oneFileOfEachKind = []UploadFile{
	{ContentType: "text/markdown"},
	{ContentType: "image/png", Content: []byte("\x89PNG\r\n\x1a\n")},
	{ContentType: "application/octet-stream"},
}

// judgeFileUpload judges an upload of a file that the check does not see, once for each kind the
// file can have. It is refused only where each kind meets one refusal: any other answer rests on
// the file.
func (s *Server) judgeFileUpload(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep, target ArtifactTarget) (*RuleAtCall, error) {
	body := step.Decoded.Body.(JsonArtifactUpload)
	var writer IssueWriter
	var refused error
	type answer struct {
		status        int
		code, message string
	}
	var answers []answer
	for index := range oneFileOfEachKind {
		input, err := formUploadInput(body, &oneFileOfEachKind[index])
		if err != nil {
			return nil, err
		}
		if index == 0 {
			if writer, err = IssueWriterOf(ctx, q, caller, input.Supplied); err != nil {
				return nil, err
			}
		}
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
	return RuleAtCallOf(code, "the upload's kind, size and text are those of its file, which the check does not see"), nil
}

func (s *Server) fileUploadRefusal(ctx context.Context, q Queryer, writer IssueWriter, target ArtifactTarget, input artifactUploadInput) error {
	kind, _, err := uploadKind(input, target)
	if err != nil {
		return err
	}
	destination, err := s.fileUploadDestination(ctx, q, target, input, kind, nil)
	if err != nil {
		return err
	}
	if err := judgeUploadReplacing(ctx, q, writer, target, destination, input, kind); err != nil || kind == "doc" {
		return err
	}
	return fileBaseRefusal(kind, input.name, input.precondition, destination.standing())
}

// fileUploadDestination is where an upload of a file lands, or the refusal the upload meets before and
// after it writes the file's object. planned holds the uploads that the same preflight plans before
// this one. The check before the object reads the stored artifacts alone: a name that an earlier
// planned upload takes meets no refusal there that its first upload did not, and the destination
// reads planned.
func (s *Server) fileUploadDestination(ctx context.Context, q Queryer, target ArtifactTarget, input artifactUploadInput, kind string, planned plannedArtifacts) (uploadDestination, error) {
	if kind != "doc" && s.Deps.Files != nil {
		if err := s.refuseUploadBeforeItsObject(ctx, q, target, input, kind); err != nil {
			return uploadDestination{}, err
		}
	}
	return s.judgeUploadDestination(ctx, q, target, input.name, kind, planned)
}

func blankUploadAtCall(destination uploadDestination) *RuleAtCall {
	const detail = "an upload with no content is refused where its name lands, and the check does not send the content"
	switch {
	case destination.created:
		return RuleAtCallOf(apicode.ArtifactRoleName, detail)
	case destination.converted:
		return RuleAtCallOf(apicode.ArtifactKindMismatch, detail)
	}
	return RuleAtCallOf(apicode.ArtifactInput, detail)
}
