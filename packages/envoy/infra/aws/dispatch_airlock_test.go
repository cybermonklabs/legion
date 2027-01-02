package aws_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/testexec"
)

const (
	airlockBroker       = "https://broker.example"
	airlockProxy        = "https://airlock.internal.example:13381"
	airlockCA           = "arn:aws:secretsmanager:us-west-2:123456789012:secret:example/airlock-ca-AbCdEf"
	airlockAudience     = "example-broker-machine"
	airlockBrokerSource = "urn:pulumi:s::p::envoy-infra:aws:SecretsBroker::example-broker"
)

func dispatchAirlockInputs(t *testing.T, airlock map[string]property.Value) map[string]property.Value {
	t.Helper()
	fields := map[string]property.Value{"audience": property.New(airlockAudience)}
	for key, value := range map[string]string{
		"brokerUrl": airlockBroker, "proxyUrl": airlockProxy, "caCertificateSecretArn": airlockCA,
	} {
		fields[key] = property.New(value).WithDependencies([]resource.URN{airlockBrokerSource})
	}
	for key, value := range airlock {
		fields[key] = value
	}
	in := inputs(t, *seedDispatchArgs(), fromUpstream)
	in["airlock"] = property.New(property.NewMap(fields))
	return in
}

func dispatchAirlockChildren(t *testing.T) map[string]pulumitest.Registration {
	t.Helper()
	m, _, err := constructDispatchFrom(t, "dispatch", dispatchAirlockInputs(t, nil))
	require.NoError(t, err)
	return childrenOf(t, m)
}

func TestDispatchConstructTakesTheAirlockFromBrokerOutputs(t *testing.T) {
	children := dispatchAirlockChildren(t)
	env, secrets := dispatchContainerOf(t, children)
	require.Equal(t, airlockBroker, env["DISPATCH_BROKER_URL"])
	require.Equal(t, airlockProxy, env["DISPATCH_BROKER_PROXY_URL"])
	require.True(t, filepath.IsAbs(env["DISPATCH_BROKER_CA_FILE"]))
	require.NotEmpty(t, env["DISPATCH_BROKER_AWS_TOKEN_FILE"])
	require.Contains(t, children["dispatch-task"].RPC.GetPropertyDependencies()["containerDefinitions"].GetUrns(), airlockBrokerSource)
	found := false
	for _, valueFrom := range secrets {
		found = found || valueFrom == airlockCA
	}
	require.True(t, found, "Dispatch's container needs the trust bundle from its Secrets Manager reference")
	read := children["dispatch-execution-secrets-read"]
	require.Contains(t, read.Inputs["policy"].StringValue(), `"`+airlockCA+`"`)
	require.Contains(t, read.RPC.GetPropertyDependencies()["policy"].GetUrns(), airlockBrokerSource)
}

