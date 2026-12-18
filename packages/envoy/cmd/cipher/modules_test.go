// packages/envoy/cmd/cipher/modules_test.go
//
// The module lists of the two binaries that read a stored value: agent-secrets, which decodes a
// value before it writes one, and the broker, which mints from it. Each list is every module its
// binary links, so a module that enters either is weighed before it ships. The decoder
// (secrets.ParseValue) is the code each minter runs and the client calls, and the client links
// every module the broker's secrets package needs. The broker's list is read from here, beside the
// client's, so that one test run holds both.
package main

import (
	"debug/buildinfo"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/backends"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/testcheckout"
)

// agentSecretsModules is every module the agent-secrets binary links, by path without its
// version: the modules of the non-standard packages its build compiles, which are the ones
// debug/buildinfo records in the binary, with CGO_ENABLED=0, as the release builds it, for linux
// (.github/go-release-targets.json) and for darwin (.github/agent-secrets-client-targets.json),
// the GOOSes the release builds the client for: the two lists are the same.
var agentSecretsModules = []string{
	"cloud.google.com/go/auth",
	"cloud.google.com/go/auth/oauth2adapt",
	"cloud.google.com/go/compute/metadata",
	"cloud.google.com/go/iam",
	"cloud.google.com/go/secretmanager",
	"github.com/1password/onepassword-sdk-go",
	"github.com/aws/aws-sdk-go-v2",
	"github.com/aws/aws-sdk-go-v2/config",
	"github.com/aws/aws-sdk-go-v2/credentials",
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds",
	"github.com/aws/aws-sdk-go-v2/internal/configsources",
	"github.com/aws/aws-sdk-go-v2/internal/endpoints/v2",
	"github.com/aws/aws-sdk-go-v2/internal/v4a",
	"github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding",
	"github.com/aws/aws-sdk-go-v2/service/internal/presigned-url",
	"github.com/aws/aws-sdk-go-v2/service/kms",
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager",
	"github.com/aws/aws-sdk-go-v2/service/signin",
	"github.com/aws/aws-sdk-go-v2/service/sso",
	"github.com/aws/aws-sdk-go-v2/service/ssooidc",
	"github.com/aws/aws-sdk-go-v2/service/sts",
	"github.com/aws/smithy-go",
	"github.com/cespare/xxhash/v2",
	"github.com/coreos/go-oidc/v3",
	"github.com/dylibso/observe-sdk/go",
	"github.com/extism/go-sdk",
	"github.com/felixge/httpsnoop",
	"github.com/go-jose/go-jose/v4",
	"github.com/go-logr/logr",
	"github.com/go-logr/stdr",
	"github.com/gobwas/glob",
	"github.com/google/s2a-go",
	"github.com/google/uuid",
	"github.com/googleapis/enterprise-certificate-proxy",
	"github.com/googleapis/gax-go/v2",
	"github.com/ianlancetaylor/demangle",
	"github.com/tetratelabs/wabin",
	"github.com/tetratelabs/wazero",
	"go.opentelemetry.io/auto/sdk",
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc",
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp",
	"go.opentelemetry.io/otel",
	"go.opentelemetry.io/otel/log",
	"go.opentelemetry.io/otel/metric",
	"go.opentelemetry.io/otel/trace",
	"go.opentelemetry.io/proto/otlp",
	"golang.org/x/crypto",
	"golang.org/x/net",
	"golang.org/x/oauth2",
	"golang.org/x/sync",
	"golang.org/x/sys",
	"golang.org/x/term",
	"golang.org/x/text",
	"golang.org/x/time",
	"google.golang.org/api",
	"google.golang.org/genproto",
	"google.golang.org/genproto/googleapis/api",
	"google.golang.org/genproto/googleapis/rpc",
	"google.golang.org/grpc",
	"google.golang.org/protobuf",
}

