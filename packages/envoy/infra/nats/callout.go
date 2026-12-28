package nats

import (
	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
)

type AuthCalloutArgs struct {
	Issuer      string `pulumi:"issuer"`
	XKey        string `pulumi:"xkey"`
	ServiceUser string `pulumi:"serviceUser"`
}

func (c *AuthCalloutArgs) Annotate(an infer.Annotator) { an.SetToken("nats", "AuthCallout") }

func (c *AuthCalloutArgs) Core() *core.AuthCallout {
	if c == nil {
		return nil
	}
	return &core.AuthCallout{Issuer: c.Issuer, XKey: c.XKey, ServiceUser: c.ServiceUser}
}
