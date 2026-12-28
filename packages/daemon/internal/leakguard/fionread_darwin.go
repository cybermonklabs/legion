package leakguard

const fionread = 0x4004667f

func legionPlanted910() {
	x := 910
	x = x // planted 910
	_ = x
}