func TestDispatchAirlockConnectsSharedVPC(t *testing.T) {
	brokerMocks, brokerResponse, err := constructBroker(t, map[string]property.Value{
		"vpcId":             fromUpstream("vpc-example"),
		"subnetIds":         brokerStrings("subnet-a", "subnet-b"),
		"profilesSecretArn": fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"),
		"airlock":           brokerObject(brokerAirlockTestSettings()),
	}, false)
	require.NoError(t, err)
	brokerChildren := brokerConstructChildren(t, brokerMocks)
	balancer := brokerChildren["agent-secrets-airlock-nlb"]
	require.NotNil(t, balancer.RPC)
	dependency := resource.URN(balancer.RPC.GetParent())
	group := brokerResponse.State.Get("airlockSecurityGroupId")
	if !group.IsString() {
		t.Error("broker Construct must export Airlock group to the caller")
		group = property.New(balancer.Inputs["securityGroups"].ArrayValue()[0].StringValue())
	}
	proxyGroup := group.AsString()
	require.NotEmpty(t, proxyGroup)
	in := dispatchAirlockInputs(t, map[string]property.Value{
		"brokerUrl":              brokerResponse.State.Get("brokerUrl").WithDependencies([]resource.URN{dependency}),
		"proxyUrl":               brokerResponse.State.Get("airlockProxyUrl").WithDependencies([]resource.URN{dependency}),
		"caCertificateSecretArn": brokerResponse.State.Get("airlockCaCertificateSecretArn").WithDependencies([]resource.URN{dependency}),
		"proxySecurityGroupId":   group.WithDependencies([]resource.URN{dependency}),
	})
	m, response, err := constructDispatchFrom(t, "dispatch", in)
	require.NoError(t, err)
	children := childrenOf(t, m)
	taskGroup := response.State.Get("taskSecurityGroupId").AsString()
	require.NotEmpty(t, taskGroup)
	var routes []pulumitest.Registration
	for _, child := range children {
		if child.Type != "aws:ec2/securityGroupRule:SecurityGroupRule" {
			continue
		}
		group, source := child.Inputs["securityGroupId"], child.Inputs["sourceSecurityGroupId"]
		if (group.IsString() && group.StringValue() == proxyGroup) || (source.IsString() && source.StringValue() == proxyGroup) {
			routes = append(routes, child)
		}
	}
	require.Len(t, routes, 2, "only the Dispatch task group and the Airlock group exchange traffic on the proxy port")
	directions := make(map[string][]string)
	for _, route := range routes {
		p := route.Inputs
		require.Equal(t, "tcp", p["protocol"].StringValue())
		require.Equal(t, 13381.0, p["fromPort"].NumberValue())
		require.Equal(t, 13381.0, p["toPort"].NumberValue())
		require.NotContains(t, p, resource.PropertyKey("cidrBlocks"))
		require.NotContains(t, p, resource.PropertyKey("ipv6CidrBlocks"))
		directions[p["type"].StringValue()] = []string{p["securityGroupId"].StringValue(), p["sourceSecurityGroupId"].StringValue()}
		requireWaitsFor(t, children, "dispatch-service", route.Name)
		require.Contains(t, route.RPC.GetDependencies(), string(dependency))
	}
	require.Equal(t, []string{taskGroup, proxyGroup}, directions["egress"])
	require.Equal(t, []string{proxyGroup, taskGroup}, directions["ingress"])
	role := response.State.Get("taskRoleArn")
	require.True(t, role.IsString(), "Dispatch must export the role ECS assumes")
	taskRole := role.AsString()
	require.NotEmpty(t, taskRole)
	require.Equal(t, children["dispatch-task"].Inputs["taskRoleArn"].StringValue(), taskRole)
}

func TestDispatchAirlockDecryptsOnlyItsBundle(t *testing.T) {
	const bundleKey = "arn:aws:kms:us-west-2:123456789012:key/181d1341-67f2-4af1-86e2-2028877939f0"
	for _, tc := range []struct {
		name, key string
		reject    bool
	}{
		{name: "AWS-managed key"},
		{name: "customer-managed key", key: bundleKey},
		{name: "an alias is not an exact key ARN", key: "arn:aws:kms:us-west-2:123456789012:alias/example", reject: true},
		{name: "a key in another region cannot decrypt this secret", key: strings.Replace(bundleKey, "us-west-2", "us-east-1", 1), reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]property.Value{"caCertificateSecretArn": property.New(airlockCA)}
			if tc.key != "" {
				fields["caCertificateKmsKeyArn"] = property.New(tc.key)
			}
			m, _, err := constructDispatchFrom(t, "dispatch", dispatchAirlockInputs(t, fields))
			if tc.reject {
				require.Error(t, err)
				require.Empty(t, m.Registrations())
				fields["caCertificateKmsKeyArn"] = property.New(bundleKey)
				repaired, _, err := constructDispatchFrom(t, "dispatch", dispatchAirlockInputs(t, fields))
				require.NoError(t, err)
				require.NotEmpty(t, childrenOf(t, repaired))
				return
			}
			require.NoError(t, err)
			children := childrenOf(t, m)
			task := children["dispatch-task"]
			execution := rolePoliciesForTask(t, children, task, "executionRoleArn")
			app := rolePoliciesForTask(t, children, task, "taskRoleArn")
			_, secrets := dispatchContainerOf(t, children)
			certificate, ok := secrets["DISPATCH_AIRLOCK_CA_PEM"]
			require.True(t, ok)
			require.Equal(t, airlockCA, certificate)
			request := map[string][]string{
				"kms:ViaService":                  {"secretsmanager.us-west-2.amazonaws.com"},
				"kms:EncryptionContext:SecretARN": {certificate},
			}
			require.Equal(t, tc.key != "", execution.allows(t, "kms:Decrypt", bundleKey, request))
			require.False(t, app.allows(t, "kms:Decrypt", bundleKey, request))
			require.False(t, execution.allows(t, "kms:Encrypt", bundleKey, request))
			require.False(t, execution.allows(t, "kms:Decrypt", strings.Replace(bundleKey, "181d1341", "181d1342", 1), request))
			viaService := request["kms:ViaService"]
			delete(request, "kms:ViaService")
			require.False(t, execution.allows(t, "kms:Decrypt", bundleKey, request))
			request["kms:ViaService"] = viaService
			request["kms:EncryptionContext:SecretARN"] = []string{strings.Replace(certificate, "AbCdEf", "OtherA", 1)}
			require.False(t, execution.allows(t, "kms:Decrypt", bundleKey, request))
			if tc.key != "" {
				requireWaitsFor(t, children, "dispatch-task", "dispatch-execution-airlock-decrypt")
			}
		})
	}
}

