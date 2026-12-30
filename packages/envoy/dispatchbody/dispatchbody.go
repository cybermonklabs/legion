package dispatchbody

import (
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/nuljson"
)

func NulInJSON(data []byte) (place, value string, found bool) {
	return nuljson.NulInJSON("", data)
}

func Check(body string) error {
	return itemblocks.Check("body", body)
}

func IsDecisionBlock(err error) bool {
	var decision *itemblocks.DecisionBlock
	return errors.As(err, &decision)
}

const (
	BlockUnits = contracts.DispatchBlockUnits
	ItemBlocks = contracts.DispatchItemBlocks
)

const MaxBlockIDBytes = text.MaxBlockIDBytes

// AbsentDocument is the V2 project upload precondition for creating a document only if its name is free.
const AbsentDocument = "absent"

func BlockIDHoldsControl(id string) bool {
	return strings.ContainsFunc(id, func(r rune) bool { return r < 0x20 || r >= 0x7f && r <= 0x9f })
}
