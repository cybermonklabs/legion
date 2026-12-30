//go:build testhooks

package access

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AsOfCallerRowForTest = AsOfCallerRow

var BrokerDecisionCallForTest = brokerDecisionCall

var BrokerDismissalCallForTest = brokerDismissalCall

var BrokerGrantsCallForTest = brokerGrantsCall

var BrokerMachineLoginsCallForTest = brokerMachineLoginsCall

var BrokerPendingCallForTest = brokerPendingCall

var BrokerRevokeGrantCallForTest = brokerRevokeGrantCall

var BrokerRevokeMachineLoginCallForTest = brokerRevokeMachineLoginCall

var BrokerRevokeSignInCallForTest = brokerRevokeSignInCall

var BrokerSignInsCallForTest = brokerSignInsCall

var EventLogRecordVisibilityForTest = eventLogRecordVisibility

var MarkPathIDHiddenForTest = markPathIDHidden

type MarkStaleV2ForTest = markStaleV2

type PersonNodesV2QueryForTest = personNodesV2Query

const SessionAnswersOldestForTest = sessionAnswersOldest

const WorkflowRecordTypesSQLForTest = workflowRecordTypesSQL

var WorkflowRecordVisibleSQLForTest = workflowRecordVisibleSQL
