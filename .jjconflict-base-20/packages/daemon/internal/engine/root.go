package engine

type rootKind uint8

const (
	rootTree rootKind = iota + 1
	rootAll
	rootNone
)

type Root struct {
	kind rootKind
	tree string
}

func TreeRoot(root string) Root { return Root{kind: rootTree, tree: root} }

func AllTrees() Root { return Root{kind: rootAll} }

func NoTree() Root { return Root{kind: rootNone} }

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

func (r Root) counted() bool { return r.kind == rootTree || r.kind == rootAll }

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
