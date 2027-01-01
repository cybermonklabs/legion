package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

type HoldRead struct {
	Answer   delivery.HoldAnswer `json:"-" dispatch:"private"`
	NoReader bool                `json:"-" dispatch:"private"`
}