// agentSecretsModulesWithoutAWS is every module agent-secrets built with cipher_no_aws links,
// read as agentSecretsModules is, for linux: agentSecretsModules less every github.com/aws module,
// smithy-go among them.
var agentSecretsModulesWithoutAWS = []string{
	"cloud.google.com/go/auth",
	"cloud.google.com/go/auth/oauth2adapt",
	"cloud.google.com/go/compute/metadata",
	"cloud.google.com/go/iam",
	"cloud.google.com/go/secretmanager",
	"github.com/1password/onepassword-sdk-go",
	"github.com/cespare/xxhash/v2",
	"github.com/coreos/go-oidc/v3",
	"github.com/dylibso/observe-sdk/go",
	"github.com/extism/go-sdk",
	"github.com/felixge/httpsnoop",
	"github.com/go-jose/go-jose/v4",
	"github.com/go-logr/logr",
	"github.com/go-logr/stdr",
	"github.com/gobwas/glob",
	"github.com/google/s2a-go",
	"github.com/google/uuid",
	"github.com/googleapis/enterprise-certificate-proxy",
	"github.com/googleapis/gax-go/v2",
	"github.com/ianlancetaylor/demangle",
	"github.com/tetratelabs/wabin",
	"github.com/tetratelabs/wazero",
	"go.opentelemetry.io/auto/sdk",
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc",
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp",
	"go.opentelemetry.io/otel",
	"go.opentelemetry.io/otel/log",
	"go.opentelemetry.io/otel/metric",
	"go.opentelemetry.io/otel/trace",
	"go.opentelemetry.io/proto/otlp",
	"golang.org/x/crypto",
	"golang.org/x/net",
	"golang.org/x/oauth2",
	"golang.org/x/sync",
	"golang.org/x/sys",
	"golang.org/x/term",
	"golang.org/x/text",
	"golang.org/x/time",
	"google.golang.org/api",
	"google.golang.org/genproto",
	"google.golang.org/genproto/googleapis/api",
	"google.golang.org/genproto/googleapis/rpc",
	"google.golang.org/grpc",
	"google.golang.org/protobuf",
}

