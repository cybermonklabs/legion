package aws

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
	"github.com/sjawhar/envoy/infra/core"
)

var (
	natsPinnedImage = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:-]*@sha256:[0-9a-f]{64}$`)
	natsDNSLabel    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	natsServiceName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,248}$`)
)

func checkNatsImage(input, image string) error {
	if !natsPinnedImage.MatchString(image) {
		return core.InputErrorf(input, "%s must be pinned as <name>@sha256:<64 lowercase hex digits>", input)
	}
	return nil
}

// DefaultNatsImage is the server of a hub whose natsImage is unset.
const DefaultNatsImage = "mirror.gcr.io/library/nats:2.15.4-alpine@sha256:fa092d225d8f01cf6a2e8dd0cb51f2dc9457a4cabc47996c18eb1c0bd79aa523"

func (args *NatsServiceArgs) natsImage() string { return cmp.Or(args.NatsImage, DefaultNatsImage) }

const defaultClusterFileStoreGb = 9

const validatedClusterName = "envoy-nats"

func natsFileStoreGb(args *NatsServiceArgs) int {
	switch {
	case args.MaxFileStoreGb != nil:
		return *args.MaxFileStoreGb
	case orInt(args.NatsReplicas, 3) == 1:
		return 0
	}
	return defaultClusterFileStoreGb
}

func resolveNatsCapacity(args *NatsServiceArgs, name string) (int, int, string, string, error) {
	replicas := orInt(args.NatsReplicas, 3)
	if replicas > 1 {
		if endpoint := cmp.Or(args.CloudMapServiceName, name); len(endpoint) > 61 || !natsDNSLabel.MatchString(endpoint) {
			return 0, 0, "", "", core.InputErrorf("cloudMapServiceName", "cluster members need a Cloud Map DNS label of at most 61 characters so peer labels can append an ordinal")
		}
		if len(args.TailnetHostname) > 61 || !natsDNSLabel.MatchString(args.TailnetHostname) {
			return 0, 0, "", "", core.InputErrorf("tailnetHostname", "cluster members need a Tailscale DNS label of at most 61 characters so peer labels can append an ordinal")
		}
	}
	if !natsServiceName.MatchString(name) || !natsServiceName.MatchString(cmp.Or(args.Family, name)) {
		return 0, 0, "", "", core.InputErrorf("family", "the component name and family must produce valid ECS service names and task families")
	}
	storeGb := natsFileStoreGb(args)
	memory := cmp.Or(args.Memory, "2048")
	memoryMiB, err := natsTaskMemoryMiB(memory)
	if err != nil {
		return 0, 0, "", "", err
	}
	return replicas, storeGb, memory, fmt.Sprintf("%dMiB", 4*(memoryMiB-128)/5), nil
}

func natsTaskMemoryMiB(memory string) (int, error) {
	fields := strings.Fields(memory)
	if len(fields) == 1 || len(fields) == 2 {
		value, err := strconv.Atoi(fields[0])
		if err == nil {
			switch {
			case len(fields) == 1 && value >= 512 && value <= 120*1024:
				return value, nil
			case len(fields) == 2 && strings.EqualFold(fields[1], "GB") && value >= 1 && value <= 120:
				return value * 1024, nil
			}
		}
	}
	return 0, core.InputErrorf("memory", "memory must be a Fargate task memory value, in MiB or as '<number> GB'")
}

