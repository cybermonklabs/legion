package calls

import "slices"

func finished(names []string, read []replaced) []string {
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		return slices.ContainsFunc(read, func(each replaced) bool { return each.Session == name && each.finished() })
	})
}
