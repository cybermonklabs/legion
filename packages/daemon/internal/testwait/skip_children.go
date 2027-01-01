package testwait

import shared "github.com/cybermonklabs/legion/packages/envoy/testwait"

func SkipChildTests(names ...string) { shared.SkipChildTests(names...) }
