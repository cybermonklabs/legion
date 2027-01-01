package calls

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func changeOf(request native.SessionListRequest) mailrules.ListChange {
	change := mailrules.ListChange{
		LastWrite: request.LastWrite, CameBy: request.CameBy,
		Add: request.Add, Remove: request.Remove, Saved: request.Saved,
		Whole: request.Whole, Start: request.Start, NewSession: request.NewSession,
		End: request.End != "", ListID: request.End,
	}
	if base := request.Base; base != nil {
		change.Base = &mailrules.LogPosition{LogID: base.LogID, LogSeq: base.ListSeq}
		change.BaseWrite = base.Write
	}
	return change
}
