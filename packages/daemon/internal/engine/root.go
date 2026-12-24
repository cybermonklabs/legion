package engine

// rootKind says which trees a task's work belongs to.
type rootKind uint8

const (
	rootTree rootKind = iota + 1
	rootAll
	rootNone
)

// Root is the tree root a task's work belongs to, whatever key it runs on. The engine counts the
// distinct roots of the tasks between the end of their handlers and the end of their commit
// (Series.TreeCommitsInFlight); a task of no tree is not counted. The zero Root is refused by
// Submit: every task says which root its work belongs to.
type Root struct {
	kind rootKind
	tree string
}

// TreeRoot is the root of one workflow tree, named by its root issue.
func TreeRoot(root string) Root { return Root{kind: rootTree, tree: root} }

// AllTrees is the root of every global-key task: its work may touch any tree, so it counts as one
// root that every other tree's work shares.
func AllTrees() Root { return Root{kind: rootAll} }

// NoTree is the root of work that belongs to no tree; it is not counted in flight.
func NoTree() Root { return Root{kind: rootNone} }

// RootOf is the root a task on k alone belongs to: Tree's root for a tree key, AllTrees for
// Global, NoTree for any other key.
func RootOf(k Key) Root {
	switch k.kind {
	case kindTree:
		return TreeRoot(k.a)
	case kindGlobal:
		return AllTrees()
	default:
		return NoTree()
	}
}

// valid reports whether r is a root one of the constructors made, with a name for a tree root.
func (r Root) valid() bool {
	switch r.kind {
	case rootTree:
		return r.tree != ""
	case rootAll, rootNone:
		return r.tree == ""
	default:
		return false
	}
}

// counted reports whether a task of r is counted among the tree commits in flight.
func (r Root) counted() bool { return r.kind == rootTree || r.kind == rootAll }

// String is the root's text form for logs: "tree/<root>", "all-trees" or "no-tree".
func (r Root) String() string {
	switch r.kind {
	case rootTree:
		return "tree/" + r.tree
	case rootAll:
		return "all-trees"
	case rootNone:
		return "no-tree"
	default:
		return ""
	}
}
