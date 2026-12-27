package render

import (
	"errors"
	"io"
	"strings"

	"github.com/sjawhar/envoy/infra/aws/rendering"
)

func roleServiceContainers(args []string, stdout, stderr io.Writer) int {
	c := newContainerFlags("role-service-containers",
		"--image <ref> --nats-url <url>... --nats-audience <aud> --authority-address <address> --region <r> --log-group <g> [--project-access-mode public|named-only] [flags]", stderr,
		append([]stringFlag{
			{"nats-audience", "natsAudience", "natsAudience: the audience the runtime's token writer asks STS for"},
			{"authority-address", "authorityAddress", "the runtime's generation authority address, with its own database user"},
			{"project-access-mode", "projectAccessMode", "public (default when omitted) or named-only"},
			{"project-access-url", "projectAccessUrl", "the independently known HTTPS Dispatch base URL"},
			{"project-access-audience", "projectAccessAudience", "the separate Dispatch writer's audience, envoy-dispatch"},
			{"project-access-security-group-id", "projectAccessSecurityGroupId", "the HTTPS front door's security group; exclusive with project-access-tailnet flags"},
			{"project-access-tailnet-image", "projectAccessTailnet.image", "the client-only Tailscale image, pinned by digest"},
			{"project-access-tailnet-client-secret-arn", "projectAccessTailnet.clientSecretArn", "this client's own auth_keys OAuth credential ARN"},
			{"project-access-tailnet-hostname", "projectAccessTailnet.hostname", "the Tailscale client's hostname"},
		}, commonContainerFlags...),
		[]stringFlag{
			{"nats-url", "natsUrls", "natsUrls: one hub URL; give it once per URL"},
			{"project-access-tailnet-tag", "projectAccessTailnet.tags", "one authorized client tag; repeat for more tags"},
		})
	c.s.flags["projectAccessTailnet"] = "project-access-tailnet-image"
	if code, stop := c.parse(args, "image", "nats-url", "nats-audience", "authority-address", "region", "log-group"); stop {
		return code
	}
	if strings.TrimSpace(c.get("image")) == "" || strings.ContainsAny(c.get("image"), "\r\n") {
		return c.s.refused("image", errors.New("image must be nonblank without line breaks"))
	}
	access := rendering.ProjectAccess{}
	for _, item := range []struct {
		flag   string
		target **string
	}{
		{"project-access-mode", &access.Mode}, {"project-access-url", &access.URL},
		{"project-access-audience", &access.Audience}, {"project-access-security-group-id", &access.SecurityGroupID},
	} {
		if c.given[item.flag] {
			*item.target = c.values[item.flag]
		}
	}
	if c.given["project-access-tailnet-image"] || c.given["project-access-tailnet-client-secret-arn"] || c.given["project-access-tailnet-hostname"] || c.given["project-access-tailnet-tag"] {
		access.Tailnet = &rendering.Tailnet{
			Image: c.get("project-access-tailnet-image"), SecretArn: c.get("project-access-tailnet-client-secret-arn"),
			Hostname: c.get("project-access-tailnet-hostname"), Tags: *c.lists["project-access-tailnet-tag"],
		}
	}
	definitions, err := rendering.RoleServiceContainerDefinitions(rendering.RoleService{
		Image: c.get("image"), Audience: c.get("nats-audience"), NatsURLs: *c.lists["nats-url"],
		AuthorityAddress: c.get("authority-address"), Region: c.get("region"), LogGroup: c.get("log-group"),
		ProjectAccess: access,
	})
	if err != nil {
		return c.s.refusedInput(err)
	}
	return c.print(stdout, definitions)
}