type taskIAMStatements []struct {
	Action, Resource any
	Effect           string
	Condition        map[string]map[string]any
}

func rolePoliciesForTask(t *testing.T, children map[string]pulumitest.Registration, task pulumitest.Registration, roleProperty string) taskIAMStatements {
	t.Helper()
	require.NotNil(t, task.RPC)
	roles := task.RPC.GetPropertyDependencies()[roleProperty].GetUrns()
	require.NotEmpty(t, roles)
	var statements taskIAMStatements
	managedExecution := false
	for _, child := range children {
		if !slices.ContainsFunc(child.RPC.GetPropertyDependencies()["role"].GetUrns(), func(urn string) bool {
			return slices.Contains(roles, urn)
		}) {
			continue
		}
		if child.Type == "aws:iam/rolePolicyAttachment:RolePolicyAttachment" {
			require.Equal(t, ecsTaskExecutionPolicyArn, child.Inputs["policyArn"].StringValue())
			managedExecution = true
		}
		if child.Type != "aws:iam/rolePolicy:RolePolicy" {
			continue
		}
		var document struct{ Statement taskIAMStatements }
		require.NoError(t, json.Unmarshal([]byte(child.Inputs["policy"].StringValue()), &document))
		statements = append(statements, document.Statement...)
	}
	require.True(t, len(statements) > 0 || managedExecution, "read the inline or managed execution policy for %s", roleProperty)
	return statements
}

func iamValues(value any) []string {
	switch v := value.(type) {
	case string:
		return []string{v}
	case []any:
		var values []string
		for _, entry := range v {
			values = append(values, fmt.Sprint(entry))
		}
		return values
	default:
		return []string{fmt.Sprint(v)}
	}
}

func iamMatches(pattern any, value string) bool {
	for _, pattern := range iamValues(pattern) {
		pattern = strings.NewReplacer(`\*`, `.*`, `\?`, `.`).Replace(regexp.QuoteMeta(pattern))
		if regexp.MustCompile("^" + pattern + "$").MatchString(value) {
			return true
		}
	}
	return false
}

func (ss taskIAMStatements) allows(t *testing.T, action, resource string, request map[string][]string) bool {
	t.Helper()
	allowed := false
	for _, rule := range ss {
		if !iamMatches(rule.Action, action) || !iamMatches(rule.Resource, resource) {
			continue
		}
		matches := true
		for operator, entries := range rule.Condition {
			for key, value := range entries {
				observed, present := request[key]
				expected := iamValues(value)
				switch operator {
				case "Null":
					matches = matches && slices.Contains(expected, strconv.FormatBool(!present))
				case "StringEquals", "NumericEquals":
					matches = matches && present && len(observed) == 1 && slices.Contains(expected, observed[0])
				case "NumericLessThanEquals":
					require.Len(t, expected, 1)
					maximum, err := strconv.Atoi(expected[0])
					require.NoError(t, err)
					if len(observed) != 1 {
						matches = false
						continue
					}
					duration, err := strconv.Atoi(observed[0])
					matches = matches && err == nil && duration <= maximum
				case "StringEqualsIfExists":
					matches = matches && (!present || len(observed) == 1 && slices.Contains(expected, observed[0]))
				case "ForAllValues:StringEquals":
					for _, input := range observed {
						matches = matches && slices.Contains(expected, input)
					}
				default:
					t.Fatalf("condition %s on a statement matching %s has no evaluator", operator, action)
				}
			}
		}
		if matches && rule.Effect == "Deny" {
			return false
		}
		allowed = allowed || matches && rule.Effect == "Allow"
	}
	return allowed
}