func (args *NatsServiceArgs) validateMemberInputs(launch rendering.Launch) error {
	for _, image := range []struct{ input, value string }{
		{"natsImage", args.natsImage()}, {"tailscaleImage", args.TailscaleImage},
	} {
		if err := checkNatsImage(image.input, image.value); err != nil {
			return err
		}
	}
	replicas := orInt(args.NatsReplicas, 3)
	if replicas != 1 && replicas != 3 {
		return core.InputErrorf("natsReplicas", "natsReplicas must be 1 or 3")
	}
	if replicas > 1 {
		if args.SyncAlways {
			return core.InputErrorf("syncAlways", "syncAlways requires one NATS member because the server's multi-node sync mode is unsafe")
		}
		if args.WaitForSteadyState != nil && !*args.WaitForSteadyState {
			return core.InputErrorf("waitForSteadyState", "waitForSteadyState must be enabled to roll the three NATS members one at a time")
		}
		if args.RoutePasswordSecretArn == nil {
			return core.InputErrorf("routePasswordSecretArn", "routePasswordSecretArn is required for the three-member cluster; to upgrade an existing single-member hub in place, set natsReplicas: 1, which keeps its store and needs no route password")
		}
	} else if args.RoutePasswordSecretArn != nil {
		return core.InputErrorf("routePasswordSecretArn", "routePasswordSecretArn requires clustered NATS")
	}
	if args.TailnetClientSecretArn == nil {
		return core.InputErrorf("tailnetClientSecretArn", "tailnetClientSecretArn is required")
	}
	if !natsDNSLabel.MatchString(args.TailnetHostname) {
		return core.InputErrorf("tailnetHostname", "tailnetHostname must be a lowercase DNS label")
	}
	if err := args.Websocket.validate(args); err != nil {
		return err
	}
	storeGb := natsFileStoreGb(args)
	if args.MaxFileStoreGb != nil && (storeGb < 1 || int64(storeGb) > math.MaxInt64>>30) {
		return core.InputErrorf("maxFileStoreGb", "maxFileStoreGb must be a positive GiB value that fits in a signed 64-bit byte count")
	}
	if args.StreamMaxBytes != nil && (*args.StreamMaxBytes < 1 || (storeGb > 0 && int64(*args.StreamMaxBytes) >= int64(storeGb)<<30)) {
		return core.InputErrorf("streamMaxBytes", "streamMaxBytes must be positive and below the member's file store limit")
	}
	if err := args.Topology.validate(args, storeGb); err != nil {
		return err
	}
	encrypt, err := alarmTopicEncryption(args.AlarmTopicEncryption, args.AlarmTopicArn != nil)
	if err != nil {
		return err
	}
	if len(args.Administrators) > 0 && !encrypt {
		return core.InputErrorf("administrators", "administrators requires an alarm topic key made by this component")
	}
	for i, admin := range args.Administrators {
		if !arn.IsARN(admin) {
			return core.InputErrorf("administrators", "administrators[%d] must be an IAM principal ARN", i)
		}
	}
	member := rendering.NatsMemberConfig{Name: args.serverName(0), Primary: true, MaxFileStoreGb: storeGb, SyncAlways: args.SyncAlways}
	if args.Websocket != nil {
		member.WebsocketHost = args.Websocket.Hostname
	}
	if replicas > 1 {
		member.Cluster = validatedClusterName
	}
	primary, err := launch.Member(member)
	if err != nil {
		return err
	}
	for i := 1; i < replicas; i++ {
		if primary.ServerName == args.serverName(i) {
			return core.InputErrorf("serverArgs", "serverArgs sets a primary NATS server name already used by peer %d", i)
		}
	}
	return nil
}

func (args *NatsServiceArgs) serverName(index int) string {
	name := cmp.Or(args.PrimaryServerName, args.TailnetHostname)
	if index > 0 {
		name += natsPeerSuffix(index)
	}
	return name
}

func (s natsSettings) serverNames(args *NatsServiceArgs) (pulumi.StringArray, error) {
	primary, err := s.launch.Member(rendering.NatsMemberConfig{Name: args.serverName(0), Primary: true})
	if err != nil {
		return nil, err
	}
	names := pulumi.StringArray{pulumi.String(primary.ServerName)}
	for i := 1; i < s.replicas; i++ {
		names = append(names, pulumi.String(args.serverName(i)))
	}
	return names, nil
}

func checkedRouteSecretARN(secret, tailnetSecret pulumi.StringInput, region pulumi.StringOutput) pulumi.StringOutput {
	return pulumi.All(secret, tailnetSecret, region).ApplyT(func(v []any) (string, error) {
		value, oauth, region := v[0].(string), v[1].(string), v[2].(string)
		parts, _ := arn.Parse(value)
		if !natsSeedSecretArnShape.MatchString(value) || parts.Region != region || value == oauth {
			return "", core.InputErrorf("routePasswordSecretArn", "routePasswordSecretArn must be the separate, full Secrets Manager ARN of the cluster route password in the NATS region")
		}
		return value, nil
	}).(pulumi.StringOutput)
}
