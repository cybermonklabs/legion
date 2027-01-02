package nats

import (
	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

type RulesArgs struct {
	Allow []string `pulumi:"allow" json:"allow"`
	Deny  []string `pulumi:"deny,optional" json:"deny"`
}

func (r *RulesArgs) Annotate(an infer.Annotator) { an.SetToken("nats", "Rules") }

func (r *RulesArgs) Core() *core.Rules {
	if r == nil {
		return nil
	}
	return &core.Rules{Allow: r.Allow, Deny: r.Deny}
}
