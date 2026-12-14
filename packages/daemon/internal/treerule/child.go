package treerule

// TodoStatus is the Dispatch status that hands an issue's work to Legion.
const TodoStatus = "todo"

// Child is a recorded member of a tree, as its record stands before a Dispatch observation of it.
type Child struct {
	// Root is whether the record roots a tree of its own.
	Root bool
	// Status, HandedOver and Parent are what the record last took of Dispatch: the status, whether
	// the legion label was on the issue, and its parent, "" for none.
	Status     string
	HandedOver bool
	Parent     string
}

// Shown is what one Dispatch observation shows of the issue.
type Shown struct {
	Status     string
	HandedOver bool
	Parent     string
}

// ChildEffects is what an observation of a recorded member asks admission to do.
type ChildEffects struct {
	// AdmitAsRoot re-admits the member as the root of a tree of its own.
	AdmitAsRoot bool
}

// ShownAsRoot says whether Dispatch shows the issue as a root: it has no parent. A child a person
// or the controller unlinked or detached is such an issue.
func ShownAsRoot(shown Shown) bool { return shown.Parent == "" }

// handed says whether the issue stands as a root handed to Legion: todo, labelled and parentless.
func handed(status string, label bool, parent string) bool {
	return status == TodoStatus && label && parent == ""
}

// ObserveChild is the step of a Dispatch observation of a recorded member that is not a root. It is
// admitted as a root of its own when Dispatch shows it as a root handed to Legion — todo, labelled
// and with no parent — and its record did not already show all three, so a later edit of an issue
// that was handed over already moves nothing. A member Dispatch shows under a parent is never
// admitted as a root, whatever its tree.
func ObserveChild(child Child, shown Shown) (Child, ChildEffects) {
	admit := !child.Root && handed(shown.Status, shown.HandedOver, shown.Parent) && !handed(child.Status, child.HandedOver, child.Parent)
	return Child{Root: child.Root || admit, Status: shown.Status, HandedOver: shown.HandedOver, Parent: shown.Parent},
		ChildEffects{AdmitAsRoot: admit}
}
