package core

import (
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type RunReportRecovery struct {
	Receipt string          `json:"receipt"`
	Answer  *report.Receipt `json:"answer,omitempty"`
}

type RunReportTarget struct {
	Issue, Run, Receipt string `json:"-" dispatch:"private"`
}

func RunReportTargetOf(r *http.Request) (RunReportTarget, error) {
	id, err := RunReportUUID("run", r.PathValue("run"))
	if err != nil {
		return RunReportTarget{}, err
	}
	target := RunReportTarget{Issue: r.PathValue("key"), Run: id}
	if receipt := r.PathValue("receipt"); receipt != "" {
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
)

func (writer IssueWriter) provesReportSession() bool {
	return writer.Credential != nil && !writer.Credential.Delegated && writer.Caller.Proven &&
		CredentialProvesSession(writer.Caller) && writer.Credential.Session == writer.Caller.ID
}

type RunReportRead struct {
	report.Receipt
	FieldTrees map[string]displaymodel.DisplayTree `json:"field_trees,omitempty"`
}

var (
	RunReportNoSessionRefusal = apicode.Refusal{Condition: apicode.RunReportCallerProvesNoSession, Code: apicode.ActorKind}
)

// StaleAt is a diagnostic stand-in for ErrReportStale that names the line that refused.
func StaleAt() error {
	_, file, line, _ := runtime.Caller(1)
	return &apicode.Refused{Code: apicode.RunReportConflict,
		Message: fmt.Sprintf("the run or launch is not current [RR409 at %s:%d]", filepath.Base(file), line), Cause: ErrReportStale}
}

// StaleNote is StaleAt with a note.
func StaleNote(note string) error {
	_, file, line, _ := runtime.Caller(1)
	return &apicode.Refused{Code: apicode.RunReportConflict,
		Message: fmt.Sprintf("the run or launch is not current [RR409 at %s:%d: %s]", filepath.Base(file), line, note), Cause: ErrReportStale}
}
