package gcp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"golang.org/x/net/http/httpguts"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/codegraphbases/readprofiles"
)

const dispatchBrokerCADir = "/etc/dispatch/broker-ca"

var configMapNameRule = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
var dispatchGitHubReadBrokerLabel = regexp.MustCompile(`^[a-zA-Z0-9_]([-a-zA-Z0-9_]*[a-zA-Z0-9_])?$`)

type dispatchBroker struct {
	url, proxyURL, caConfigMap, serviceAccount string
}

type dispatchGitHubRead struct {
	profile, repository, service, contentsProfile string
}

func resolveDispatchGitHubRead(args *DispatchArgs) (dispatchGitHubRead, error) {
	read := dispatchGitHubRead{
		profile:         strings.TrimSpace(args.GitHubReadBrokerProfile),
		repository:      strings.TrimSpace(args.GitHubReadRepository),
		service:         strings.TrimSpace(args.GitHubReadBrokerService),
		contentsProfile: strings.TrimSpace(args.MergeWindowContentsBrokerProfile),
	}
	if args.GitHubReadBrokerProfile == "" && args.GitHubReadRepository == "" && args.GitHubReadBrokerService == "" {
		if args.MergeWindowContentsBrokerProfile != "" {
			return dispatchGitHubRead{}, core.InputErrorf("mergeWindowContentsBrokerProfile", "mergeWindowContentsBrokerProfile needs the broker-backed GitHub reader")
		}
		return dispatchGitHubRead{}, nil
	}
	for _, in := range []struct{ name, value string }{
		{"githubReadBrokerProfile", read.profile},
		{"githubReadRepository", read.repository},
		{"githubReadBrokerService", read.service},
		{"agentSecretsUrl", args.AgentSecretsUrl},
		{"agentSecretsAudience", args.AgentSecretsAudience},
	} {
		if in.value == "" {
			return dispatchGitHubRead{}, core.InputErrorf(in.name, "%s is required for broker-backed GitHub reads", in.name)
		}
	}
	if err := refuseDispatchGitHubProfile("githubReadBrokerProfile", read.profile); err != nil {
		return dispatchGitHubRead{}, err
	}
	if holdsSpaceOrControl(args.AgentSecretsAudience) {
		return dispatchGitHubRead{}, core.InputErrorf("agentSecretsAudience",
			"agentSecretsAudience must name one broker audience, with no whitespace and no control character")
	}
	owner, name, _ := strings.Cut(read.repository, "/")
	nameWithoutGitSuffix := strings.TrimSuffix(strings.ToLower(name), ".git")
	target, err := cipherclient.NewGitHubRepositoryTarget(read.repository)
	if err != nil || nameWithoutGitSuffix == "" || nameWithoutGitSuffix == "." || nameWithoutGitSuffix == ".." {
		return dispatchGitHubRead{}, core.InputErrorf("githubReadRepository", "githubReadRepository must be a GitHub repository name (owner/name) with a valid name before any trailing .git")
	}
	if _, err := policy.ParseGitHubLogin(owner); err != nil {
		return dispatchGitHubRead{}, core.InputErrorf("githubReadRepository", "githubReadRepository must name a repository with an unreserved GitHub owner")
	}
	if !record.ValidService(read.service) {
		return dispatchGitHubRead{}, core.InputErrorf("githubReadBrokerService", "githubReadBrokerService must be a valid broker service name")
	}
	if read.service == policy.OwnerShared || read.service == "person" {
		return dispatchGitHubRead{}, core.InputErrorf("githubReadBrokerService", "githubReadBrokerService must name an unreserved broker service")
	}
	if args.Hostname == "default" {
		return dispatchGitHubRead{}, core.InputErrorf("hostname", "hostname must name a dedicated Kubernetes service account for broker-backed GitHub reads")
	}
	if args.AppPrivateKeySecretName != "" || args.AppPrivateKeySecretKey != "" {
		return dispatchGitHubRead{}, core.InputErrorf("githubReadBrokerProfile", "githubReadBrokerProfile cannot be used with a GitHub App private key")
	}
	for _, repo := range args.MergeWindowRepos {
		owner, name, _ := strings.Cut(repo, "/")
		if !target.Matches(owner, name) {
			return dispatchGitHubRead{}, core.InputErrorf("mergeWindowRepos", "mergeWindowRepos must name only the repository the broker-backed GitHub reader may read")
		}
	}
	for _, mode := range args.MergeBotModes {
		if mode != "off" {
			return dispatchGitHubRead{}, core.InputErrorf("mergeBotModes", "mergeBotModes must be off for a broker-backed read-only merge window")
		}
	}
	if len(args.MergeWindowCIGateRepos) > 0 {
		return dispatchGitHubRead{}, core.InputErrorf("mergeWindowCIGateRepos", "the merge window's GitHub labels need a writer; leave mergeWindowCIGateRepos unset with the read-only broker reader")
	}
	switch {
	case len(args.MergeWindowRepos) > 0 && read.contentsProfile == "":
		return dispatchGitHubRead{}, core.InputErrorf("mergeWindowContentsBrokerProfile", "mergeWindowContentsBrokerProfile is required for a broker-backed merge window")
	case len(args.MergeWindowRepos) == 0 && args.MergeWindowContentsBrokerProfile != "":
		return dispatchGitHubRead{}, core.InputErrorf("mergeWindowContentsBrokerProfile", "mergeWindowContentsBrokerProfile needs a configured merge window")
	case read.contentsProfile == read.profile:
		return dispatchGitHubRead{}, core.InputErrorf("mergeWindowContentsBrokerProfile", "mergeWindowContentsBrokerProfile must differ from githubReadBrokerProfile")
	}
	if read.contentsProfile != "" {
		if err := refuseDispatchGitHubProfile("mergeWindowContentsBrokerProfile", read.contentsProfile); err != nil {
			return dispatchGitHubRead{}, err
		}
	}
	return read, nil
}

