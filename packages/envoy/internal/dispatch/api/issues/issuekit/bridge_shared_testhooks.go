//go:build testhooks

package issuekit

import (
	"context"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ExternalURLForTest = externalURL

var IntPointersEqualForTest = intPointersEqual

type IssueCloseBlockerForTest = IssueCloseBlocker

func LockDeploymentIssueDependenciesForTest(ctx context.Context, tx pgx.Tx) error {
	_, err := advisorystore.LockDeploymentIssueDependencies(advisorystore.Exclusive).Exec(ctx, tx)
	return err
}

var LockGitHubIssueLinksForTest = lockGitHubIssueLinks

var LockIssueOwnersForTest = LockIssueOwners

var LoadIssuesOfDerivedEventsForTest = loadIssuesOfDerivedEvents

var LockPatchOwnersAndParentForTest = lockPatchOwnersAndParent

var LockPatchOwnersForTest = LockPatchOwners

var NewLensForTest = NewLens

func NewReasoningCallerForTest(f core.ReasoningCallerFieldsForTest) *ReasoningCaller {
	return &ReasoningCaller{Proving: f.Proving, Recorded: f.Recorded}
}

func NewReasoningNodeForTest(f core.ReasoningNodeFieldsForTest) *ReasoningNode {
	return &ReasoningNode{Attributes: f.Attributes, Id: f.Id, Type: f.Type, ParentID: f.ParentID, ParentKind: f.ParentKind, Tuples: f.Tuples, Visibility: f.Visibility}
}

func NewReasoningWriteForTest(f ReasoningWriteFieldsForTest) *ReasoningWrite {
	return &ReasoningWrite{At: f.At, Issue: f.Issue, Nodes: f.Nodes, ReasoningCaller: f.ReasoningCaller}
}

var ParseIssuePriorityForTest = parseIssuePriority

const PointerAppendForTest = PointerAppend

const PointerRetargetForTest = PointerRetarget

type ReasoningNodeForTest = ReasoningNode

type ReasoningWriteFieldsForTest struct {
	At              time.Time
	Issue           string
	Nodes           []ReasoningNode
	ReasoningCaller ReasoningCaller
}

var TransactionNowForTest = TransactionNow

func WriteIssueClaimForTest(ctx context.Context, tx pgx.Tx, key string, holder *model.Actor) error {
	sql, args, err := IssueClaimStatement(key, holder, time.Time{})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, sql, args...)
	return err
}

var WriteReasoningNodesForTest = WriteReasoningNodes

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type ConstraintReadForTest = ConstraintRead

type IssueRoleHolderForTest = IssueRoleHolder

type LensFindingForTest = LensFinding

type LensInvokedForTest = LensInvoked

type NodeStateWrittenForTest = NodeStateWritten

type RiskWrittenForTest = RiskWritten