// brokerModules is every module the broker binary links, read as agentSecretsModules is, from
// the broker built with CGO_ENABLED=0 for linux, the one GOOS its image runs
// (packages/envoy/docker/Dockerfile).
var brokerModules = []string{
	"authelia.com/provider/oauth2",
	"cloud.google.com/go/auth",
	"cloud.google.com/go/auth/oauth2adapt",
	"cloud.google.com/go/compute/metadata",
	"cloud.google.com/go/iam",
	"cloud.google.com/go/secretmanager",
	"github.com/1password/onepassword-sdk-go",
	"github.com/aws/aws-sdk-go-v2",
	"github.com/aws/aws-sdk-go-v2/config",
	"github.com/aws/aws-sdk-go-v2/credentials",
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds",
	"github.com/aws/aws-sdk-go-v2/feature/rds/auth",
	"github.com/aws/aws-sdk-go-v2/internal/configsources",
	"github.com/aws/aws-sdk-go-v2/internal/endpoints/v2",
	"github.com/aws/aws-sdk-go-v2/internal/v4a",
	"github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding",
	"github.com/aws/aws-sdk-go-v2/service/internal/presigned-url",
	"github.com/aws/aws-sdk-go-v2/service/kms",
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager",
	"github.com/aws/aws-sdk-go-v2/service/signin",
	"github.com/aws/aws-sdk-go-v2/service/sso",
	"github.com/aws/aws-sdk-go-v2/service/ssooidc",
	"github.com/aws/aws-sdk-go-v2/service/sts",
	"github.com/aws/smithy-go",
	"github.com/cespare/xxhash/v2",
	"github.com/coreos/go-oidc/v3",
	"github.com/dgraph-io/ristretto",
	"github.com/dustin/go-humanize",
	"github.com/dylibso/observe-sdk/go",
	"github.com/extism/go-sdk",
	"github.com/felixge/httpsnoop",
	"github.com/go-jose/go-jose/v4",
	"github.com/go-logr/logr",
	"github.com/go-logr/stdr",
	"github.com/gobwas/glob",
	"github.com/google/s2a-go",
	"github.com/google/uuid",
	"github.com/googleapis/enterprise-certificate-proxy",
	"github.com/googleapis/gax-go/v2",
	"github.com/hashicorp/go-cleanhttp",
	"github.com/hashicorp/go-retryablehttp",
	"github.com/ianlancetaylor/demangle",
	"github.com/jackc/pgpassfile",
	"github.com/jackc/pgservicefile",
	"github.com/jackc/pgx/v5",
	"github.com/jackc/puddle/v2",
	// The NATS client and the auth callout's keys and claims: the broker runs the hub's NATS
	// auth service (internal/cipher/natscallout), which connects to the hub as a NATS client and
	// signs each answer. klauspost/compress and nuid come in under nats.go.
	"github.com/klauspost/compress",
	"github.com/nats-io/jwt/v2",
	"github.com/nats-io/nats.go",
	"github.com/nats-io/nkeys",
	"github.com/nats-io/nuid",
	// The migration guardrails' typed parse trees (internal/pgmigrate) bring in pg_query types;
	// the broker links them through internal/cipher/store's migrations.
	"github.com/pganalyze/pg_query_go/v6",
	"github.com/pkg/errors",
	"github.com/stretchr/testify",
	"github.com/tetratelabs/wabin",
	"github.com/tetratelabs/wazero",
	"github.com/wasilibs/go-pgquery",
	"github.com/wasilibs/wazero-helpers",
	"go.opentelemetry.io/auto/sdk",
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc",
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp",
	"go.opentelemetry.io/otel",
	"go.opentelemetry.io/otel/log",
	"go.opentelemetry.io/otel/metric",
	"go.opentelemetry.io/otel/trace",
	"go.opentelemetry.io/proto/otlp",
	"go.yaml.in/yaml/v3",
	"golang.org/x/crypto",
	"golang.org/x/net",
	"golang.org/x/oauth2",
	"golang.org/x/sync",
	"golang.org/x/sys",
	"golang.org/x/text",
	"golang.org/x/time",
	"google.golang.org/api",
	"google.golang.org/genproto",
	"google.golang.org/genproto/googleapis/api",
	"google.golang.org/genproto/googleapis/rpc",
	"google.golang.org/grpc",
	"google.golang.org/protobuf",
}

// TestTheAgentSecretsBinaryLinksItsListedModules lists the modules agent-secrets links for each
// GOOS the release builds it for, with the release's CGO_ENABLED=0, and holds them to
// agentSecretsModules.
func TestTheAgentSecretsBinaryLinksItsListedModules(t *testing.T) {
	t.Parallel()
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			t.Parallel()
			requireModules(t, "agent-secrets for "+goos, ".", agentSecretsModules, "CGO_ENABLED=0", "GOOS="+goos)
		})
	}
}

// TestTheAgentSecretsBinaryBuildsWithoutThePrompt builds agent-secrets for targets the release does
// not ship and the README says build without the value prompt, a value piped in standing for it:
// Windows, FreeBSD, and a 32-bit Linux architecture. Each target is a build of its own:
// CGO_ENABLED=0, its GOOS and its GOARCH are an environment the package's shared build
// (buildAgentSecrets) is not made in, and no target reuses another's compile, so they build at
// once.
func TestTheAgentSecretsBinaryBuildsWithoutThePrompt(t *testing.T) {
	t.Parallel()
	for _, target := range []struct{ goos, goarch string }{{"windows", "amd64"}, {"freebsd", "amd64"}, {"linux", "386"}} {
		t.Run(target.goos+"/"+target.goarch, func(t *testing.T) {
			t.Parallel()
			cmdtest.BuildCommand(t, cmdtest.Command{Name: "agent-secrets", Env: append(os.Environ(), "CGO_ENABLED=0", "GOOS="+target.goos, "GOARCH="+target.goarch)})
		})
	}
}

