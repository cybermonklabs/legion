//go:build testhooks

package access

import "github.com/sjawhar/envoy/dispatchops/projects"

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AgentStateRowForTest = agentStateRow

type DispatchUserForTest = dispatchUser

type IssueEventPageErrorV2ForTest = issueEventPageErrorV2

type ListUsersResponseForTest = listUsersResponse

type ProjectDefaultAssigneeForTest = projectDefaultAssignee

type ProjectGatedStepsForTest = projectGatedSteps

var ProjectListQueryForTest = projectListQuery

type ProjectV2ForTest = projects.ProjectV2

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CreateAgentTokenResponseForTest = CreateAgentTokenResponse

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
