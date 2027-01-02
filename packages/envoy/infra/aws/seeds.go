package aws

import (
	"fmt"
	"reflect"
	"regexp"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
)

var inputType = reflect.TypeFor[pulumi.Input]()

var natsSeedSecretArnShape = regexp.MustCompile(`^arn:aws(?:-[a-z0-9-]+)?:secretsmanager:[a-z0-9-]+:[0-9]{12}:secret:[A-Za-z0-9/_+=.@-]+-[A-Za-z0-9]{6}$`)

func refuseSeededName(typ, name string) error {
	if bus.HoldsSeed(name) {
		return fmt.Errorf("%s: %w", typ, core.SeedRefusal("the component's name"))
	}
	return nil
}

func seededPlainInput(args any) error {
	return core.RefuseSeededPlainInputs(args, inputType)
}

func refuseSeedInputs(args any, component string) {
	_ = core.WrapSeedInputs(args, component, false)
}
