package launcher

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

func (m *manager) readWorkspaceSave(ctx context.Context, writer *shimwire.Writer, request shimwire.WorkspaceSaveStatus) {
	if request.ID == "" {
		m.logf("launcher: workspace-save-status carries no id")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, shimwire.WorkspaceSaveReadBudget)
	defer cancel()
	result := shimwire.WorkspaceSaveStatusResult{ID: request.ID}
	state, err := workspaceSaveStatus(ctx, vwsclient.New(vwsclient.RunDir), m.cfg.Workspace)
	if err != nil {
		result.Error = shimwire.CutAnswerError(err.Error())
	} else {
		result.State = state
	}
	if err := writer.WriteFrame(result); err != nil {
		m.logf("launcher: answer the workspace save status %s: %v", request.ID, err)
	}
}

func workspaceSaveStatus(ctx context.Context, client *vwsclient.Client, workspace string) (string, error) {
	if _, virtual := inVirtualRoot(workspace); !virtual {
		return "", fmt.Errorf("the launcher has no virtual workspace at %q", workspace)
	}
	if fallbackCheckout(workspace) != workspace {
		return shimwire.WorkspaceSaveCheckout, nil
	}
	status, err := client.WorkspaceSaveStatus(ctx, workspace)
	if err != nil {
		return "", err
	}
	if !status.GetSaveEnabled() {
		return "", fmt.Errorf("vwsd did not affirm that workspace saves are enabled")
	}
	save := status.GetSave()
	switch state := save.GetState(); state {
	case vwsv1.SaveResult_LOCAL:
		return shimwire.WorkspaceSaveLocal, nil
	case vwsv1.SaveResult_STORED:
		return shimwire.WorkspaceSaveStored, nil
	case vwsv1.SaveResult_RECORDED:
		if omitted := len(save.GetNotCaptured()); omitted != 0 {
			return "", fmt.Errorf("the final workspace save omitted %d workspace paths", omitted)
		}
		return shimwire.WorkspaceSaveRecorded, nil
	case vwsv1.SaveResult_SUPERSEDED:
		return shimwire.WorkspaceSaveSuperseded, nil
	default:
		return "", fmt.Errorf("vwsd answered save state %s for the final workspace save", state)
	}
}
