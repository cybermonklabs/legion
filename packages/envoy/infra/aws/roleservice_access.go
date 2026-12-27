package aws

import (
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
)

// RoleServiceProjectAccessTailnetArgs describes a client-only node with its own authorized OAuth credential.
type RoleServiceProjectAccessTailnetArgs struct {
	Image           string             `pulumi:"image"`
	ClientSecretArn pulumi.StringInput `pulumi:"clientSecretArn"`
	Tags            []string           `pulumi:"tags"`
	Hostname        string             `pulumi:"hostname"`
}

func (a *RoleServiceProjectAccessTailnetArgs) Annotate(an infer.Annotator) {
	an.SetToken("aws", "RoleServiceProjectAccessTailnet")
}

func (a *RoleServiceArgs) publicProjectAccess() (bool, error) {
	public, err := rendering.ProjectAccessPublic(a.ProjectAccessMode, a.ProjectAccessUrl != nil, a.ProjectAccessAudience != nil,
		a.ProjectAccessSecurityGroupId != nil, a.ProjectAccessTailnet != nil)
	if err != nil || !public {
		return public, err
	}
	if err := rendering.CheckProjectAccessAudience(*a.ProjectAccessAudience); err != nil {
		return false, err
	}
	if a.NatsAudience == *a.ProjectAccessAudience {
		return false, core.InputErrorf("projectAccessAudience", "projectAccessAudience and natsAudience must differ: each writer requests a token for its own receiver")
	}
	if raw, ok := a.ProjectAccessUrl.(pulumi.String); ok {
		if err := rendering.CheckProjectAccessURL(string(raw)); err != nil {
			return false, err
		}
	}
	if t := a.ProjectAccessTailnet; t != nil {
		if err := rendering.CheckProjectAccessTailnet(t.Image, t.Hostname, t.Tags, t.ClientSecretArn != nil); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (a *RoleServiceArgs) projectAccessInputs() pulumi.StringMap {
	inputs := pulumi.StringMap{}
	if a.ProjectAccessUrl != nil {
		inputs["url"] = a.ProjectAccessUrl
	}
	if a.ProjectAccessSecurityGroupId != nil {
		inputs["securityGroup"] = a.ProjectAccessSecurityGroupId
	}
	if a.ProjectAccessTailnet != nil {
		inputs["secret"] = a.ProjectAccessTailnet.ClientSecretArn
	}
	return inputs
}

func (a *RoleServiceArgs) resolvedProjectAccess(v map[string]string) rendering.ProjectAccess {
	access := rendering.ProjectAccess{Mode: a.ProjectAccessMode, Audience: a.ProjectAccessAudience}
	if a.ProjectAccessUrl != nil {
		access.URL = new(v["url"])
	}
	if a.ProjectAccessSecurityGroupId != nil {
		access.SecurityGroupID = new(v["securityGroup"])
	}
	if t := a.ProjectAccessTailnet; t != nil {
		access.Tailnet = &rendering.Tailnet{Image: t.Image, Hostname: t.Hostname, Tags: t.Tags, SecretArn: v["secret"]}
	}
	return access
}

func checkRoleServiceRelease(image, brokerImage, brokerRevision, hubRevision, authConfig string) error {
	if brokerImage != image {
		return core.InputErrorf("brokerReleaseImage", "brokerReleaseImage must match image: the broker and provisioning task must run one release")
	}
	for _, input := range []struct{ name, value string }{
		{"brokerServiceRevision", brokerRevision}, {"hubServiceRevision", hubRevision}, {"hubAuthConfig", authConfig},
	} {
		if strings.TrimSpace(input.value) == "" {
			return core.InputErrorf(input.name, "%s must be nonempty; wire the corresponding broker or steady hub output", input.name)
		}
	}
	return nil
}
