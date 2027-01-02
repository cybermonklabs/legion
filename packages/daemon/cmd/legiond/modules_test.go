package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

const legiondModules = `
cel.dev/expr
cloud.google.com/go
cloud.google.com/go/auth
cloud.google.com/go/auth/oauth2adapt
cloud.google.com/go/cloudsqlconn
cloud.google.com/go/compute/metadata
cloud.google.com/go/iam
cloud.google.com/go/monitoring
cloud.google.com/go/sql
cloud.google.com/go/storage
dario.cat/mergo
github.com/BobuSumisu/aho-corasick
github.com/GoogleCloudPlatform/opentelemetry-operations-go/exporter/metric
github.com/GoogleCloudPlatform/opentelemetry-operations-go/internal/resourcemapping
github.com/Masterminds/goutils
github.com/Masterminds/semver/v3
github.com/Masterminds/sprig/v3
github.com/STARRY-S/zip
github.com/andybalholm/brotli
github.com/aws/aws-sdk-go-v2
github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream
github.com/aws/aws-sdk-go-v2/config
github.com/aws/aws-sdk-go-v2/credentials
github.com/aws/aws-sdk-go-v2/feature/ec2/imds
github.com/aws/aws-sdk-go-v2/feature/rds/auth
github.com/aws/aws-sdk-go-v2/internal/configsources
github.com/aws/aws-sdk-go-v2/internal/endpoints/v2
github.com/aws/aws-sdk-go-v2/internal/v4a
github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding
github.com/aws/aws-sdk-go-v2/service/internal/checksum
github.com/aws/aws-sdk-go-v2/service/internal/presigned-url
github.com/aws/aws-sdk-go-v2/service/internal/s3shared
github.com/aws/aws-sdk-go-v2/service/s3
github.com/aws/aws-sdk-go-v2/service/signin
github.com/aws/aws-sdk-go-v2/service/sns
github.com/aws/aws-sdk-go-v2/service/sso
github.com/aws/aws-sdk-go-v2/service/ssooidc
github.com/aws/aws-sdk-go-v2/service/sts
github.com/aws/smithy-go
github.com/aymanbagabas/go-osc52/v2
github.com/bodgit/plumbing
github.com/bodgit/sevenzip
github.com/bodgit/windows
github.com/cespare/xxhash/v2
github.com/charmbracelet/colorprofile
github.com/charmbracelet/lipgloss
github.com/charmbracelet/x/ansi
github.com/charmbracelet/x/cellbuf
github.com/charmbracelet/x/term
github.com/clipperhouse/displaywidth
github.com/clipperhouse/uax29/v2
github.com/cncf/xds/go
github.com/coder/acp-go-sdk
github.com/coreos/go-oidc/v3
github.com/davecgh/go-spew
github.com/dsnet/compress
github.com/envoyproxy/go-control-plane/envoy
github.com/envoyproxy/protoc-gen-validate
github.com/fatih/semgroup
github.com/felixge/httpsnoop
github.com/fsnotify/fsnotify
github.com/fxamacker/cbor/v2
github.com/gitleaks/go-gitdiff
github.com/go-jose/go-jose/v4
github.com/go-logr/logr
github.com/go-logr/stdr
github.com/go-openapi/jsonpointer
github.com/go-openapi/jsonreference
github.com/go-openapi/swag/conv
github.com/go-openapi/swag/jsonutils
github.com/go-openapi/swag/pools
github.com/go-openapi/swag/typeutils
github.com/go-viper/mapstructure/v2
github.com/golang/groupcache
github.com/google/gnostic-models
github.com/google/s2a-go
github.com/google/uuid
github.com/googleapis/enterprise-certificate-proxy
github.com/googleapis/gax-go/v2
github.com/gorilla/websocket
github.com/h2non/filetype
github.com/hashicorp/errwrap
github.com/hashicorp/go-multierror
github.com/hashicorp/go-version
github.com/hashicorp/golang-lru/v2
github.com/huandu/xstrings
github.com/jackc/pgpassfile
github.com/jackc/pgservicefile
github.com/jackc/pgx/v5
github.com/jackc/puddle/v2
github.com/klauspost/compress
github.com/klauspost/pgzip
github.com/lucasb-eyer/go-colorful
github.com/mattn/go-colorable
github.com/mattn/go-isatty
github.com/mattn/go-runewidth
github.com/mholt/archives
github.com/minio/minlz
github.com/mitchellh/copystructure
github.com/mitchellh/reflectwalk
github.com/moby/spdystream
github.com/muesli/termenv
github.com/munnerz/goautoneg
github.com/nats-io/nats.go
github.com/nats-io/nkeys
github.com/nats-io/nuid
github.com/nwaples/rardecode/v2
github.com/pelletier/go-toml/v2
github.com/pierrec/lz4/v4
github.com/pmezard/go-difflib
github.com/reearth/ygo
github.com/rivo/uniseg
github.com/rs/zerolog
github.com/sagikazarmark/locafero
github.com/shopspring/decimal
github.com/sorairolake/lzip-go
github.com/sourcegraph/conc
github.com/spf13/afero
github.com/spf13/cast
github.com/spf13/cobra
github.com/spf13/pflag
github.com/spf13/viper
github.com/spiffe/go-spiffe/v2
github.com/subosito/gotenv
github.com/swaggest/jsonschema-go
github.com/swaggest/refl
github.com/synadia-io/orbit.go/jetstreamext
github.com/synadia-io/orbit.go/natsext
github.com/therootcompany/xz
github.com/ulikunitz/xz
github.com/x448/float16
github.com/xo/terminfo
github.com/yuin/goldmark
github.com/zricethezav/gitleaks/v8
go.ate.dev/substrate
go.opencensus.io
go.opentelemetry.io/auto/sdk
go.opentelemetry.io/contrib/detectors/gcp
go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc
go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp
go.opentelemetry.io/otel
go.opentelemetry.io/otel/log
go.opentelemetry.io/otel/metric
go.opentelemetry.io/otel/sdk
go.opentelemetry.io/otel/sdk/metric
go.opentelemetry.io/otel/trace
go.yaml.in/yaml/v2
go.yaml.in/yaml/v3
go4.org
golang.org/x/crypto
golang.org/x/exp
golang.org/x/net
golang.org/x/oauth2
golang.org/x/sync
golang.org/x/sys
golang.org/x/term
golang.org/x/text
golang.org/x/time
google.golang.org/api
google.golang.org/genproto
google.golang.org/genproto/googleapis/api
google.golang.org/genproto/googleapis/rpc
google.golang.org/grpc
google.golang.org/protobuf
gopkg.in/evanphx/json-patch.v4
gopkg.in/inf.v0
gopkg.in/yaml.v3
k8s.io/api
k8s.io/apimachinery
k8s.io/client-go
k8s.io/klog/v2
k8s.io/kube-openapi
k8s.io/streaming
k8s.io/utils
sigs.k8s.io/json
sigs.k8s.io/randfill
sigs.k8s.io/structured-merge-diff/v7
sigs.k8s.io/yaml
`

