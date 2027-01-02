package access

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var (
	accessInputRefusal      = apicode.Refusal{Condition: apicode.AccessInputInvalid, Code: apicode.ProjectAccessInput}
	accessNotOwnedRefusal   = apicode.Refusal{Condition: apicode.AccessNotOwned, Code: apicode.ProjectOwnerRequired}
	accessOwnerRefusal      = apicode.Refusal{Condition: apicode.AccessOwnerNotAllowed, Code: apicode.OwnerNotAllowed}
	defaultAssigneeRefusal  = apicode.Refusal{Condition: apicode.DefaultAssigneeNotOwner, Code: apicode.AssigneeNotAllowed}
	accessListFullRefusal   = apicode.Refusal{Condition: apicode.AccessListAtCapacity, Code: apicode.AccessListFull}
	privateSwitchRefusal    = apicode.Refusal{Condition: apicode.PrivateSwitchOff, Code: apicode.PrivateSwitchUnavailable}
	daemonPersonRefusal     = apicode.Refusal{Condition: apicode.DaemonPersonLeftOut, Code: apicode.DaemonPersonNotListed}
	privateListRefusal      = apicode.Refusal{Condition: apicode.PrivateListPending, Code: apicode.PrivateListBehind}
	privateStoreRefusal     = apicode.Refusal{Condition: apicode.PrivateStorePending, Code: apicode.PrivateStoreBehind}
	privateNeitherRefusal   = apicode.Refusal{Condition: apicode.PrivateListAndStorePending, Code: apicode.PrivateListAndStoreBehind}
	restrictedMemberRefusal = apicode.Refusal{Condition: apicode.RestrictedMemberOff, Code: apicode.RestrictedMemberUnavailable}
	approvalInFlightRefusal = apicode.Refusal{Condition: apicode.MachineApprovalPending, Code: apicode.MachineLoginApprovalInFlight}
	adminRequiredRefusal    = apicode.Refusal{Condition: apicode.AdminMissing, Code: apicode.AdminRequired}
	memberInputRefusal      = apicode.Refusal{Condition: apicode.MemberInputInvalid, Code: apicode.MemberInput}
	memberUnknownRefusal    = apicode.Refusal{Condition: apicode.MemberUnknown, Code: apicode.MemberNotFound}
	memberOwnsRefusal       = apicode.Refusal{Condition: apicode.MemberStillOwns, Code: apicode.MemberOwns}

	accessPersonMissingRefusal = apicode.Refusal{Condition: apicode.AccessPersonMissing, Code: apicode.InvalidQuery}
	tokenProjectsRefusal       = apicode.Refusal{Condition: apicode.TokenProjectsInvalid, Code: apicode.TokenProjectsInput}
	tokenProjectsMissing       = apicode.Refusal{Condition: apicode.TokenProjectsMissing, Code: apicode.ProjectsRequired}
)

func projectAccessWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, accessNotOwnedRefusal, accessInputRefusal}, more...)
}

var (
	AccessAccountRefusal = apicode.Refusal{Condition: apicode.AccessAccountMissing, Code: apicode.AccessAccountRequired}
)
