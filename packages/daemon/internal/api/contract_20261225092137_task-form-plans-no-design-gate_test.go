package api

const designGateLeft = "a deployment whose gate held no step served this key absent to every reader below the entry: the key was omitted where it was empty, so no reader requires it, and a stand-in would have to invent a gate"

var designGateIssuePaths = []string{
	"designGate", "designGate.artifactId", "designGate.currentVersion", "designGate.approvedVersion",
	"gatedSteps", "gatedSteps.*", "gatedSteps.*.step", "gatedSteps.*.status", "gatedSteps.*.artifactId",
	"gatedSteps.*.currentVersion", "gatedSteps.*.approvedVersion", "gatedSteps.*.changesReason",
	"gatedSteps.*.basis", "gatedSteps.*.basis.issue", "gatedSteps.*.basis.artifactId", "gatedSteps.*.basis.version",
	"gatedSteps.*.basis.approver", "gatedSteps.*.basis.approvedAt", "gatedSteps.*.basis.askId",
	"closeWait.unapproved", "closeWait.unapproved.checks", "closeWait.unapproved.checks.*", "closeWait.unapproved.since",
	"waitingOn.gateVersion", "waitingOn.artifactId",
}

func designGateLeftKeyPaths() map[AnswerID]map[string]string {
	left := map[AnswerID]map[string]string{AnswerState: {}, AnswerIssueRecord: {}}
	for _, path := range designGateIssuePaths {
		left[AnswerState]["issues.*."+path] = designGateLeft
		left[AnswerIssueRecord][path] = designGateLeft
	}
	return left
}

func init() {
	registerEntryTestRows(entryTestRows{
		entry:        taskFormPlansNoDesignGateContract,
		leftKeyPaths: designGateLeftKeyPaths(),
	})
}
