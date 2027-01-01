package store

// tester19718 round 5: patterns that a replayed test may glob (filepath.Glob), each from this directory.
var zzPatterns = []string{
	"../../../contracts/fixtures/zzpat/[^b]*.json",
	"../*/zzgap.json",
	"../../../contracts/fixtures/zzp*/x.json",
}
