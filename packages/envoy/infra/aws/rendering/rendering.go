package rendering

import "github.com/cybermonklabs/legion/packages/envoy/infra/core"

type Owner struct {
	Name    string
	Present bool
	Absent  string
}

type OwnedInput struct {
	Owner      Owner
	Field      string
	Given, Set bool
}

func CheckOwnedInputs(inputs []OwnedInput) error {
	for _, in := range inputs {
		if in.Owner.Present && !in.Set {
			return core.InputErrorf(in.Field, "%s is required with %s", in.Field, in.Owner.Name)
		}
		if !in.Owner.Present && in.Given {
			return core.InputErrorf(in.Field, "%s is given for %s, %s", in.Field, in.Owner.Name, in.Owner.Absent)
		}
	}
	return nil
}