// databaseDrivers are the Postgres drivers the broker links and agent-secrets must not: the CLI
// opens no database, and a store keeps what every replica shares through secretstore.Database,
// an interface of plain Go values that names no driver's type, so that the driver stays out of
// the CLI whatever a store needs of the broker's Postgres.
var databaseDrivers = []string{"github.com/jackc/pgx/v5", "github.com/jackc/pgpassfile", "github.com/jackc/pgservicefile", "github.com/jackc/puddle/v2"}

// TestTheAgentSecretsBinaryLinksNoDatabaseDriver: agent-secrets links none of databaseDrivers, for
// each GOOS the release builds it for. The control is the broker, ../cipherd, which links pgx:
// without it a run that linked nothing at all, or a list of drivers no build could ever hold,
// would pass.
//
// The named revert: have a store import a driver (internal/cipher/store, say) and this fails,
// naming the driver and the store that pulled it in.
func TestTheAgentSecretsBinaryLinksNoDatabaseDriver(t *testing.T) {
	t.Parallel()
	for _, goos := range []string{"linux", "darwin"} {
		t.Run(goos, func(t *testing.T) {
			t.Parallel()
			if linked := linkedUnder(t, ".", databaseDrivers, "CGO_ENABLED=0", "GOOS="+goos); len(linked) > 0 {
				t.Errorf("agent-secrets for %s links %q; the CLI opens no database, so no store may pull a driver into it", goos, linked)
			}
		})
	}
	control := linkedUnder(t, filepath.Join("..", "cipherd"), databaseDrivers, "CGO_ENABLED=0", "GOOS=linux")
	if len(control) == 0 {
		t.Error("control: the broker links none of the Postgres drivers either, so this test would pass whatever agent-secrets links")
	}
}

// linkedUnder is each module the command in dir links, built with env, that is or lies under one
// of paths. It reads the modules as requireModules does, with go list -deps, compiling nothing.
func linkedUnder(t *testing.T, dir string, paths []string, env ...string) []string {
	t.Helper()
	list := exec.Command("go", "list", "-deps", "-f", "{{.Name}} {{with .Module}}{{.Path}}{{else}}std{{end}}", ".")
	list.Dir = testcheckout.In(t, dir)
	list.Env = append(os.Environ(), env...)
	out, err := list.Output()
	if err != nil {
		t.Fatalf("go list -deps in %s with %q: %v", dir, env, err)
	}
	linked, err := linkedModules(string(out))
	if err != nil {
		t.Fatalf("go list -deps in %s: %v", dir, err)
	}
	var found []string
	for _, module := range linked {
		for _, path := range paths {
			if module == path || strings.HasPrefix(module, path+"/") {
				found = append(found, module)
			}
		}
	}
	return found
}

// TestTheBrokerBinaryLinksItsListedModules lists the modules the broker, ../cipherd, links for
// linux as its image builds it, and holds them to brokerModules.
func TestTheBrokerBinaryLinksItsListedModules(t *testing.T) {
	t.Parallel()
	requireModules(t, "the broker for linux", filepath.Join("..", "cipherd"), brokerModules, "CGO_ENABLED=0", "GOOS=linux")
}

// The model judge's code and the store's, as the two binaries' listings name them: the judge's
// package tree, the model loop it asks its model through (agentloop), and the modules of the model
// clients the loop links; and the broker's store, its secret store and the Postgres driver they
// read through.
const (
	judgeTree      = "github.com/sjawhar/envoy/internal/cipher/judge"
	modelLoop      = "github.com/sjawhar/envoy/agentloop"
	storeTree      = "github.com/sjawhar/envoy/internal/cipher/store"
	secretTree     = "github.com/sjawhar/envoy/internal/cipher/secretstore"
	postgresModule = "github.com/jackc/pgx"
)

// modelModules are the modules of the model clients the judge's loop links: Anthropic's,
// Bedrock's runtime, grafana's ai-sdk with its providers, and OpenAI's. A module is one of them
// where it is one or lies under one (isSDKModule), so each ai-sdk provider is ai-sdk's.
var modelModules = []string{
	"github.com/anthropics/anthropic-sdk-go",
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime",
	"github.com/grafana/ai-sdk",
	"github.com/openai/openai-go/v3",
}

