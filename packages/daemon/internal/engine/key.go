package engine

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
)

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
	kindIssue
)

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
	{kindIssue, "issue", 1},
}

type Key struct {
	kind keyKind
	a, b string
}

func Global() Key { return Key{kind: kindGlobal} }

func Tree(root string) Key { return Key{kind: kindTree, a: root} }

func Issue(issue string) Key { return Key{kind: kindIssue, a: issue} }

func Admission(project string) Key { return Key{kind: kindAdmission, a: project} }

func Project(project string) Key { return Key{kind: kindProject, a: project} }

func PodRounds(project string) Key { return Key{kind: kindPodRounds, a: project} }

func Base(repo, branch string) Key { return Key{kind: kindBase, a: repo, b: branch} }

func Group(repo, sha string) Key { return Key{kind: kindGroup, a: repo, b: sha} }

func Foreign(issue string) Key { return Key{kind: kindForeign, a: issue} }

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

func lockOrder(keys []Key) []Key {
	sorted := slices.Clone(keys)
	slices.SortFunc(sorted, func(x, y Key) int { return strings.Compare(x.String(), y.String()) })
	return slices.Compact(sorted)
}
