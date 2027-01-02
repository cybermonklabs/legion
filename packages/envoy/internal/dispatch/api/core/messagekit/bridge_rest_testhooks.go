//go:build testhooks

package messagekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func NewOpenApprovalRequestForTest(f OpenApprovalRequestFieldsForTest) *OpenApprovalRequest {
	return &OpenApprovalRequest{author: f.Author, id: f.Id, waitingOn: f.WaitingOn}
}

var OpenApprovalAsksAtCutStatementForTest = openApprovalAsksAtCutStatement

var OpenApprovalAsksStatementForTest = openApprovalAsksStatement

func OpenApprovalRequestDocumentsForTest(v *OpenApprovalRequest) *[]model.AskApprovalDocument {
	return &v.documents
}

func OpenApprovalRequestDocumentsUnknownForTest(v *OpenApprovalRequest) bool {
	return v.documentsUnknown
}

type OpenApprovalRequestFieldsForTest struct {
	Author    model.Actor
	Id        string
	WaitingOn string
}

type OpenApprovalRequestForTest = OpenApprovalRequest

func OpenApprovalRequestIdForTest(v *OpenApprovalRequest) string { return v.id }

func OpenApprovalRequestWaitingOnForTest(v *OpenApprovalRequest) string { return v.waitingOn }

var ScanOpenApprovalRequestsForTest = scanOpenApprovalRequests
