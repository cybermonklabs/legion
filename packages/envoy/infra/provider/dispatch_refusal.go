package provider

import (
	"context"
	"fmt"

	p "github.com/pulumi/pulumi-go-provider"

	"github.com/sjawhar/envoy/internal/bus"
)

const awsDispatchType = "envoy-infra:aws:Dispatch"

// Plugin is the provider the envoy-infra plugin serves: New's, except that aws:Dispatch refuses
// before it registers anything, at preview as at update. Dispatch's search needs the Postgres
// extension pg_textsearch, which neither Aurora nor RDS offers, so on AWS every Dispatch this
// component deployed would fail its first migration, whichever database server it named.
func Plugin() (p.Provider, error) {
	prov, err := New()
	if err != nil {
		return p.Provider{}, err
	}
	return refuseAWSDispatch(prov), nil
}

func refuseAWSDispatch(prov p.Provider) p.Provider {
	construct := prov.Construct
	prov.Construct = func(ctx context.Context, req p.ConstructRequest) (p.ConstructResponse, error) {
		if string(req.Urn.Type()) != awsDispatchType {
			return construct(ctx, req)
		}
		subject := awsDispatchType
		if name := req.Urn.Name(); !bus.HoldsSeed(name) {
			subject += " " + name
		}
		return p.ConstructResponse{}, fmt.Errorf("%s: refused: Dispatch's search needs the Postgres extension pg_textsearch, "+
			"which neither Aurora nor RDS offers, so the Dispatch this component would deploy fails its first migration; "+
			"it registers nothing", subject)
	}
	return prov
}
