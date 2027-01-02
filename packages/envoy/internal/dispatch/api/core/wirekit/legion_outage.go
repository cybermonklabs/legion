package wirekit

import "github.com/sjawhar/envoy/dispatchwire/legion"

type LegionOutageRecord = legion.LegionOutageRecord

type OutageRecovery struct {
	Answer LegionOutageRecord `json:"answer"`
}
