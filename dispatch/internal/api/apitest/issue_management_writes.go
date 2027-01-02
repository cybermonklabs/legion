//go:build testhooks

package apitest

import (
	"slices"
)

type ManagementWriter struct {
	Name    string
	As      LegionCredential
	Allowed bool
}

const (
	ImplementerOfTheRoot   = "ses-implementer-of-the-root"
	TaskHolderOfTheChild   = "ses-task-holder-of-the-child"
	ArchitectOfAnotherTree = "ses-architect-of-another-tree"
)

type ManagedTree struct {
	Root, Child, Sibling, Other string
}

func (tree ManagedTree) Keys() []string {
	return slices.DeleteFunc([]string{tree.Root, tree.Child, tree.Sibling, tree.Other}, func(key string) bool { return key == "" })
}

type TreeShape struct {
	Child           string
	Whole           bool
	SharedArchitect bool
}

var (
	RootOnly     = TreeShape{}
	WorkingChild = TreeShape{Child: "in_progress"}
	ClosedChild  = TreeShape{Child: "done"}
	WholeTree    = TreeShape{Child: "in_progress", Whole: true}
)

func ManagedChild(tree ManagedTree) string { return tree.Child }

func ManagedRoot(tree ManagedTree) string { return tree.Root }
