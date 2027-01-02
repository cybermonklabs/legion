package core

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type RunReportTarget struct {
	Issue, Run, Receipt string `json:"-" dispatch:"private"`
}

func RunReportTargetOf(r *http.Request) (RunReportTarget, error) {
	return RunReportTargetNaming(r, r.PathValue("receipt"))
}

// RunReportTargetNaming is the run that the path names with the given receipt, or with none where receipt is empty.
func RunReportTargetNaming(r *http.Request, receipt string) (RunReportTarget, error) {
	id, err := RunReportUUID("run", r.PathValue("run"))
	if err != nil {
		return RunReportTarget{}, err
	}
	target := RunReportTarget{Issue: r.PathValue("key"), Run: id}
	if receipt != "" {
		target.Receipt, err = RunReportUUID("receipt", receipt)
	}
	return target, err
}

func RunReportUUID(name, value string) (string, error) {
	id, err := uuid.Parse(value)
	if err != nil || id == uuid.Nil {
		return "", Errorf(apicode.RunReportInput, "%s must be a nonzero UUID", name)
	}
	return id.String(), nil
}

const (
	reportSessionRefusal = "the report requires the launch's exact worker session, proven by its credential, or forwarding by the issue's own proven daemon"
	ReportDaemonRefusal  = "only the issue's own proven daemon can change its launch or a receipt's disposition"
)

var (
	ErrReportSession = Errorf(apicode.RunReportForbidden, reportSessionRefusal)

	ErrReportStale = Errorf(apicode.RunReportConflict, "the run or launch is not current")

	ErrTakeCaller = Errorf(apicode.RunReportForbidden, "only a project's proven daemon, or the proven current architect of an issue for its own team, takes a task")
)

func (writer IssueWriter) provesReportSession() bool {
	return writer.Credential != nil && !writer.Credential.Delegated && writer.Caller.Proven &&
		CredentialProvesSession(writer.Caller) && writer.Credential.Session == writer.Caller.ID
}

// ProvenSession is the session that the writer's own credential proves, and empty where it proves none.
func (writer IssueWriter) ProvenSession() string {
	if !writer.provesReportSession() {
		return ""
	}
	return writer.Caller.ID
}

type RunReportRead struct {
	report.Receipt
	FieldTrees map[string]displaymodel.DisplayTree `json:"field_trees,omitempty"`
}

var (
	RunReportNoSessionRefusal = apicode.Refusal{Condition: apicode.RunReportCallerProvesNoSession, Code: apicode.ActorKind}
)