// TestTheBrokerBinaryLinksNoJudgeCode: the broker, ../cipherd, built for linux as its image builds
// it, links no package of the judge's tree, no package at a model loop's path, and no module of a
// model client, since the judge runs as cipher-judge, a program of its own (R1); and
// brokerModules names none of those modules. Control: cipher-judge's own listing names the judge's
// package and a model client's module, so a listing that read no imports fails here.
func TestTheBrokerBinaryLinksNoJudgeCode(t *testing.T) {
	t.Parallel()
	var judgePackages, clientModules []string
	for _, dep := range listDeps(t, "the broker for linux", filepath.Join("..", "cipherd")) {
		switch {
		case isSDKModule(dep.path, []string{judgeTree, modelLoop}) || path.Base(dep.path) == "agentloop" || strings.Contains(dep.path, "/agentloop/"):
			judgePackages = append(judgePackages, dep.path)
		case isSDKModule(dep.module, modelModules) && !slices.Contains(clientModules, dep.module):
			clientModules = append(clientModules, dep.module)
		}
	}
	if len(judgePackages) > 0 {
		t.Errorf("the broker links packages of the model judge's code: %q", judgePackages)
	}
	if len(clientModules) > 0 {
		t.Errorf("the broker links modules of model clients: %q", clientModules)
	}
	for _, module := range brokerModules {
		if isSDKModule(module, modelModules) {
			t.Errorf("brokerModules names %s, a model client's module, which the broker must not link", module)
		}
	}
	judgeDeps := listDeps(t, "cipher-judge for linux", filepath.Join("..", "cipher-judge"))
	if !slices.ContainsFunc(judgeDeps, func(dep linkedPackage) bool { return dep.path == judgeTree }) ||
		!slices.ContainsFunc(judgeDeps, func(dep linkedPackage) bool { return isSDKModule(dep.module, modelModules) }) {
		t.Fatalf("control: cipher-judge's listing names no %s or no model client's module, so the listing read no imports: %v", judgeTree, judgeDeps)
	}
}

// TestTheJudgeBinaryLinksNoStore: cipher-judge, ../cipher-judge, built for linux, links no package
// of the broker's store or secret store and no module of the Postgres driver: it reads cipherd's
// API and nothing of the broker's own (R1). Control: the broker's listing names each of the three,
// so a listing that read no imports fails here.
func TestTheJudgeBinaryLinksNoStore(t *testing.T) {
	t.Parallel()
	stores := []string{storeTree, secretTree}
	var linked []string
	for _, dep := range listDeps(t, "cipher-judge for linux", filepath.Join("..", "cipher-judge")) {
		if isSDKModule(dep.path, stores) || isSDKModule(dep.module, []string{postgresModule}) {
			linked = append(linked, dep.path)
		}
	}
	if len(linked) > 0 {
		t.Errorf("cipher-judge links packages of the broker's store, its secret store or %s: %q", postgresModule, linked)
	}
	brokerDeps := listDeps(t, "the broker for linux", filepath.Join("..", "cipherd"))
	for _, want := range []func(linkedPackage) bool{
		func(dep linkedPackage) bool { return dep.path == storeTree },
		func(dep linkedPackage) bool { return dep.path == secretTree },
		func(dep linkedPackage) bool { return isSDKModule(dep.module, []string{postgresModule}) },
	} {
		if !slices.ContainsFunc(brokerDeps, want) {
			t.Fatalf("control: the broker's listing names no %s, %s or %s module, so the listing read no imports", storeTree, secretTree, postgresModule)
		}
	}
}

// linkedPackage is one package a command's build compiles, by import path, with the path of its
// module, "" for the standard library's.
type linkedPackage struct{ path, module string }