func brokerAirlockTestSettings() map[string]property.Value {
	return map[string]property.Value{
		"caCertificateSecretArn": fromUpstream(airlockCA),
		"caKeySecretArn":         fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/ca-key-AbCdEf"),
		"certificateArn":         fromUpstream("arn:aws:acm:us-west-2:123456789012:certificate/example-proxy"),
		"hostname":               property.New("airlock.internal.example"),
		"privateZoneId":          fromUpstream("ZEXAMPLE"),
		"clientSecurityGroupIds": brokerStrings("sg-other-authorized-client"),
	}
}

func TestSecretsBrokerAirlockNamesFitELBv2(t *testing.T) {
	const name = "example-secrets-broker"
	baseline, _, err := constructBrokerNamed(t, name, nil, false)
	require.NoError(t, err)
	m, _, err := constructBrokerNamed(t, name, map[string]property.Value{
		"profilesSecretArn": fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"),
		"airlock":           brokerObject(brokerAirlockTestSettings()),
	}, false)
	require.NoError(t, err)
	for _, pair := range []struct {
		resourceType, api, airlock string
	}{
		{"aws:lb/loadBalancer:LoadBalancer", "broker-alb", "airlock-nlb"},
		{"aws:lb/targetGroup:TargetGroup", "broker-target-group", "airlock-target-group"},
	} {
		t.Run(pair.airlock, func(t *testing.T) {
			api := baseline.Named(t, pair.resourceType, name+"-"+pair.api).Inputs["name"]
			require.True(t, api.IsString())
			require.Equal(t, api, m.Named(t, pair.resourceType, name+"-"+pair.api).Inputs["name"])
			logical := name + "-" + pair.airlock
			physical := m.Named(t, pair.resourceType, logical).Inputs["name"]
			require.True(t, physical.IsString(),
				"%s has no explicit AWS name, and the Pulumi default with its hyphen and seven-character suffix takes %d characters (limit 32)",
				logical, len(logical)+8)
			require.Regexp(t, `^[A-Za-z0-9](?:[A-Za-z0-9-]{0,30}[A-Za-z0-9])?$`, physical.StringValue())
			require.NotEqual(t, api.StringValue(), physical.StringValue(), "Airlock and API need separate AWS names")
			if pair.airlock == "airlock-nlb" {
				require.False(t, strings.HasPrefix(physical.StringValue(), "internal-"))
			}
		})
	}
}

