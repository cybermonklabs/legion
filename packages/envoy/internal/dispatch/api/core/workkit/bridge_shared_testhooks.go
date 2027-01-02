//go:build testhooks

package workkit

import (
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const CloseOutcomeClosedForTest = closeOutcomeClosed

const CloseOutcomeRefusedForTest = closeOutcomeRefused

type ComponentsInputForTest = ComponentsInput

var ErrReportStaleForTest = ErrReportStale

type IssueCloseRecordForTest = IssueCloseRecord

type IssueDesignGateForTest = IssueDesignGate

var LegionDaemonSessionOfForTest = LegionDaemonSessionOf

var LegionManagedStatusForTest = LegionManagedStatus

func NewRuleCallerForTest(f RuleCallerFieldsForTest) *RuleCaller {
	return &RuleCaller{Actor: f.Actor, Broker: f.Broker, Credential: f.Credential, Human: f.Human, Viewer: f.Viewer}
}

const OptionIncludeChildrenForTest = OptionIncludeChildren

var ParentStatusRuleActorForTest = ParentStatusRuleActor

var ParseIssueRepoForTest = ParseIssueRepo

func RosterCacheMuForTest(v *RosterCache) *sync.Mutex { return &v.Mu }

func RosterCacheSilenceTTLForTest(v *RosterCache) *time.Duration { return &v.SilenceTTL }

func RosterCacheTimeoutForTest(v *RosterCache) *time.Duration { return &v.Timeout }

func RosterCacheTtlForTest(v *RosterCache) *time.Duration { return &v.Ttl }

const RouteRosterQueryForTest = RouteRosterQuery

func RuleCallerCredentialForTest(v *RuleCaller) *model.Credential { return v.Credential }

type RuleCallerFieldsForTest struct {
	Actor      model.Actor
	Broker     bool
	Credential *model.Credential
	Human      bool
	Viewer     model.Viewer
}

type RuleCallerForTest = RuleCaller

var RuleCallerWithViewerForTest = RuleCaller.WithViewer

var StringPointersEqualForTest = StringPointersEqual
