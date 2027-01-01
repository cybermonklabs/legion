//go:build testhooks

package requestkit

func beforeMisnamedAbsentReport(route, problem string) {
	panic("dispatch: the past-time answer of " + route + " is wrong: " + problem)
}
