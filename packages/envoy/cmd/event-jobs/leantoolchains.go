package main

import "path/filepath"

type leanToolchain struct {
	Pin string
	Dir string
}

func leanToolchainFor(pin string) (leanToolchain, bool) {
	var release string
	switch pin {
	case "theorem-labs/lean4:v4.36-r24-2a14131aee":
		release = "v4.36-machcsl-r24"
	case "theorem-labs/lean4:v4.36-r26-507b0038b9":
		release = "v4.36-machcsl-r26"
	default:
		return leanToolchain{}, false
	}
	return leanToolchain{Pin: pin, Dir: filepath.Join("/opt/lean", release)}, true
}

func (t leanToolchain) executable(name string) string {
	return filepath.Join(t.Dir, "bin", name)
}
