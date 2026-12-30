package core

import "slices"

var dispatchRoles = []string{"dispatch_app", "dispatch_open", "dispatch_row_limited", "dispatch_reader"}

// RefuseDispatchRoleAsLogin refuses a login for Dispatch that has the name of a role its
// migrations use. That login would own the tables, and Dispatch refuses to run requests as a role
// that owns one.
func RefuseDispatchRoleAsLogin(input, login string) error {
	if !slices.Contains(dispatchRoles, login) {
		return nil
	}
	return InputErrorf(input, "%s %q is a role that Dispatch's migrations use, and the login that owns the tables cannot be that role: give Dispatch a login of another name", input, login)
}
