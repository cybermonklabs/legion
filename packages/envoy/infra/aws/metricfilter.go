package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/cloudwatch"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/aws/rendering"
)

// newMetricFilter registers f. A filter with dimensions takes no default value, which CloudWatch Logs
// refuses beside dimensions.
func newMetricFilter(ctx *pulumi.Context, f rendering.MetricFilter, logGroup pulumi.StringInput, opts []pulumi.ResourceOption) error {
	transformation := cloudwatch.LogMetricFilterMetricTransformationArgs{
		Name:      pulumi.String(f.MetricName),
		Namespace: pulumi.String(f.MetricNamespace),
		Value:     pulumi.String("1"),
	}
	if len(f.Dimensions) == 0 {
		transformation.DefaultValue = pulumi.String("0")
	} else {
		transformation.Dimensions = pulumi.ToStringMap(f.Dimensions)
	}
	_, err := cloudwatch.NewLogMetricFilter(ctx, f.LogicalName, &cloudwatch.LogMetricFilterArgs{
		LogGroupName:         logGroup,
		Pattern:              pulumi.String(f.Pattern),
		MetricTransformation: transformation,
	}, opts...)
	return err
}