// listDeps is every package the command in dir compiles when built for linux with CGO_ENABLED=0,
// as its image builds it, read with `go list -deps -f '{{.ImportPath}} {{with
// .Module}}{{.Path}}{{end}}'` as listModules reads a command's modules.
func listDeps(t *testing.T, what, dir string) []linkedPackage {
	t.Helper()
	args := []string{"list", "-deps", "-f", "{{.ImportPath}} {{with .Module}}{{.Path}}{{end}}"}
	if overlay := os.Getenv("ENVOY_TEST_GO_OVERLAY"); overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	list := exec.Command("go", append(args, ".")...)
	list.Dir = testcheckout.In(t, dir)
	list.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	out, err := list.Output()
	if err != nil {
		stderr := ""
		if exit, ok := err.(*exec.ExitError); ok {
			stderr = string(exit.Stderr)
		}
		t.Fatalf("go list -deps of %s in %s: %v\n%s", what, dir, err, stderr)
	}
	var deps []linkedPackage
	for line := range strings.Lines(string(out)) {
		importPath, module, _ := strings.Cut(strings.TrimSpace(line), " ")
		if importPath != "" {
			deps = append(deps, linkedPackage{importPath, module})
		}
	}
	if len(deps) == 0 {
		t.Fatalf("go list -deps of %s in %s listed no package", what, dir)
	}
	return deps
}

// TestABuildWithoutAStoreLinksNoneOfItsSDK builds agent-secrets for linux once per registered
// store with that store's tag (cipher_no_<id>), which leaves its registry file out, and holds that
// no module the binary links is or lies under one of the store's ServiceSDKs: a deployment that
// leaves a store out ships none of its SDK. Control: the default build links each store's SDK,
// read with go list -deps under the same environment (listModules), as every other row here reads
// a build's modules.
func TestABuildWithoutAStoreLinksNoneOfItsSDK(t *testing.T) {
	t.Parallel()
	env := []string{"CGO_ENABLED=0", "GOOS=linux"}
	defaultModules := listModules(t, "agent-secrets for linux", ".", env...)

	// The rows run one after another, so that a build cache that lacks the packages they compile
	// under CGO_ENABLED=0 GOOS=linux, such as a dev box's first run, compiles those packages once:
	// the first tagged build compiles them, and the later builds reuse them. At once, each build
	// would compile them again, with three times the CPU beside the package's other parallel tests.
	for _, b := range backends.All() {
		t.Run(b.ID(), func(t *testing.T) {
			sdks := b.ServiceSDKs()
			if len(sdks) > 0 && !slices.ContainsFunc(defaultModules, func(path string) bool { return isSDKModule(path, sdks) }) {
				t.Fatalf("control: the default build links none of %s's SDK %v, so a build without it proves nothing", b.ID(), sdks)
			}
			binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "agent-secrets", Flags: []string{"-tags=cipher_no_" + b.ID()}, Env: append(os.Environ(), env...)})
			if linked := sdkModules(t, binary, sdks); len(linked) > 0 {
				t.Fatalf("agent-secrets built with cipher_no_%s links %q, the %s store's SDK", b.ID(), linked, b.ID())
			}
		})
	}
}

// sdkModules reads the binary's build info and returns each linked module that is or lies under
// one of sdks.
func sdkModules(t *testing.T, binary string, sdks []string) []string {
	t.Helper()
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatalf("read the build info of %s: %v", binary, err)
	}
	var linked []string
	for _, dep := range info.Deps {
		if isSDKModule(dep.Path, sdks) {
			linked = append(linked, dep.Path)
		}
	}
	return linked
}

// isSDKModule reports whether path is or lies under one of sdks.
func isSDKModule(path string, sdks []string) bool {
	return slices.ContainsFunc(sdks, func(sdk string) bool {
		return path == sdk || strings.HasPrefix(path, sdk+"/")
	})
}

