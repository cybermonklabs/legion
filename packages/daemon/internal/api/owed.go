package api

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
)

type OwedResponse struct {
	Owes      bool        `json:"owes"`
	Work      string      `json:"work"`
	WorkID    string      `json:"workId,omitempty"`
	Architect claim.Token `json:"architect,omitempty"`
	Wait      *WaitView   `json:"wait,omitempty"`
}
