//go:build testhooks

package api

func beforeMisnamedAbsentReport(route, problem string) {
	panic("dispatch: the past-time answer of " + route + " is wrong: " + problem)
}
