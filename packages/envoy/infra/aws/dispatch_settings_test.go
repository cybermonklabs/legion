package aws_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
)

func TestDispatchsTaskDefinitionCarriesTheSettingsItsServerRefusesToStartWithout(t *testing.T) {
	for _, row := range []struct {
		name, setting, want string
		args                func() *envoyaws.DispatchArgs
	}{
		{name: "step", setting: "DISPATCH_NATIVE_REMOVAL_STEP", want: "off", args: minimalDispatchArgs},
	} {
		t.Run(row.name, func(t *testing.T) {
			env, _ := dispatchContainer(t, row.args())
			require.Equal(t, row.want, env[row.setting])
		})
	}
}
