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

var MeOfForTest = MeOf

const WorkflowRecordTypesSQLForTest = workflowRecordTypesSQL

var WorkflowRecordVisibleSQLForTest = workflowRecordVisibleSQL
