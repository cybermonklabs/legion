//go:build testhooks

package access

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type DispatchUserForTest = dispatchUser

type ListUsersResponseForTest = listUsersResponse

var ProjectListQueryForTest = projectListQuery
