package legion

import (
    "net/http"

    "github.com/danielgtaylor/huma/v2"
    wire "github.com/sjawhar/envoy/dispatchwire/legion"
    "github.com/sjawhar/envoy/internal/dispatch/api/apicode"
    "github.com/sjawhar/envoy/internal/dispatch/model"
    "github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var RoleHolders = routing.Declare(Operations, routing.Operation[RoleHoldersInput, RoleHoldersAnswer]{
    Huma: huma.Operation{
        Method: http.MethodPut,
        Path: "/issues/{key}/role-holders",
        Description: "Replace the whole set of sessions holding roles of this issue, including each claim and whether it works its step. Two sessions may hold the same role. A pair that remains keeps its recorded_at. A change of the one-session-per-role fold appends one quiet issue.role_holders_changed event; repeating the stored set writes nothing. The caller is the issue project's daemon or another project's proven daemon with legion-status. A project with proven_sessions requires a proven daemon publication.",
    },
    Policy: routing.Policy{
        Versions: routing.OnlyInternal,
        Internal: routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon}},
        Caller: routing.Caller{Kind: routing.CallerRoleHolderDaemon},
        Sight: routing.SightPath,
        FullMembersOnly: true,
        Resource: "role-holder-session-set", Kind: routing.KindSingleton,
        Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
        Refusals: []apicode.Refusal{
            {Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
            {Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
            {Condition: apicode.RoleHolderNotTheDaemon, Code: apicode.RoleHolderForbidden},
            {Condition: apicode.RoleHoldersInvalid, Code: apicode.InvalidRoleHolder},
            {Condition: apicode.RoleHolderSessionUnproven, Code: apicode.RoleHolderNotProven},
        },
    },
})

type RoleHoldersInput struct {
    routing.Chain
    Key string `path:"key"`
    Body IssueRoleHolderSetInput
}

type IssueRoleHolderSetInput struct {
    Holders *[]wire.IssueRoleHolderSetEntry `json:"holders" required:"true"`
    Actor *model.Actor `json:"actor"`
}

type RoleHoldersAnswer struct { Body wire.IssueRoleHolderSet }