func TestSecretsBrokerAirlockReleasesTrustForAnIndependentTLSProxy(t *testing.T) {
	const rootsArn = "arn:aws:secretsmanager:us-west-2:123456789012:secret:example/proxy+roots_=@.pem-AbCdEf"
	settings := brokerAirlockTestSettings()
	settings["releaseRootsSecretArn"] = fromUpstream(rootsArn)
	m, _, err := constructBroker(t, map[string]property.Value{
		"profilesSecretArn": fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"),
		"airlock":           brokerObject(settings),
	}, false)
	require.NoError(t, err)
	children := brokerConstructChildren(t, m)
	requireEventStoreGrant(t, children["agent-secrets-broker-task-read-files"].Inputs["policy"].StringValue(), "secretsmanager:GetSecretValue", rootsArn, true)
	requireEventStoreGrant(t, children["agent-secrets-broker-task-read-files"].Inputs["policy"].StringValue(), "secretsmanager:GetSecretValue",
		strings.Replace(rootsArn, "AbCdEf", "GhIjKl", 1), false)
	app := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker").env()
	file := app["BROKER_PROXY_RELEASE_ROOTS_FILE"]
	require.True(t, filepath.IsAbs(file), "the broker must load the public roots from the materialized file")

	entrance := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect && r.Host == "git.example:443" {
			w.Header().Set("X-Connect-Receipt", "independent-proxy")
		}
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	defer entrance.Close()
	rootPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: entrance.Certificate().Raw})
	dir, mount := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "root.pem"), rootPEM, 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "aws"), []byte(`#!/bin/sh
set -eu
[ "$1 $2 $3" = "secretsmanager get-secret-value --secret-id" ]
case "$4" in
    "$ROOTS_ARN") cat "$ROOTS_PEM" ;;
    *) printf 'other secret\n' ;;
esac
`), 0700))
	files := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker-files")
	env := files.env()
	env["BROKER_FILES_DIR"], env["BROKER_FILES_GID"] = mount, strconv.Itoa(os.Getgid())
	env["BROKER_PROCESS_LOCK_DIR"] = t.TempDir()
	env["ROOTS_PEM"], env["ROOTS_ARN"] = filepath.Join(dir, "root.pem"), rootsArn
	env["PATH"] = dir + ":" + os.Getenv("PATH")
	cmd := exec.CommandContext(t.Context(), files.EntryPoint[0], append(slices.Clone(files.EntryPoint[1:]), files.Command...)...)
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	data, err := os.ReadFile(filepath.Join(mount, filepath.Base(file)))
	require.NoError(t, err)
	block, remainder := pem.Decode(data)
	require.NotNil(t, block)
	require.Equal(t, "CERTIFICATE", block.Type)
	require.Empty(t, strings.TrimSpace(string(remainder)))
	releaseRoot, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)

	certFile, keyFile := fixtureSigningCA(t, dir)
	connect := func(opts proxy.AuthorityOptions) string {
		authority, err := proxy.NewAuthority(certFile, keyFile, opts)
		require.NoError(t, err)
		roots := x509.NewCertPool()
		require.True(t, roots.AppendCertsFromPEM([]byte(authority.ReleaseRoots())))
		endpoint, err := url.Parse(entrance.URL)
		require.NoError(t, err)
		var receipt string
		client := &http.Client{Transport: &http.Transport{
			Proxy:           http.ProxyURL(endpoint),
			TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
			OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, r *http.Response) error {
				receipt = r.Header.Get("X-Connect-Receipt")
				return nil
			},
		}}
		defer client.CloseIdleConnections()
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://git.example/unique-fixture", nil)
		require.NoError(t, err)
		_, err = client.Do(request)
		require.Error(t, err, "the fixture proxy demands authorization")
		return receipt
	}
	require.Empty(t, connect(proxy.AuthorityOptions{}), "a grant carrying only the signing root cannot establish proxy TLS")
	require.Equal(t, "independent-proxy", connect(proxy.AuthorityOptions{ReleaseRoots: []*x509.Certificate{releaseRoot}}))
}

func fixtureSigningCA(t *testing.T, dir string) (string, string) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	now := time.Now()
	root := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fixture Airlock signing root"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign,
	}
	certificate, err := x509.CreateCertificate(rand.Reader, root, root, public, private)
	require.NoError(t, err)
	key, err := x509.MarshalPKCS8PrivateKey(private)
	require.NoError(t, err)
	certFile, keyFile := filepath.Join(dir, "signing.pem"), filepath.Join(dir, "signing.key")
	require.NoError(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate}), 0600))
	require.NoError(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0600))
	return certFile, keyFile
}

