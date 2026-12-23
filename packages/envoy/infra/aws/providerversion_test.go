package aws_test

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	awsprovider "github.com/sjawhar/envoy/infra/aws-provider"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// The modules whose versions decide what the full-component proof proved: the aws SDK the
// component registers its children with, the Pulumi SDK that reads the provider's recorded
// version, and the provider framework that serves Construct.
const (
	awsSDKModule     = "github.com/pulumi/pulumi-aws/sdk/v7"
	pulumiSDKModule  = "github.com/pulumi/pulumi/sdk/v3"
	goProviderModule = "github.com/pulumi/pulumi-go-provider"
)

// componentProof is testdata/component-proof.json: the run and head of the last proof of
// aws:NatsService through the plugin's Construct on the corrected aws plugin, the plugin version
// it proved, and the versions of the modules the proven plugin was built with. It lives outside
// aws-provider/, so a commit that records a new proof alone builds no new plugin.
type componentProof struct {
	Run       string            `json:"run"`
	Head      string            `json:"head"`
	Version   string            `json:"version"`
	GoModules map[string]string `json:"goModules"`
}

// requiredVersions returns the version go.mod at path requires of each of modules.
func requiredVersions(t *testing.T, path string, modules ...string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	found := map[string]string{}
	block := false
	for _, line := range strings.Split(string(raw), "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		switch {
		case len(fields) == 0:
			continue
		case len(fields) == 2 && fields[0] == "require" && fields[1] == "(":
			block = true
			continue
		case block && fields[0] == ")":
			block = false
			continue
		case len(fields) == 3 && fields[0] == "require":
			fields = fields[1:]
		case !block:
			continue
		}
		if len(fields) == 2 && slices.Contains(modules, fields[0]) {
			found[fields[0]] = fields[1]
		}
	}
	for _, module := range modules {
		require.NotEmpty(t, found[module], "%s requires %s", path, module)
	}
	return found
}

// The corrected aws plugin is built from the pulumi-aws release of the aws SDK this module
// requires, under a version of its own; and the module builds that plugin version on the SDKs and
// provider framework the last full-component proof proved, so a change of any of them, or a new
// build number, waits for a new proof.
func TestThePatchedAWSPluginMatchesTheModuleAndItsProof(t *testing.T) {
	pins := awsprovider.Read()
	versions := requiredVersions(t, "../go.mod", awsSDKModule, pulumiSDKModule, goProviderModule)
	require.Equal(t, "aws", pins.Package)
	require.Equal(t, versions[awsSDKModule], pins.PulumiAWS.Tag, "the build's pulumi-aws tag is the release of the aws SDK go.mod requires")
	base, own, found := strings.Cut(pins.Version, "-")
	require.True(t, found, "the patched version %s carries a pre-release part no upstream release has", pins.Version)
	require.Equal(t, strings.TrimPrefix(versions[awsSDKModule], "v"), base, "the patched version is built on that release")
	require.NotEmpty(t, own)

	raw, err := os.ReadFile("testdata/component-proof.json")
	require.NoError(t, err)
	var proof componentProof
	require.NoError(t, json.Unmarshal(raw, &proof))
	require.NotEmpty(t, proof.Run, "the proof record names its run")
	require.Regexp(t, regexp.MustCompile(`^[0-9a-f]{40}$`), proof.Head, "the proof record names the head it proved")
	require.Equal(t, pins.Version, proof.Version, "the last full-component proof proved the plugin version the component requires")
	require.Equal(t, versions, proof.GoModules, "go.mod requires the module versions the last full-component proof proved")
}

// anotherBuild is a corrected build of the same release under another build number.
func anotherBuild(t *testing.T, patched string) string {
	t.Helper()
	i := strings.LastIndex(patched, ".")
	require.Positive(t, i)
	n, err := strconv.Atoi(patched[i+1:])
	require.NoError(t, err, "the patched version %s ends in its build number", patched)
	return fmt.Sprintf("%s.%d", patched[:i], n+1)
}

