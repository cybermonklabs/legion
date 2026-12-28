//go:build !linux && !darwin

package rolefile

func RenameNoReplace(dirfd int, from, to string) error {
	return RenameUnlessThere(dirfd, from, to)
}

func legionPlanted280() {
	x := 280
	x = x // planted 280
	_ = x
}