func TestLegiondLinksOnlyItsClosure(t *testing.T) {
	t.Parallel()
	const modulePath = "github.com/sjawhar/legion/daemon"
	const appPackage = modulePath + "/internal/app"
	dir := testcheckout.Dir(t)
	mainFile, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Count(mainFile, []byte("\n"))
	if len(mainFile) > 0 && mainFile[len(mainFile)-1] != '\n' {
		lines++
	}
	if lines > 150 {
		t.Fatalf("legiond main.go has %d lines, want at most 150", lines)
	}
	targetFile, err := os.ReadFile(filepath.Join(dir, "..", "..", "..", "..", ".github", "go-release-targets.json"))
	if err != nil {
		t.Fatal(err)
	}
	var targets struct {
		Legion []string `json:"legion"`
	}
	if err := json.Unmarshal(targetFile, &targets); err != nil || len(targets.Legion) == 0 {
		t.Fatalf("read release archive targets: %v, %v", targets.Legion, err)
	}
	want := strings.Fields(legiondModules)
	if len(want) == 0 {
		t.Fatal("no expected daemon modules")
	}
	for _, target := range targets.Legion {
		goos, goarch, ok := strings.Cut(target, "/")
		if !ok || goos == "" || goarch == "" || strings.Contains(goarch, "/") {
			t.Fatalf("invalid legiond release target %q", target)
		}
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command("go", "list", "-deps", "-json=ImportPath,Imports,Module", ".")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+goarch)
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			var stderr strings.Builder
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			modules := make(map[string]bool)
			var imports []string
			dec := json.NewDecoder(stdout)
			for {
				var p struct {
					ImportPath string
					Imports    []string
					Module     *struct{ Path, Version string }
				}
				if err := dec.Decode(&p); err != nil {
					if err != io.EOF {
						_ = cmd.Process.Kill()
						_ = cmd.Wait()
						t.Fatalf("decode go list: %v", err)
					}
					break
				}
				if p.ImportPath == modulePath+"/cmd/legiond" {
					imports = p.Imports
				}
				if p.Module != nil && p.Module.Version != "" {
					modules[p.Module.Path] = true
				}
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("go list: %v: %s", err, stderr.String())
			}
			slices.Sort(imports)
			if !slices.Equal(imports, []string{appPackage, "os"}) {
				t.Fatalf("legiond imports = %v", imports)
			}
			var got []string
			for name := range modules {
				got = append(got, name)
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatalf("%s daemon modules changed\n got %v\nwant %v", target, got, want)
			}
		})
	}
}
