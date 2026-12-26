package nats

import (
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
)

// ProtectedConsumersArgs names the complete project and listener inventory whose consumers are protected.
type ProtectedConsumersArgs struct {
	Projects           []string `pulumi:"projects"`
	ListenerMachineIDs []string `pulumi:"listenerMachineIds"`
}

func (p *ProtectedConsumersArgs) Annotate(a infer.Annotator) {
	a.SetToken("nats", "ProtectedConsumers")
}

// Resolve validates the configured inventory; an absent input leaves consumer policy unchanged.
func (p *ProtectedConsumersArgs) Resolve() (*natsgrant.ProtectedConsumers, error) {
	if p == nil {
		return nil, nil
	}
	pc, err := natsgrant.NewProtectedConsumers(p.Projects, p.ListenerMachineIDs)
	if err != nil {
		input := "protectedConsumers"
		switch {
		case strings.HasPrefix(err.Error(), "projects:"):
			input += ".projects"
		case strings.HasPrefix(err.Error(), "listenerMachineIds:"):
			input += ".listenerMachineIds"
		}
		return nil, core.InputErrorf(input, "protectedConsumers.%w", err)
	}
	return pc, nil
}