func TestSecretsBrokerAirlockChecksTheProxySocket(t *testing.T) {
	settings := brokerAirlockTestSettings()
	m, response, err := constructBroker(t, map[string]property.Value{
		"profilesSecretArn": fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"),
		"airlock":           brokerObject(settings),
	}, false)
	require.NoError(t, err)
	children := brokerConstructChildren(t, m)
	broker := renderedContainerOf(t, children, "agent-secrets-broker-task", "agent-secrets-broker")
	env := broker.env()
	_, proxyPort, err := net.SplitHostPort(env["BROKER_AIRLOCK_LISTEN_ADDR"])
	require.NoError(t, err)
	_, apiPort, err := net.SplitHostPort(env["BROKER_LISTEN_ADDR"])
	require.NoError(t, err)
	require.NotEqual(t, apiPort, proxyPort)
	target := children["agent-secrets-airlock-target-group"].Inputs
	check := target["healthCheck"].ObjectValue()
	port := check["port"].StringValue()
	if port == "traffic-port" {
		port = strconv.Itoa(int(target["port"].NumberValue()))
	}
	require.Equal(t, proxyPort, port, "an open API socket must not satisfy the Airlock health check")
	require.Equal(t, "TCP", check["protocol"].StringValue(), "the proxy accepts connections and has no HTTP readiness route")
	targetPort, err := strconv.Atoi(proxyPort)
	require.NoError(t, err)
	require.Contains(t, inputsOf(t, children, "agent-secrets-broker-service")["loadBalancers"], map[string]any{
		"targetGroupArn": children["agent-secrets-airlock-listener"].Inputs["defaultActions"].ArrayValue()[0].ObjectValue()["targetGroupArn"].StringValue(),
		"containerName":  "agent-secrets-broker",
		"containerPort":  float64(targetPort),
	})
	group := response.State.Get("airlockSecurityGroupId").AsString()
	require.NotEmpty(t, group)
	balancer := children["agent-secrets-airlock-nlb"].Inputs
	require.True(t, balancer["internal"].BoolValue())
	require.Len(t, balancer["securityGroups"].ArrayValue(), 1)
	require.Equal(t, group, balancer["securityGroups"].ArrayValue()[0].StringValue())

	delete(settings, "clientSecurityGroupIds")
	m, _, err = constructBroker(t, map[string]property.Value{
		"profilesSecretArn": fromUpstream("arn:aws:secretsmanager:us-west-2:123456789012:secret:example/profiles-AbCdEf"),
		"airlock":           brokerObject(settings),
	}, false)
	require.NoError(t, err, "Dispatch can own admission on the NLB group when it consumes the broker's outputs")
	require.NotContains(t, brokerConstructChildren(t, m), "agent-secrets-airlock-ingress-0")
}

func TestDispatchAirlockRejectsInvalidDependencies(t *testing.T) {
	for _, tc := range []struct{ field, value string }{
		{"proxyUrl", "http://airlock.internal.example:13381"},
		{"brokerUrl", "http://broker.example"},
		{"proxyUrl", "https://user:fixture-password@airlock.internal.example"},
		{"caCertificateSecretArn", ""},
		{"caCertificateSecretArn", "arn:aws:iam::123456789012:role/example"},
		{"caCertificateSecretArn", "arn:aws:secretsmanager:*:*:secret:example/airlock-ca-AbCdEf"},
		{"audience", " "},
	} {
		t.Run(tc.field+"="+tc.value, func(t *testing.T) {
			fields := map[string]property.Value{"brokerUrl": unknownFromUpstream("")}
			if tc.field == "brokerUrl" {
				fields = map[string]property.Value{"proxyUrl": unknownFromUpstream("")}
			}
			construct := func() (*pulumitest.Mocks, error) {
				m := defaultDispatchMocks(t)
				_, err := pulumitest.Construct(t, m, dispatchType, "dispatch", dispatchAirlockInputs(t, fields), true,
					map[tokens.Package]provider.ProviderReference{
						"aws":     {Urn: resource.URN(providerURN), ID: "example-aws-id"},
						"command": {Urn: "urn:pulumi:s::p::pulumi:providers:command::example-command", ID: "example-command-id"},
						"random":  {Urn: "urn:pulumi:s::p::pulumi:providers:random::example-random", ID: "example-random-id"},
					})
				return m, err
			}
			fields[tc.field] = property.New(tc.value)
			m, err := construct()
			require.Error(t, err)
			require.Empty(t, m.Registrations())
			require.NotContains(t, err.Error(), "fixture-password")
			delete(fields, tc.field)
			m, err = construct()
			require.NoError(t, err)
			require.True(t, childrenOf(t, m)["dispatch-task"].Inputs["containerDefinitions"].ContainsUnknowns())
		})
	}
}