// TestTheAgentSecretsBinaryWithoutAWSLinksItsListedModules holds the cipher_no_aws build of
// agent-secrets for linux to agentSecretsModulesWithoutAWS. It reads go list -deps under the tag
// without compiling the command.
func TestTheAgentSecretsBinaryWithoutAWSLinksItsListedModules(t *testing.T) {
	t.Parallel()
	requireModules(t, "agent-secrets for linux without AWS", ".", agentSecretsModulesWithoutAWS, "CGO_ENABLED=0", "GOOS=linux", "GOFLAGS=-tags=cipher_no_aws")
}

// TestAgentloopSitsUnderTheJudge holds the model loop to the judge's own tree: the module has no
// package at agentloop's old path and one at internal/cipher/judge/internal/agentloop, which Go's
// internal rule lets only packages under internal/cipher/judge import. It lists every package of
// the module with its imports, its tests' and its external tests' among them, as go list ./...
// in the module's root prints them, and holds each package that imports the loop to the judge's
// tree. Control: the judge itself imports the loop, so a listing that read no imports fails here
// rather than finding no importer outside the tree.
func TestAgentloopSitsUnderTheJudge(t *testing.T) {
	t.Parallel()
	const (
		module = "github.com/sjawhar/envoy"
		judge  = module + "/internal/cipher/judge"
		loop   = judge + "/internal/agentloop"
		old    = module + "/agentloop"
	)
	args := []string{"list", "-f", `{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}`}
	if overlay := os.Getenv("ENVOY_TEST_GO_OVERLAY"); overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	list := exec.Command("go", append(args, "./...")...)
	list.Dir = filepath.Join("..", "..")
	out, err := list.Output()
	if err != nil {
		stderr := ""
		if exit, ok := err.(*exec.ExitError); ok {
			stderr = string(exit.Stderr)
		}
		t.Fatalf("go list ./... in %s: %v\n%s", list.Dir, err, stderr)
	}
	listed := false
	var importers, outside []string
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		pkg := fields[0]
		switch pkg {
		case old:
			t.Errorf("the module still has a package at %s, agentloop's old path", old)
		case loop:
			listed = true
		}
		if !slices.Contains(fields[1:], loop) {
			continue
		}
		importers = append(importers, pkg)
		if pkg != judge && !strings.HasPrefix(pkg, judge+"/") {
			outside = append(outside, pkg)
		}
	}
	if !listed {
		t.Errorf("go list ./... lists no package %s", loop)
	}
	if !slices.Contains(importers, judge) {
		t.Errorf("control: %s does not import %s, so the listing read no import of the loop; it found these importers: %q", judge, loop, importers)
	}
	if len(outside) > 0 {
		t.Errorf("packages outside %s import %s: %q", judge, loop, outside)
	}
}

// requireModules fails t unless the dependency modules listed by go list -deps for the command
// in dir under env match want exactly. It reports each added or removed module by path, without
// version. A module that enters is a dependency to weigh before it ships; the change that drops
// a module takes it off the list.
func requireModules(t *testing.T, what, dir string, want []string, env ...string) {
	t.Helper()
	linked := listModules(t, what, dir, env...)
	var entered, left []string
	for _, path := range linked {
		if !slices.Contains(want, path) {
			entered = append(entered, path)
		}
	}
	for _, path := range want {
		if !slices.Contains(linked, path) {
			left = append(left, path)
		}
	}
	if len(entered) > 0 || len(left) > 0 {
		t.Fatalf("%s links modules its list does not name: %q; and no longer links modules its list names: %q", what, entered, left)
	}
}

