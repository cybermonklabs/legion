package ordertest

import "slices"

func EveryOrder[T any](items []T, f func([]T)) {
	var permute func(k int)
	permute = func(k int) {
		if k == len(items) {
			f(slices.Clone(items))
			return
		}
		for i := k; i < len(items); i++ {
			items[k], items[i] = items[i], items[k]
			permute(k + 1)
			items[k], items[i] = items[i], items[k]
		}
	}
	permute(0)
}