func TestDispatchAirlockTokenDoesNotGateTaskHealth(t *testing.T) {
	children := dispatchAirlockChildren(t)
	env, _ := dispatchContainerOf(t, children)
	containerByName := make(map[string]map[string]any)
	for _, c := range containerDefinitions(t, children, "dispatch-task") {
		containerByName[c["name"].(string)] = c
	}
	tokenDir := filepath.Dir(env["DISPATCH_BROKER_AWS_TOKEN_FILE"])
	require.True(t, filepath.IsAbs(tokenDir))
	var tokenVolume string
	for _, entry := range containerByName["dispatch"]["mountPoints"].([]any) {
		mount := entry.(map[string]any)
		if mount["containerPath"] == tokenDir {
			require.Equal(t, true, mount["readOnly"])
			tokenVolume = mount["sourceVolume"].(string)
		}
	}
	require.NotEmpty(t, tokenVolume)
	requireRoleTokenWriter(t, containerByName["dispatch"], containerByName[tokenVolume], env["DISPATCH_BROKER_AWS_TOKEN_FILE"], airlockAudience)
	require.Contains(t, containerByName[tokenVolume]["mountPoints"], map[string]any{"containerPath": tokenDir, "sourceVolume": tokenVolume, "readOnly": false})
	require.Contains(t, inputsOf(t, children, "dispatch-task")["volumes"], map[string]any{"name": tokenVolume})

	task := children["dispatch-task"]
	taskRole := rolePoliciesForTask(t, children, task, "taskRoleArn")
	execution := rolePoliciesForTask(t, children, task, "executionRoleArn")
	request := map[string][]string{
		"sts:IdentityTokenAudience": {airlockAudience},
		"sts:DurationSeconds":       {"300"},
		"sts:SigningAlgorithm":      {"RS256"},
		"sts:SubjectMode":           {"AWSIdentity"},
	}
	const mint = "sts:GetWebIdentityToken"
	require.True(t, taskRole.allows(t, mint, "*", request))
	require.False(t, execution.allows(t, mint, "*", request))
	request["sts:DurationSeconds"] = []string{"3600"}
	assert.True(t, taskRole.allows(t, mint, "*", request), "the Dispatch task can mint the full-hour request")
	assert.False(t, execution.allows(t, mint, "*", request))
	request["sts:DurationSeconds"] = []string{"3601"}
	assert.False(t, taskRole.allows(t, mint, "*", request), "the Dispatch task cannot mint past one hour")
	request["sts:DurationSeconds"] = []string{"300"}
	require.False(t, taskRole.allows(t, "sts:AssumeRole", "arn:aws:iam::123456789012:role/fixture", request))
	request["sts:IdentityTokenAudience"] = []string{airlockAudience, "unlisted-audience"}
	require.False(t, taskRole.allows(t, mint, "*", request))
	delete(request, "sts:IdentityTokenAudience")
	require.False(t, taskRole.allows(t, mint, "*", request))
	requireWaitsFor(t, children, "dispatch-task", "dispatch-task-airlock-mint-token")
}

func requireRoleTokenWriter(t *testing.T, app, writer map[string]any, file, audience string) {
	t.Helper()
	require.NotNil(t, writer, "the application token file must have a writer")
	require.Equal(t, false, writer["essential"], "a dead writer must not stop the ECS task")
	deps, _ := app["dependsOn"].([]any)
	for _, dependency := range deps {
		d := dependency.(map[string]any)
		if d["containerName"] == writer["name"] {
			require.Equal(t, "START", d["condition"], "the app must start even before the first successful STS request")
		}
	}
	command := writer["command"].([]any)
	for option, value := range map[string]string{"--file": file, "--audience": audience} {
		i := slices.Index(command, any(option))
		require.GreaterOrEqual(t, i, 0)
		require.Less(t, i+1, len(command))
		require.Equal(t, value, command[i+1])
	}
}

