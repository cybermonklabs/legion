package gcp

import (
	"fmt"

	"github.com/pulumi/pulumi-go-provider/infer"
)

type ProtectedConsumersArgs struct {
	Projects           []string `pulumi:"projects"`
	ListenerMachineIDs []string `pulumi:"listenerMachineIds"`
}

func (p *ProtectedConsumersArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ProtectedConsumers")
}

func protectedConsumersSeedFields(p *ProtectedConsumersArgs) []struct{ path, value string } {
	if p == nil {
		return nil
	}
	fields := make([]struct{ path, value string }, 0, len(p.Projects)+len(p.ListenerMachineIDs))
	for i, project := range p.Projects {
		fields = append(fields, struct{ path, value string }{fmt.Sprintf("protectedConsumers.projects[%d]", i), project})
	}
	for i, machine := range p.ListenerMachineIDs {
		fields = append(fields, struct{ path, value string }{fmt.Sprintf("protectedConsumers.listenerMachineIds[%d]", i), machine})
	}
	return fields
}
