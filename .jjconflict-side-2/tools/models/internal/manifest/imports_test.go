package manifest

import (
	"strings"
	"testing"
)

// A Quint import from outside the model's directory must be named by an inputs entry, and so must
// each import of a named file; a commented-out import names nothing.
func TestQuintImportOutsideTheModelNeedsAnInput(t *testing.T) {
	f := newFixture(t)
	f.write(fixtureMain, strings.TrimSuffix(fixtureSource, "}\n")+"  import shared.* from \"../shared/shared\"\n}\n")
	f.write("tests/models/shared/shared.qnt", "module shared {\n  import deeper.* from \"./deeper\"\n}\n")
	f.write("tests/models/shared/deeper.qnt", "module deeper {}\n")
	f.refused("inputs", `tests/models/fixture/fixture.qnt imports "../shared/shared" from outside the model directory, and no inputs entry names tests/models/shared/shared.qnt`)
	f.model["inputs"] = []any{fields{"path": "tests/models/shared/shared.qnt", "depth": "ci", "use": "go-test-data"}}
	f.refused("inputs", `tests/models/shared/shared.qnt imports "./deeper" from outside the model directory, and no inputs entry names tests/models/shared/deeper.qnt`)
	f.model["inputs"] = append(f.model["inputs"].([]any), fields{"path": "tests/models/shared/deeper.qnt", "depth": "deep", "use": "go-test-data"})
	f.valid(1)
	f.model["inputs"] = []any{}
	f.write(fixtureMain, strings.TrimSuffix(fixtureSource, "}\n")+"  // import shared.* from \"../shared/shared\"\n}\n")
	f.valid(1)
}