func TestDispatchStartsOnceWithAnAirlockAndItsRoleAtNATS(t *testing.T) {
	t.Parallel()
	in := dispatchAirlockInputs(t, nil)
	in["natsAudience"] = property.New("fixture-nats-login")
	m, _, err := constructDispatchFrom(t, "dispatch", in)
	require.NoError(t, err)
	var rendered []json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(childrenOf(t, m)["dispatch-task"].Inputs["containerDefinitions"].StringValue()), &rendered))
	containers := map[string]listenerTaskContainer{}
	for _, raw := range rendered {
		var c listenerTaskContainer
		require.NoError(t, json.Unmarshal(raw, &c))
		containers[c.Name] = c
		if c.Name == "dispatch" {
			require.Equal(t, 2, strings.Count(string(raw), `"command": `), "the container has its own command once, and the one of its health check")
		}
	}
	dispatch := containers["dispatch"]
	env := dispatch.env(t)
	tokenFile := env["NATS_SERVICE_TOKEN_FILE"]
	require.Contains(t, containers, "dispatch-role-token-monitor")
	for writer, want := range map[string][]string{
		"dispatch-nats-token":    {"--audience", "fixture-nats-login", "--file", tokenFile},
		"dispatch-airlock-token": {"--audience", airlockAudience, "--file", env["DISPATCH_BROKER_AWS_TOKEN_FILE"]},
	} {
		require.Contains(t, containers, writer)
		require.Equal(t, want, containers[writer].Command[:4])
	}

	dir := t.TempDir()
	const bundle = "-----BEGIN CERTIFICATE-----\nfixture\n-----END CERTIFICATE-----\n"
	program, token := filepath.Join(dir, "envoy-dispatch"), filepath.Join(dir, "token")
	require.NoError(t, testexec.WriteFile(program, []byte("#!/bin/sh\ncat \"$TOKEN\" \"$DISPATCH_BROKER_CA_FILE\"\n"), 0o755))
	require.NoError(t, testexec.WriteFile(filepath.Join(dir, "sleep"), []byte("#!/bin/sh\necho from the writer > \"$TOKEN\"\n"), 0o755))
	local := strings.NewReplacer("/usr/local/bin/envoy-dispatch", program, tokenFile, token)
	var start []string
	for _, word := range slices.Concat(dispatch.EntryPoint, dispatch.Command) {
		start = append(start, local.Replace(word))
	}
	run := exec.CommandContext(t.Context(), start[0], start[1:]...)
	run.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "TOKEN=" + token,
		"DISPATCH_BROKER_CA_FILE=" + filepath.Join(dir, "trust", "ca.pem"), "DISPATCH_AIRLOCK_CA_PEM=" + bundle}
	said, err := run.CombinedOutput()
	require.NoError(t, err, "%s", said)
	require.Equal(t, "from the writer\n"+bundle, string(said), "Dispatch starts with the writer's token and the Airlock's certificates")
}

func TestDispatchAirlockBootstrapWritesOnlyTheTrustBundle(t *testing.T) {
	children := dispatchAirlockChildren(t)
	env, secrets := dispatchContainerOf(t, children)
	var certificateEnv string
	for name, valueFrom := range secrets {
		if valueFrom == airlockCA {
			certificateEnv = name
		}
	}
	require.NotEmpty(t, certificateEnv)
	require.True(t, filepath.IsAbs(env["DISPATCH_BROKER_CA_FILE"]))
	var command string
	for _, c := range containerDefinitions(t, children, "dispatch-task") {
		if c["name"] == "dispatch" {
			command = c["command"].([]any)[0].(string)
		}
	}
	require.NotEmpty(t, command)
	server := httptest.NewTLSServer(nil)
	defer server.Close()
	certificate := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	for _, tc := range []struct {
		name, bundle string
		valid        bool
	}{
		{"certificate bundle", certificate + certificate, true},
		{"certificate with a private key", certificate + string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("private-material")})), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			caFile := filepath.Join(home, "trust", "ca.pem")
			program := strings.NewReplacer("/home/envoy", home, "/usr/local/bin/envoy-dispatch", "/bin/true").Replace(command)
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-ec", program)
			cmd.Env = []string{"DISPATCH_BROKER_CA_FILE=" + caFile, certificateEnv + "=" + tc.bundle, "DISPATCH_LEGION_ENVOY_CONFIG={}"}
			out, err := cmd.CombinedOutput()
			if !tc.valid {
				require.Error(t, err)
				require.NoFileExists(t, caFile)
				require.NotContains(t, string(out), "private-material")
				return
			}
			require.NoError(t, err, "%s", out)
			got, err := os.ReadFile(caFile)
			require.NoError(t, err)
			require.Equal(t, tc.bundle, string(got))
			info, err := os.Stat(caFile)
			require.NoError(t, err)
			require.Equal(t, os.FileMode(0600), info.Mode().Perm())
		})
	}
}
