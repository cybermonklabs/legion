//go:build testhooks

package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of checks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CiHeadKeyFieldsForTest struct {
	Commit string
	Repo   string
}

type CiRecordReadFieldsForTest struct {
	Held   bool
	Number int
	State  cistore.State
}

type GateOpenHeadsFieldsForTest struct {
	Number int
	Repo   string
}

type HeadSubjectFieldsForTest struct {
	Basis model.CheckBasis
	Repo  string
}

func (s *Server) ResultsReadSlotsUsedForTest() int { return len(s.ResultsReads.Slots) }

func (s *Server) SetResultsReadWaitForTest(wait func(context.Context)) {
	s.ResultsReads.Hooks.Waiting.Store(&wait)
}
