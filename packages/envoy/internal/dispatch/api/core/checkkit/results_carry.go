package checkkit

import (
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type CarryCheckResultInput struct {
	Actor       *model.Actor `json:"actor"`
	Check       string       `json:"check" required:"true"`
	Commit      string       `json:"commit" required:"true"`
	CarriedFrom string       `json:"carried_from" required:"true" description:"An earlier head of the same pull request where the pass still stands."`
	Reason      string       `json:"reason" required:"true" description:"One nonblank line explaining why the pass still holds."`
	Screenshots []string     `json:"screenshots"`
}

func (input CarryCheckResultInput) ResultWrite(raw []byte) (ResultWrite, error) {
	if unknown := core.UndeclaredMembers(&input, raw); len(unknown) > 0 {
		return ResultWrite{}, core.Errorf(apicode.ResultInput, "the carry does not take: %s", strings.Join(unknown, ", "))
	}
	return input.Write()
}

// Write is the carry as the write of a result, or the refusal of its commits or its reason.
func (input CarryCheckResultInput) Write() (ResultWrite, error) {
	if !commitid.Valid(input.CarriedFrom) || input.CarriedFrom == input.Commit {
		return ResultWrite{}, core.InputErrorf("carried_from", apicode.ResultInput, "carried_from must differ from commit and must be a full commit: "+commitid.Words)
	}
	if strings.TrimSpace(input.Reason) == "" || strings.ContainsAny(input.Reason, "\r\n\u0085\u2028\u2029") || utf8.RuneCountInString(input.Reason) > contracts.ResultCarryReasonMax {
		return ResultWrite{}, core.InputErrorf("reason", apicode.ResultInput, "reason must be one nonblank line of at most %d characters", contracts.ResultCarryReasonMax)
	}
	return ResultWrite{
		CheckResultInput: CheckResultInput{Actor: input.Actor, Check: input.Check, Commit: input.Commit, Verdict: "pass", Screenshots: input.Screenshots},
		CarriedFrom:      &input.CarriedFrom,
		Reason:           input.Reason,
	}, nil
}