// listModules is the modules the command in dir links when built with env, read with go list
// -deps under env rather than from a built binary: a binary's debug/buildinfo records the module
// of every non-standard package its build compiles, and go list -deps lists those packages for the
// same GOOS, GOARCH and CGO_ENABLED without compiling one. When ENVOY_TEST_GO_OVERLAY is set,
// go list uses it so the listing and cmdtest.BuildCommand read the same sources.
func listModules(t *testing.T, what, dir string, env ...string) []string {
	t.Helper()
	args := []string{"list", "-deps", "-f", "{{.Name}} {{with .Module}}{{.Path}}{{else}}std{{end}}"}
	if overlay := os.Getenv("ENVOY_TEST_GO_OVERLAY"); overlay != "" {
		args = append(args, "-overlay", overlay)
	}
	list := exec.Command("go", append(args, ".")...)
	list.Dir = testcheckout.In(t, dir)
	list.Env = append(os.Environ(), env...)
	out, err := list.Output()
	if err != nil {
		stderr := ""
		if exit, ok := err.(*exec.ExitError); ok {
			stderr = string(exit.Stderr)
		}
		t.Fatalf("go list -deps of %s in %s with %q: %v\n%s", what, dir, env, err, stderr)
	}
	linked, err := linkedModules(string(out))
	if err != nil {
		t.Fatalf("go list -deps of %s in %s: %v", what, dir, err)
	}
	return linked
}

// linkedModules reads a `go list -deps -f '{{.Name}} {{with .Module}}{{.Path}}{{else}}std{{end}}'`
// listing of one command: the sorted paths of every module its packages come from but the
// command's own, which is the module of its one main package (a main package is imported by
// nothing, so the listing's only one is the command). Every other module counts, a module of the
// go.work beside it included: go list marks each workspace module Main, and the binary's
// debug/buildinfo records one the command imports as a (devel) dependency. A listing with no main
// package, or more than one, read no build of one command, so it is an error rather than a
// command that links nothing.
func linkedModules(listing string) ([]string, error) {
	own, commands := "", 0
	var modules []string
	for line := range strings.Lines(listing) {
		name, module, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || name == "" || module == "" {
			return nil, fmt.Errorf("the listing printed %q, not a package name and its module", line)
		}
		if name == "main" {
			own, commands = module, commands+1
		}
		if module != "std" && !slices.Contains(modules, module) {
			modules = append(modules, module)
		}
	}
	if commands != 1 {
		return nil, fmt.Errorf("the listing holds %d main packages, not the one command, so it read no build of one: %q", commands, listing)
	}
	modules = slices.DeleteFunc(modules, func(m string) bool { return m == own })
	slices.Sort(modules)
	return modules, nil
}

// TestTheModuleListingCountsEveryModuleButTheCommandsOwn: linkedModules drops the standard
// library and the command's own module and counts every other one, a module of the go.work beside
// it included, which go list marks Main as it marks the command's. Control: drop the modules that
// go list marks Main instead of the command's own, as the reading did at 2a49e0e3, and the
// workspace row fails.
func TestTheModuleListingCountsEveryModuleButTheCommandsOwn(t *testing.T) {
	t.Parallel()
	const envoy, daemon = "github.com/sjawhar/envoy", "github.com/sjawhar/legion/daemon"
	for _, c := range []struct {
		name, listing string
		want          []string
		wantErr       bool
	}{
		{"a third-party module counts", "fmt std\nuuid github.com/google/uuid\nmain " + envoy + "\n", []string{"github.com/google/uuid"}, false},
		{"a module of the go.work counts", "fmt std\nplanted " + daemon + "\nsecrets " + envoy + "\nmain " + envoy + "\n", []string{daemon}, false},
		{"the command's own module and the standard library do not", "fmt std\nsecrets " + envoy + "\nmain " + envoy + "\n", nil, false},
		{"a listing with no command is an error", "fmt std\nuuid github.com/google/uuid\n", nil, true},
		{"a listing of two commands is an error", "main " + envoy + "\nmain " + daemon + "\n", nil, true},
		{"an empty listing is an error", "", nil, true},
		{"a line with no module is an error", "fmt\nmain " + envoy + "\n", nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := linkedModules(c.listing)
			if (err != nil) != c.wantErr {
				t.Fatalf("linkedModules(%q) = %q, %v; want an error: %t", c.listing, got, err, c.wantErr)
			}
			if !slices.Equal(got, c.want) {
				t.Fatalf("linkedModules(%q) = %q; want %q", c.listing, got, c.want)
			}
		})
	}
}
