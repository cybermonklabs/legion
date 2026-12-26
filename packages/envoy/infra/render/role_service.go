package render

import (
	"errors"
	"io"
	"strings"

	"github.com/sjawhar/envoy/infra/aws/rendering"
)

func roleServiceContainers(args []string, stdout, stderr io.Writer) int {
	c := newContainerFlags("role-service-containers",
		"--image <ref> --nats-url <url>... --nats-audience <aud> --authority-address <address> --region <r> --log-group <g>", stderr,
		append([]stringFlag{
			{"nats-audience", "natsAudience", "natsAudience: the audience the runtime's token writer asks STS for"},
			{"authority-address", "authorityAddress", "the runtime's generation authority address, with its own database user"},
		}, commonContainerFlags...),
		[]stringFlag{{"nats-url", "natsUrls", "natsUrls: one hub URL; give it once per URL"}})
	if code, stop := c.parse(args, "image", "nats-url", "nats-audience", "authority-address", "region", "log-group"); stop {
		return code
	}
	if strings.TrimSpace(c.get("image")) == "" || strings.ContainsAny(c.get("image"), "\r\n") {
		return c.s.refused("image", errors.New("image must be nonblank without line breaks"))
	}
	definitions, err := rendering.RoleServiceContainerDefinitions(rendering.RoleService{
		Image: c.get("image"), Audience: c.get("nats-audience"), NatsURLs: *c.lists["nats-url"],
		AuthorityAddress: c.get("authority-address"), Region: c.get("region"), LogGroup: c.get("log-group"),
	})
	if err != nil {
		return c.s.refusedInput(err)
	}
	return c.print(stdout, definitions)
}
