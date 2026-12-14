package shimwire

import (
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// MaxAnswerErrorBytes is the most of a refusal's reason that a one-line answer to the daemon
// carries: the answer to `workspace-work` (AnswerWorkspaceWork) and the shim's answers to
// `adopt-working-copy` and to `start-at-branch`. A failed command's reason holds all of jj's
// standard error (workspace.RunCommand), which has no bound of its own. Such an answer goes out as
// one line, and the writer refuses a line over MaxFrameBytes: the outbox then closes the
// connection and sends that line first again at each reconnect, so the role's stream stays down
// (ASVS v5.0.0-15.2.2). A cut reason keeps its start, which names the command, its exit and jj's
// first words, and its end, where workspace.RunCommand puts the note it adds to a failure
// (workspace.StaleGitLockNote, which tells the role what to do about a git lock). The daemon names
// the reason on its log lines, and for the read in the message on the issue too, which a short
// reason keeps readable. The daemon cuts every refusal a pane's shim answers to this same bound,
// which paneuser.LineKept is defined as, so the daemon's cut of a reason the shim cut leaves it
// as it is.
const MaxAnswerErrorBytes = 4 << 10

// CutAnswerError is reason as a one-line answer carries it (redact.Ends): with any credential a
// URL in it names taken out (redact.URLCredentials), all of it when that is at most
// MaxAnswerErrorBytes, and otherwise its start and its end, each cut where a UTF-8 character
// starts, with ` [<n> bytes cut] ` between them naming the bytes left out there, at most
// MaxAnswerErrorBytes in all. A shim built before this cut writes a longer mark of its own on a
// line between the two ends; the daemon's cut then keeps that answer's two ends in turn.
func CutAnswerError(reason string) string {
	return redact.Ends(reason, MaxAnswerErrorBytes)
}

// AnswerWorkspaceWork is the one answer to a `workspace-work` request, whichever process makes the
// read (workspace.ReadWork): a role's shim (internal/shim's workspaceWork), or, where no role
// process runs in the pod, the pod's launcher (internal/launcher's readWorkspace, R6 of
// #5285). A request that fails validation is answered with the reason where it
// names an id, and where it names none it is no answer at all: refused is that reason, which the
// caller logs before it drops the frame. A read that fails is answered with its error, cut to one
// line (CutAnswerError). A read that succeeds lists the first MaxWorkspaceWorkCommits work commits
// and counts them all.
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
	result.Head, result.Changed, result.Count = head, changed, len(work)
	result.Commits = work[:min(len(work), MaxWorkspaceWorkCommits)]
	return result, nil
}

// AnswerWorkspaceSave is a role's shim's answer to a `workspace-work` request that asks for the
// save (WorkspaceWork.Save), as AnswerWorkspaceWork answers a read: save pushes the work and
// answers the working copy's commit and the refs it pushed, and its error is the refusal.
func AnswerWorkspaceSave(request WorkspaceWork, save func() (head string, saved []SavedRef, err error)) (result WorkspaceWorkResult, refused error) {
	result = WorkspaceWorkResult{ID: request.ID, OK: true}
	if err := request.Validate(); err != nil {
		if request.ID == "" {
			return WorkspaceWorkResult{}, err
		}
		result.OK, result.Error = false, CutAnswerError(err.Error())
		return result, nil
	}
	head, saved, err := save()
	if err != nil {
		result.OK, result.Error = false, CutAnswerError(err.Error())
		return result, nil
	}
	result.Head, result.Save, result.Saved = head, true, saved
	return result, nil
}