func refuseDispatchGitHubReadBrokerURL(raw string, parsed *url.URL) error {
	if strings.Contains(raw, "$(") || strings.Contains(raw, "$$") {
		return core.InputErrorf("agentSecretsUrl", "agentSecretsUrl must not contain Kubernetes environment expansion syntax for broker-backed GitHub reads (not echoed)")
	}
	if !validDispatchGitHubReadBrokerHost(parsed) {
		return core.InputErrorf("agentSecretsUrl", "agentSecretsUrl must name a DNS host or IP address with a consistent HTTP authority for broker-backed GitHub reads (not echoed)")
	}
	if !cipherclient.TrustedBrokerURL(raw) {
		return core.InputErrorf("agentSecretsUrl", "agentSecretsUrl must be an https URL, or http on a loopback host, for broker-backed GitHub reads (not echoed)")
	}
	if port := parsed.Port(); port != "" || strings.HasSuffix(parsed.Host, ":") {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return core.InputErrorf("agentSecretsUrl", "agentSecretsUrl must omit the port or specify a port from 1 to 65535 for broker-backed GitHub reads (not echoed)")
		}
	}
	return nil
}

func validDispatchGitHubReadBrokerHost(parsed *url.URL) bool {
	host := parsed.Hostname()
	if strings.HasPrefix(parsed.Host, "[") {
		_, _, err := net.SplitHostPort(net.JoinHostPort(host, "0"))
		return err == nil && httpguts.ValidHostHeader(parsed.Host) && strings.Count(host, "%") <= 1
	}
	if strings.ContainsFunc(host, func(c rune) bool { return c > unicode.MaxASCII }) {
		host = dispatchGitHubReadBrokerDNSHost(parsed)
	} else if !httpguts.ValidHostHeader(parsed.Host) {
		return false
	}
	if strings.Trim(host, "0123456789.") == "" {
		_, err := netip.ParseAddr(host)
		return err == nil
	}
	host = strings.TrimSuffix(host, ".")
	if len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) > 63 || !dispatchGitHubReadBrokerLabel.MatchString(label) {
			return false
		}
	}
	return true
}

type dispatchBrokerDialAddress string

func (dispatchBrokerDialAddress) Error() string {
	return "stopped before connecting to the Dispatch broker"
}

func dispatchGitHubReadBrokerDNSHost(parsed *url.URL) string {
	request := &http.Request{
		Method: http.MethodGet,
		URL:    &url.URL{Scheme: parsed.Scheme, Host: parsed.Host},
		Header: make(http.Header),
	}
	var wire bytes.Buffer
	if err := request.Write(&wire); err != nil {
		return ""
	}
	written, err := http.ReadRequest(bufio.NewReader(&wire))
	if err != nil {
		return ""
	}
	wireHost := (&url.URL{Host: written.Host}).Hostname()
	transport := &http.Transport{
		DialContext: func(_ context.Context, _, address string) (net.Conn, error) {
			return nil, dispatchBrokerDialAddress(address)
		},
	}
	_, err = transport.RoundTrip(request)
	dial, ok := errors.AsType[dispatchBrokerDialAddress](err)
	if !ok {
		return ""
	}
	dialHost, _, err := net.SplitHostPort(string(dial))
	if err != nil || dialHost != wireHost {
		return ""
	}
	return dialHost
}

