package core

import (
	"fmt"
	"slices"
	"strings"
)

const childrenWaitClause = ", while these Dispatch children of %s were open: "

// ChildrenWaitReason says why the start of parent is held: its cause, and children, the children of parent that were open
// then, each written "KEY (status)" and joined by ", ". With no child it is the cause alone.
func ChildrenWaitReason(parent, cause, children string) string {
	if children == "" {
		return cause
	}
	return cause + fmt.Sprintf(childrenWaitClause, parent) + children
}

// WithoutWaitedChild is a reason that ChildrenWaitReason wrote for parent, without the child of that key.
func WithoutWaitedChild(reason, parent, child string) string {
	clause := fmt.Sprintf(childrenWaitClause, parent)
	at := strings.LastIndex(reason, clause)
	if at < 0 {
		return reason
	}
	children := slices.DeleteFunc(strings.Split(reason[at+len(clause):], ", "), func(named string) bool {
		return strings.HasPrefix(named, child+" (")
	})
	return ChildrenWaitReason(parent, reason[:at], strings.Join(children, ", "))
}
