package shimwire

import (
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
)

const MaxAnswerErrorBytes = 4 << 10

const (
	ReadScopeAllHeads = "allHeads"
	ReadScopeOrdinary = "ordinary"
)

func ReadScope(allHeads bool) string {
	if allHeads {
		return ReadScopeAllHeads
	}
	return ReadScopeOrdinary
}

func CutAnswerError(reason string) string {
	return redact.Ends(reason, MaxAnswerErrorBytes)
}

func AnswerWorkspaceWork(request WorkspaceWork, read func() (head string, changed bool, work []string, err error)) (result WorkspaceWorkResult, refused error) {
	result = WorkspaceWorkResult{ID: request.ID, OK: true}
	if err := request.Validate(); err != nil {
		if request.ID == "" {
			return WorkspaceWorkResult{}, err
		}
		result.OK, result.Error = false, CutAnswerError(err.Error())
		return result, nil
	}
	head, changed, work, err := read()
	if err != nil {
		result.OK, result.Error = false, CutAnswerError(err.Error())
		return result, nil
	}
	result.Head, result.Changed, result.Count, result.SideHeads = head, changed, len(work), true
	result.Commits = work[:min(len(work), MaxWorkspaceWorkCommits)]
	return result, nil
}
