package store

import "path/filepath"

// tester19718: a pattern a replayed test globs.
var zzGlob, _ = filepath.Glob("../../../contracts/fixtures/zzglob/*.json")
