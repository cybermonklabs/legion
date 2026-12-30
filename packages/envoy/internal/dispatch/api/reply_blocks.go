package api

import (
	"errors"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func deferredRefusal(err error) (refusal, failure error) {
	var refused *apicode.Refused
	if errors.As(err, &refused) {
		return err, nil
	}
	return nil, err
}

type replyRowPlan struct {
	parentIndex refs.ItemRepair
	id          string
	createdAt   time.Time
	replyBlock  *model.ReplyBlock
	changes     model.ReferenceChanges
	write       writequeue.Step
	refusal     error
}

func deleteEventReplyBlock(block *model.ReplyBlock) *model.ReplyBlock {
	if block == nil {
		return nil
	}
	carried := *block
	carried.Text, carried.Quote, carried.Occurrence = "", nil, nil
	return &carried
}
