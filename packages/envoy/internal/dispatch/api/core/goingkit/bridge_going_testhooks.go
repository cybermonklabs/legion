//go:build testhooks

package goingkit

import (
	"sync"
	"time"

	"github.com/sjawhar/envoy/agentloop"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var CheckGoingArgumentsForTest = CheckGoingArguments

type DeciderFieldsForTest struct {
	Model   agentloop.Model
	Timeout time.Duration
}

func NewDeciderForTest(f DeciderFieldsForTest) *Decider {
	return &Decider{ModelForAPI: f.Model, Timeout: f.Timeout}
}

type GoingReadRowsFieldsForTest struct {
	Events     bool
	Id         string
	IssueQuery string
	Item       string
	Kind       string
	Nothing    bool
	Open       bool
	Own        bool
	Projects   bool
	Replies    string
	Unheld     bool
}

func GoingReadRowsNothingForTest(v *GoingReadRows) bool { return v.Nothing }

func GoingReadRowsOpenForTest(v *GoingReadRows) bool { return v.Open }

func GoingReadRowsOwnForTest(v *GoingReadRows) bool { return v.Own }

func GoingReadRowsUnheldForTest(v *GoingReadRows) bool { return v.Unheld }

func NewGoingReadRowsForTest(f GoingReadRowsFieldsForTest) *GoingReadRows {
	return &GoingReadRows{Events: f.Events, ID: f.Id, IssueQuery: f.IssueQuery, Item: f.Item, Kind: f.Kind, Nothing: f.Nothing,
		Open: f.Open, Own: f.Own, Projects: f.Projects, Replies: f.Replies, Unheld: f.Unheld}
}

type AgentReadQueueForTest = AgentReadQueue

func AgentReadQueueMuForTest(v *AgentReadQueue) *sync.Mutex { return &v.mu }

func AgentReadQueueServingForTest(v *AgentReadQueue) int { return v.serving }

var AgentReadQueueTakeForTest = (*AgentReadQueue).Take

func AgentReadQueueWaitingForTest(v *AgentReadQueue) []chan struct{} { return v.waiting }

const GoingGrantIAPForTest = GoingGrantIAP

const GoingGrantTokenForTest = GoingGrantToken
