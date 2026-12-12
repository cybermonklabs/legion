package engine

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// keyKind is the kind of a key: the first segment of its String form.
type keyKind uint8

const (
	kindGlobal keyKind = iota + 1
	kindTree
	kindAdmission
	kindProject
	kindPodRounds
	kindBase
	kindGroup
	kindForeign
)

// kindSpec is a kind's String prefix and the number of id parts its keys carry.
type kindSpec struct {
	kind  keyKind
	name  string
	parts int
}

var keyKinds = [...]kindSpec{
	{kindGlobal, "global", 0},
	{kindTree, "tree", 1},
	{kindAdmission, "admission", 1},
	{kindProject, "project", 1},
	{kindPodRounds, "podrounds", 1},
	{kindBase, "base", 2},
	{kindGroup, "group", 2},
	{kindForeign, "foreign", 1},
}

// Key names what a task holds while it runs: at most one task runs on a key at a time. A key is
// a kind and up to two id parts; its String form is the kind, then each part url.PathEscape'd,
// joined by '/', so a '/' inside a part (a branch name) never splits it. Keys sort by String:
// a multi-key task takes its keys' database locks in that order.
type Key struct {
	kind keyKind
	a, b string
}

// Global is the one key every task of the global serializer takes: its database lock is the fact
// lock (pg.KeyApplyFact), so a site that still takes that lock directly waits for the key too. A
// task on Global holds no other key.
func Global() Key { return Key{kind: kindGlobal} }

// Tree is the key of a workflow tree, named by its root issue.
func Tree(root string) Key { return Key{kind: kindTree, a: root} }

// Admission is the key of a project's admission.
func Admission(project string) Key { return Key{kind: kindAdmission, a: project} }

// Project is the key of a project's own state.
func Project(project string) Key { return Key{kind: kindProject, a: project} }

// PodRounds is the key of a project's pod rounds.
func PodRounds(project string) Key { return Key{kind: kindPodRounds, a: project} }

// Base is the key of a repository's base branch.
func Base(repo, branch string) Key { return Key{kind: kindBase, a: repo, b: branch} }

// Group is the key of a repository's merge group at one commit.
func Group(repo, sha string) Key { return Key{kind: kindGroup, a: repo, b: sha} }

// Foreign is the key of an issue of another project.
func Foreign(issue string) Key { return Key{kind: kindForeign, a: issue} }

// String is the key's text form: its kind, then each id part path-escaped, joined by '/'. The
// zero Key's is "".
func (k Key) String() string {
	spec, ok := specOf(k.kind)
	if !ok {
		return ""
	}
	switch spec.parts {
	case 0:
		return spec.name
	case 1:
		return spec.name + "/" + url.PathEscape(k.a)
	default:
		return spec.name + "/" + url.PathEscape(k.a) + "/" + url.PathEscape(k.b)
	}
}

// valid reports whether k is a key one of the constructors made with a non-empty id for each part
// its kind carries. The zero Key is not valid.
func (k Key) valid() bool {
	spec, ok := specOf(k.kind)
	if !ok {
		return false
	}
	switch spec.parts {
	case 0:
		return k.a == "" && k.b == ""
	case 1:
		return k.a != "" && k.b == ""
	default:
		return k.a != "" && k.b != ""
	}
}

func specOf(kind keyKind) (kindSpec, bool) {
	for _, spec := range keyKinds {
		if spec.kind == kind {
			return spec, true
		}
	}
	return kindSpec{}, false
}

// ParseKey inverts String. It refuses a text that is not exactly some key's String form: an
// unknown kind, a missing or extra part, an empty part, or an escape String would not write.
func ParseKey(s string) (Key, error) {
	name, rest, cut := strings.Cut(s, "/")
	for _, spec := range keyKinds {
		if spec.name != name {
			continue
		}
		var parts []string
		if cut {
			parts = strings.Split(rest, "/")
		}
		if len(parts) != spec.parts {
			return Key{}, fmt.Errorf("engine: key %q: a %s key has %d id parts, not %d", s, name, spec.parts, len(parts))
		}
		k := Key{kind: spec.kind}
		for i, part := range parts {
			id, err := url.PathUnescape(part)
			if err != nil {
				return Key{}, fmt.Errorf("engine: key %q: %w", s, err)
			}
			if i == 0 {
				k.a = id
			} else {
				k.b = id
			}
		}
		if !k.valid() || k.String() != s {
			return Key{}, fmt.Errorf("engine: key %q is not the text form of any key", s)
		}
		return k, nil
	}
	return Key{}, fmt.Errorf("engine: key %q has no known kind", s)
}

// lockOrder is keys sorted by String, each key once: the order a task takes its keys' locks in.
func lockOrder(keys []Key) []Key {
	sorted := slices.Clone(keys)
	slices.SortFunc(sorted, func(x, y Key) int { return strings.Compare(x.String(), y.String()) })
	return slices.Compact(sorted)
}