func refuseDispatchGitHubProfile(input, profile string) error {
	if _, err := policy.NameToSlug(profile); err != nil {
		return core.InputErrorf(input, "%s: %v", input, err)
	}
	if _, _, word := policy.WordName(profile); word || profile == oauthwire.AirlockResultsName {
		return core.InputErrorf(input, "%s must name an unreserved broker profile that releases GitHub installation details directly", input)
	}
	return nil
}

// refuseDispatchSchedulerGitHubRead holds a scheduler entry's read profiles to what the scheduler
// refuses at startup (refuseCodegraphGitHubRead in cmd/dispatch): owner=PROFILE entries as
// readprofiles.Parse reads them, each profile an unreserved broker name apart from the serving and
// builder profiles, each private source a normalized repository whose owner an entry names, its own
// broker service, a login with its own projected ServiceAccount token, and the airlock proxy it
// reads every repository through.
func refuseDispatchSchedulerGitHubRead(s dispatchSettings, env map[string]string, refuse func(string, ...any) error) error {
	const profilesEnv, serviceEnv, sourcesEnv = readprofiles.Setting, dispatchCodegraphGitHubReadServiceEnv, "DISPATCH_CODEGRAPH_PRIVATE_SOURCES"
	raw, service := strings.TrimSpace(env[profilesEnv]), strings.TrimSpace(env[serviceEnv])
	if raw == "" {
		return refuse("%s is required with %s", profilesEnv, serviceEnv)
	}
	entries, err := readprofiles.Parse(raw)
	if err != nil {
		return refuse("%s: %v", profilesEnv, err)
	}
	builder := strings.TrimSpace(env["DISPATCH_CODEGRAPH_BROKER_PROFILE"])
	owners := map[string]bool{}
	for _, entry := range entries {
		owners[entry.Owner] = true
		if refuseDispatchGitHubProfile(profilesEnv, entry.Profile) != nil || entry.Profile == s.githubRead.profile || entry.Profile == s.githubRead.contentsProfile || entry.Profile == builder {
			return refuse("%s: the profile of entry %d must name an unreserved broker profile distinct from the serving and builder profiles", profilesEnv, entry.Position)
		}
	}
	switch {
	case service == "":
		return refuse("%s is required with %s", serviceEnv, profilesEnv)
	case !record.ValidService(service) || service == policy.OwnerShared || service == "person" || service == s.githubRead.service:
		return refuse("%s must name the scheduler's own broker service", serviceEnv)
	}
	n := 0
	for repo := range strings.SplitSeq(env[sourcesEnv], ",") {
		n++
		if repo = strings.TrimSpace(repo); repo == "" {
			continue
		}
		if !readprofiles.ValidSource(repo) {
			return refuse("%s must name normalized GitHub repositories (github.com/owner/name) with %s: entry %d is not one (not echoed)", sourcesEnv, profilesEnv, n)
		}
		if !owners[readprofiles.Owner(repo)] {
			return refuse("%s lists %s, whose owner no entry of %s names: the scheduler could not read it", sourcesEnv, repo, profilesEnv)
		}
	}
	switch {
	case s.agentSecretsURL == "":
		return core.InputErrorf("agentSecretsUrl", "agentSecretsUrl and agentSecretsAudience are required for %s: the scheduler logs in to the broker with its own projected ServiceAccount token", profilesEnv)
	case s.broker.url == "":
		return core.InputErrorf("brokerProxyUrl", "brokerUrl, brokerProxyUrl and brokerCaConfigMap are required for %s: the scheduler reads GitHub only through the airlock proxy", profilesEnv)
	}
	parsed, err := url.Parse(s.agentSecretsURL)
	if err != nil {
		return core.InputErrorf("agentSecretsUrl", "agentSecretsUrl must be an absolute URL (not echoed)")
	}
	return refuseDispatchGitHubReadBrokerURL(s.agentSecretsURL, parsed)
}