// NatsService reads the version the engine recorded for the aws provider it is given, and refuses
// any but the corrected plugin's before it registers anything, the component itself included.
func TestNatsServiceRequiresTheCorrectedAWSPlugin(t *testing.T) {
	patched := awsprovider.Read().Version
	other := anotherBuild(t, patched)
	for _, row := range []struct {
		name string
		// engine is the version the engine recorded, unset for the version the registration
		// requests: the SDK's own, 7.50.0, since the provider names none.
		engine *string
		// computed replaces the recorded version with a value of another type.
		computed resource.PropertyMap
		want     string
	}{
		{name: "the corrected plugin", engine: &patched},
		{name: "the SDK's default", want: `runs aws plugin "7.50.0"`},
		{name: "a published plugin", engine: pulumi.StringRef("7.56.0"), want: `runs aws plugin "7.56.0"`},
		{name: "another corrected build", engine: &other, want: fmt.Sprintf("runs aws plugin %q", other)},
		{name: "no version", engine: pulumi.StringRef(""), want: "its outputs hold no version"},
		{name: "a number", computed: resource.PropertyMap{"version": resource.NewProperty(7.5)}, want: "its version is a number"},
		{name: "an empty version", computed: resource.PropertyMap{"version": resource.NewProperty("")}, want: "its version is empty"},
	} {
		for _, preview := range []bool{false, true} {
			name := row.name
			if preview {
				name += " in a preview"
			}
			t.Run(name, func(t *testing.T) {
				m := newMocks()
				m.Preview = preview
				m.ProviderVersions = nil
				if row.engine != nil {
					m.ProviderVersions = map[string]string{"aws": *row.engine}
				}
				if row.computed != nil {
					computed := m.Computed
					m.Computed = func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
						if args.TypeToken == awsProviderType {
							return "", row.computed
						}
						return computed(args)
					}
				}
				err := m.Run(func(ctx *pulumi.Context) error {
					prov, err := aws.NewProvider(ctx, "example-aws", &aws.ProviderArgs{Region: pulumi.String("example-region-1")})
					if err != nil {
						return err
					}
					_, err = envoyaws.NewNatsService(ctx, "example-nats", exampleArgs(), pulumi.Providers(prov))
					return err
				})
				if row.want == "" {
					require.NoError(t, err)
					require.Contains(t, m.Types(), cloudMapServiceType)
					return
				}
				require.ErrorContains(t, err, "envoy-infra:aws:NatsService example-nats: the aws provider in providers")
				require.ErrorContains(t, err, row.want)
				require.ErrorContains(t, err, "give it version "+patched)
				require.Equal(t, []string{awsProviderType}, m.Types(), "nothing but the provider is registered")
			})
		}
	}
}

// Through the plugin, NatsService reads the version from the state the SDK reads back for the
// provider reference Construct is given, and refuses before it registers anything.
func TestConstructRequiresTheCorrectedAWSPlugin(t *testing.T) {
	patched := awsprovider.Read().Version
	other := anotherBuild(t, patched)
	for _, row := range []struct{ engine, want string }{
		{engine: patched},
		{engine: "7.50.0", want: `runs aws plugin "7.50.0"`},
		{engine: "7.56.0", want: `runs aws plugin "7.56.0"`},
		{engine: other, want: fmt.Sprintf("runs aws plugin %q", other)},
		{engine: "", want: "its outputs hold no version"},
	} {
		for _, dryRun := range []bool{false, true} {
			t.Run(row.engine+"/dryRun="+strconv.FormatBool(dryRun), func(t *testing.T) {
				m := newMocks()
				m.ProviderVersions = map[string]string{"aws": row.engine}
				_, err := pulumitest.Construct(t, m, natsServiceType, "example-nats", inputs(t, exampleArgs(), fromUpstream), dryRun,
					map[tokens.Package]p.ProviderReference{"aws": {Urn: resource.URN(providerURN), ID: "example-aws-id"}})
				if row.want == "" {
					require.NoError(t, err)
					require.Contains(t, m.Types(), cloudMapServiceType)
					return
				}
				require.ErrorContains(t, err, "the aws provider in providers")
				require.ErrorContains(t, err, row.want)
				require.Empty(t, m.Types(), "nothing is registered")
			})
		}
	}
}