func (r dispatchGitHubRead) env() corev1.EnvVarArray {
	if r.profile == "" {
		return nil
	}
	env := corev1.EnvVarArray{
		valueEnv("DISPATCH_GITHUB_READ_BROKER_PROFILE", r.profile),
		valueEnv("DISPATCH_GITHUB_READ_REPOSITORY", r.repository),
		valueEnv("DISPATCH_GITHUB_READ_BROKER_SERVICE", r.service),
	}
	if r.contentsProfile != "" {
		env = append(env, valueEnv("DISPATCH_MERGE_WINDOW_CONTENTS_BROKER_PROFILE", r.contentsProfile))
	}
	return env
}

func resolveDispatchBroker(args *DispatchArgs) (dispatchBroker, error) {
	inputs := []struct{ name, value string }{
		{"brokerUrl", args.BrokerUrl}, {"brokerProxyUrl", args.BrokerProxyUrl}, {"brokerCaConfigMap", args.BrokerCaConfigMap},
	}
	var unset []string
	for _, in := range inputs {
		if in.value == "" {
			unset = append(unset, in.name)
		}
	}
	switch len(unset) {
	case len(inputs):
		if args.BrokerServiceAccount != nil {
			return dispatchBroker{}, core.InputErrorf("brokerServiceAccount", "brokerServiceAccount requires brokerUrl, brokerProxyUrl and brokerCaConfigMap")
		}
		return dispatchBroker{}, nil
	case 0:
	default:
		listed := strings.Join(unset[:len(unset)-1], ", ")
		if listed != "" {
			listed += " and "
		}
		return dispatchBroker{}, core.InputErrorf(unset[0], "brokerUrl, brokerProxyUrl and brokerCaConfigMap are set together or not at all: %s%s unset", listed, unset[len(unset)-1])
	}
	for _, in := range inputs[:2] {
		parsed, err := url.Parse(in.value)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || urlCarriesExtras(in.value, parsed) {
			return dispatchBroker{}, core.InputErrorf(in.name, "%s must be an absolute http(s) URL with no user, password, query or fragment, as Dispatch requires of it (not echoed)", in.name)
		}
	}
	if !cipherclient.TrustedBrokerURL(args.BrokerUrl) {
		return dispatchBroker{}, core.InputErrorf("brokerUrl", "brokerUrl must be an https URL, or http on a loopback host, since Dispatch sends its identity token there (not echoed)")
	}
	if parsed, err := url.Parse(args.BrokerUrl); err != nil || strings.Trim(parsed.Path, "/") != "" {
		return dispatchBroker{}, core.InputErrorf("brokerUrl", "brokerUrl must have no path: Dispatch builds every broker request on it (not echoed)")
	}
	if !configMapNameRule.MatchString(args.BrokerCaConfigMap) {
		return dispatchBroker{}, core.InputErrorf("brokerCaConfigMap", "brokerCaConfigMap must be a ConfigMap's name: lowercase letters, digits, '-' and '.', at most 253 characters")
	}
	var account string
	if args.BrokerServiceAccount != nil {
		account = strings.TrimSpace(*args.BrokerServiceAccount)
		if account == "" {
			return dispatchBroker{}, core.InputErrorf("brokerServiceAccount", "brokerServiceAccount must not be blank")
		}
	}
	return dispatchBroker{url: args.BrokerUrl, proxyURL: args.BrokerProxyUrl, caConfigMap: args.BrokerCaConfigMap, serviceAccount: account}, nil
}

func (b dispatchBroker) pod() (corev1.EnvVarArray, corev1.VolumeMountArray, corev1.VolumeArray) {
	if b.url == "" {
		return nil, nil, nil
	}
	env := corev1.EnvVarArray{
		valueEnv("DISPATCH_BROKER_URL", b.url),
		valueEnv("DISPATCH_BROKER_PROXY_URL", b.proxyURL),
		valueEnv("DISPATCH_BROKER_CA_FILE", dispatchBrokerCADir+"/ca.crt"),
	}
	mounts := corev1.VolumeMountArray{corev1.VolumeMountArgs{Name: pulumi.String("broker-ca"), MountPath: pulumi.String(dispatchBrokerCADir), ReadOnly: pulumi.Bool(true)}}
	volumes := corev1.VolumeArray{corev1.VolumeArgs{Name: pulumi.String("broker-ca"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{
		Name:  pulumi.String(b.caConfigMap),
		Items: corev1.KeyToPathArray{corev1.KeyToPathArgs{Key: pulumi.String("ca.crt"), Path: pulumi.String("ca.crt")}},
	}}}
	return env, mounts, volumes
}
