package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
)

const exitUsageError = 2

const (
	standS              = "s"
	standT              = "t"
	standGitHub         = "github"
	standGitHubTLS      = "github-tls"
	standGoogle         = "google"
	standMicrosoft      = "microsoft"
	standAWS            = "aws"
	standModel          = "model"
	standDispatch       = "dispatch"
	standMetadata       = "metadata"
	standCA             = "ca"
	standAnthropic      = "anthropic"
	standAnthropicToken = "anthropic-token"
	standIAM            = "iam"
)

var stands = []string{
	standS, standT, standGitHub, standGitHubTLS, standGoogle, standMicrosoft, standAWS,
	standModel, standDispatch, standMetadata, standCA, standAnthropic, standAnthropicToken, standIAM,
}

var plainStands = map[string]bool{
	standGitHub: true, standGoogle: true,
	standModel: true, standDispatch: true, standMetadata: true, standCA: true,
	standAnthropicToken: true, standIAM: true,
}

const upgradePath = "/socket"

const (
	defaultAWSKeyID     = "AKIA" + "STANDINKEY000000"
	defaultAWSSecretKey = standInAWSPhrase
	standInAWSPhrase    = "the-stand-in-aws-secret-access-key"
)

const standInGitHubAppID = "123456"

func writeGitHubAppKey(dir string) (string, *rsa.PublicKey, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", nil, fmt.Errorf("generate the stand-in GitHub App key: %w", err)
	}
	path := filepath.Join(dir, "github-app.pem")
	encoded := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		return "", nil, fmt.Errorf("write the stand-in GitHub App key: %w", err)
	}
	return path, &key.PublicKey, nil
}

const (
	standInOpenIssue = "ACME-1353"
	standInDoneIssue = "ACME-1200"
)

const (
	standInAnsweredAsk = "4f3c2a10-5b6d-4e7f-8a9b-0c1d2e3f4a5b"
	standInAskQuestion = "Let the judge spend the judged token on this issue's own runs?"
	standInAskAnswer   = "Yes, for the runs this issue names, up to the seconds the key's judge tag gives the judge."
)

const defaultAskAnsweredBy = "approver@example.test"

const standInSpec = `## Summary

The secrets broker asks one model whether a pending human-tier credential request should be
granted in the place of the person who decides it today.

## Requirements

- The judge decides a request for a key whose judge tag gives it seconds of it, with the key's
  guidance tag, and a person decides every other.
- The judge grants or denies, and a denial is final; a request it cannot decide goes to its
  person once.
- Every verdict is recorded against the request, with what the model was asked and answered.
`

func standInIssues() []proxyrulestest.DispatchIssue {
	return []proxyrulestest.DispatchIssue{
		{Key: standInOpenIssue, Title: "The secrets broker's model judge", Status: "in_progress", Spec: standInSpec},
		{Key: standInDoneIssue, Title: "The airlock's own local stack", Status: "done"},
	}
}

func standInAsks(answeredBy string) []proxyrulestest.DispatchAsk {
	return []proxyrulestest.DispatchAsk{{
		ID: standInAnsweredAsk, IssueKey: standInOpenIssue, State: "answered",
		Question: standInAskQuestion, Options: []string{"Let it", "Leave it to me"},
		AnsweredBy: answeredBy, Selected: []string{"Let it"}, Text: standInAskAnswer,
	}}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

type options struct {
	dir                      string
	addresses                standFlags
	hosts                    hostFlags
	installations            map[string]int64
	permissions              map[string]map[string]string
	repositories             map[string]int64
	installationRepositories map[string][]string
	personalTokens           map[string][]string
	googleLifetime           time.Duration
	githubLifetime           time.Duration
	awsKeyID                 string
	awsSecretKey             string
	awsSessionToken          string
	recordsAddress           string
	askAnsweredBy            string
	clockOffsetFile          string
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "front":
			return runFront(ctx, args[1:], stdout, stderr)
		case "enroll-pod":
			return runEnrollPod(ctx, args[1:], stdout, stderr)
		case "probe-private":
			return runProbePrivate(args[1:], stdout, stderr)
		case "probe-bound":
			return runProbeBound(args[1:], stdout, stderr)
		case "load":
			return runLoad(ctx, args[1:], stdout, stderr)
		case "google-directory":
			return runGoogleDirectory(ctx, args[1:], stdout, stderr)
		}
	}
	fs := flag.NewFlagSet("dev-airlock-stands", flag.ContinueOnError)
	fs.SetOutput(stderr)
	o := options{addresses: standFlags{flagName: "--address"}, hosts: hostFlags{}, installations: map[string]int64{}, permissions: map[string]map[string]string{},
		repositories: map[string]int64{}, personalTokens: map[string][]string{}, installationRepositories: map[string][]string{}}
	fs.StringVar(&o.dir, "dir", "", "write the authority's and the services' files into `<path>`, and with none a directory of this run's own")
	fs.Var(&o.addresses, "address", "bind `<stand>=<host:port>` at that address rather than 127.0.0.1 on a port the system picks; the host loopback is the first address at or above 127.0.0.2 that has the port free, which the report names (repeatable)")
	fs.Var(&o.hosts, "host", "add `<stand>=<name>`'s name or address to that stand's certificate (repeatable)")
	fs.Var(installationFlags{installations: o.installations}, "installation", "the GitHub stand answers `<owner>=<installation id>` as an installation of the App (repeatable)")
	fs.Var(permissionFlags{held: o.permissions}, "installation-permissions", "the App's installation on the owner of `<owner>=<permission>:<level>,...` holds those permissions, and nothing for an owner followed by nothing, in place of the stand's own map (repeatable)")
	fs.Var(installationRepositoryFlags{held: o.installationRepositories}, "installation-repositories", "the App's installation on the owner of `<owner>=<repo>,...` reaches those repositories, named without their owner (repeatable). The conversion's gate samples them for every account a converted profile names, and reports an account with none as a population it could not read")
	fs.Var(repositoryFlags{ids: o.repositories}, "repository", "the GitHub stand gives the repository of `<owner>/<repo>=<id>` that id, which GET /repositories/{id} and a node id on /graphql name it by (repeatable)")
	fs.Var(personalTokenFlags{tokens: o.personalTokens}, "personal-token", "the GitHub stand knows the token of `<owner>/<repo>=<token>`, which no installation minted, and lets it read that repository (repeatable, one repository each)")
	fs.DurationVar(&o.googleLifetime, "google-lifetime", time.Hour, "the Google stand's answer says the access token lasts `<duration>`")
	fs.DurationVar(&o.githubLifetime, "github-token-lifetime", time.Hour, "the GitHub stand's installation tokens last `<duration>`, so a check can make the broker mint a scope's token again")
	fs.StringVar(&o.recordsAddress, "records-address", "127.0.0.1:0", "serve the recording routes at `<host:port>`")
	awsKey := fs.String("aws-key", "", "the AWS stand verifies each call against `<key id>=<secret key>`, and with none a pair of its own")
	fs.StringVar(&o.awsSessionToken, "aws-session-token", "", "the AWS stand requires `<token>` as the X-Amz-Security-Token of each call; with none it refuses a call that carries any, which is the pair that has no session token")
	fs.StringVar(&o.askAnsweredBy, "ask-answered-by", defaultAskAnsweredBy, "the dispatch stand's one answered ask reads `<login>` as the person who answered it")
	fs.StringVar(&o.clockOffsetFile, "clock-offset-file", "", "date the ca stand's certificates by the system's clock moved by the Go duration `<path>` holds, read again for each one: the file the brokers' BROKER_PROXY_TEST_CLOCK_OFFSET_FILE names")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsageError
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "dev-airlock-stands: unexpected argument %q\n", fs.Arg(0))
		return exitUsageError
	}
	o.awsKeyID, o.awsSecretKey = defaultAWSKeyID, defaultAWSSecretKey
	if *awsKey != "" {
		keyID, secretKey, ok := strings.Cut(*awsKey, "=")
		if !ok || keyID == "" || secretKey == "" {
			fmt.Fprintln(stderr, "dev-airlock-stands: --aws-key wants <key id>=<secret key>")
			return exitUsageError
		}
		o.awsKeyID, o.awsSecretKey = keyID, secretKey
	}
	if o.googleLifetime <= 0 {
		fmt.Fprintf(stderr, "dev-airlock-stands: --google-lifetime %s is no lifetime\n", o.googleLifetime)
		return exitUsageError
	}
	if o.githubLifetime <= 0 {
		fmt.Fprintf(stderr, "dev-airlock-stands: --github-token-lifetime %s is no lifetime\n", o.githubLifetime)
		return exitUsageError
	}
	if len(o.installations) == 0 {
		o.installations["acme-org"] = 7
	}
	if len(o.installationRepositories) == 0 {
		o.installationRepositories["acme-org"] = []string{"proofs", "records", "a", "k1", "widgets"}
	}
	for _, owner := range slices.Sorted(maps.Keys(o.installationRepositories)) {
		if _, installed := o.installations[owner]; !installed {
			fmt.Fprintf(stderr, "dev-airlock-stands: --installation-repositories names %s, on which no --installation installs the App\n", owner)
			return exitUsageError
		}
	}
	for _, owner := range slices.Sorted(maps.Keys(o.permissions)) {
		if _, installed := o.installations[owner]; !installed {
			fmt.Fprintf(stderr, "dev-airlock-stands: --installation-permissions names %s, on which no --installation installs the App\n", owner)
			return exitUsageError
		}
	}
	return serve(ctx, o, stdout, stderr)
}

type standFlags struct {
	flagName string
	values   map[string]string
}

func (f *standFlags) String() string { return "" }

func (f *standFlags) Set(value string) error {
	stand, rest, ok := strings.Cut(value, "=")
	if !ok || rest == "" || !slices.Contains(stands, stand) {
		return fmt.Errorf("want <stand>=<value>, the stand one of %s", strings.Join(stands, ", "))
	}
	if _, twice := f.values[stand]; twice {
		return fmt.Errorf("%s names %s twice", f.flagName, stand)
	}
	if f.values == nil {
		f.values = map[string]string{}
	}
	f.values[stand] = rest
	return nil
}

type hostFlags struct {
	values map[string][]string
}

func (f *hostFlags) String() string { return "" }

func (f *hostFlags) Set(value string) error {
	stand, host, ok := strings.Cut(value, "=")
	if !ok || host == "" || !slices.Contains(stands, stand) {
		return fmt.Errorf("want <stand>=<name>, the stand one of %s", strings.Join(stands, ", "))
	}
	if f.values == nil {
		f.values = map[string][]string{}
	}
	f.values[stand] = append(f.values[stand], host)
	return nil
}

type installationFlags struct {
	installations map[string]int64
}

func (f installationFlags) String() string { return "" }

func (f installationFlags) Set(value string) error {
	owner, id, ok := strings.Cut(value, "=")
	if !ok || owner == "" {
		return errors.New("want <owner>=<installation id>")
	}
	installation, err := strconv.ParseInt(id, 10, 64)
	if err != nil || installation <= 0 {
		return fmt.Errorf("the installation id %q is no positive number", id)
	}
	if _, twice := f.installations[owner]; twice {
		return fmt.Errorf("--installation names %s twice", owner)
	}
	f.installations[owner] = installation
	return nil
}

// installationRepositoryFlags reads --installation-repositories, the repositories an
// installation reaches. They are named without their owner, as GitHub's installation listing
// gives them beside the full name it composes.
type installationRepositoryFlags struct {
	held map[string][]string
}

func (f installationRepositoryFlags) String() string { return "" }

func (f installationRepositoryFlags) Set(value string) error {
	owner, named, ok := strings.Cut(value, "=")
	if !ok || owner == "" {
		return errors.New("want <owner>=<repo>,...")
	}
	if _, twice := f.held[owner]; twice {
		return fmt.Errorf("--installation-repositories names %s twice", owner)
	}
	var repositories []string
	for _, name := range strings.Split(named, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			return fmt.Errorf("the repositories of %s hold an empty name", owner)
		}
		if strings.Contains(name, "/") {
			return fmt.Errorf("the repository %q of %s names an owner; name it without one", name, owner)
		}
		repositories = append(repositories, name)
	}
	f.held[owner] = repositories
	return nil
}

type standReport struct {
	Address  string `json:"address"`
	URL      string `json:"url"`
	Records  string `json:"records_url"`
	CertFile string `json:"cert_file,omitempty"`
}

type report struct {
	Dir                   string                 `json:"dir"`
	CACertFile            string                 `json:"ca_cert_file"`
	CAKeyFile             string                 `json:"ca_key_file"`
	ProxyRootFile         string                 `json:"proxy_root_file"`
	RecordsURL            string                 `json:"records_url"`
	ModelAnswerURL        string                 `json:"model_answer_url"`
	GitHubAnswerURL       string                 `json:"github_answer_url"`
	AnthropicAnswerURL    string                 `json:"anthropic_answer_url"`
	AnthropicTokensURL    string                 `json:"anthropic_tokens_url"`
	IAMTokensURL          string                 `json:"iam_tokens_url"`
	DispatchOpenIssue     string                 `json:"dispatch_open_issue"`
	DispatchDoneIssue     string                 `json:"dispatch_done_issue"`
	DispatchAnsweredAsk   string                 `json:"dispatch_answered_ask"`
	DispatchAskAnsweredBy string                 `json:"dispatch_ask_answered_by"`
	AWSKeyID              string                 `json:"aws_key_id"`
	AWSSecretKey          string                 `json:"aws_secret_key"`
	GitHubAppID           string                 `json:"github_app_id"`
	GitHubAppKeyFile      string                 `json:"github_app_key_file"`
	GitHubCommitSHA       string                 `json:"github_commit_sha"`
	GitHubGitRoot         string                 `json:"github_git_root"`
	GitHubCallsURL        string                 `json:"github_calls_url"`
	GitHubDropURL         string                 `json:"github_drop_url"`
	Stands                map[string]standReport `json:"stands"`
}

func serve(ctx context.Context, o options, stdout, stderr io.Writer) int {
	dir := o.dir
	if dir == "" {
		made, err := os.MkdirTemp("", "dev-airlock-stands-")
		if err != nil {
			fmt.Fprintf(stderr, "dev-airlock-stands: %v\n", err)
			return 1
		}
		dir = made
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands: %v\n", err)
		return 1
	}
	authority, err := proxyrulestest.NewAuthority("dev-airlock-stands authority")
	if err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands: %v\n", err)
		return 1
	}
	certFile, keyFile, err := authority.WriteFiles(dir)
	if err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands: %v\n", err)
		return 1
	}

	services := map[string]*proxyrulestest.Service{}
	defer func() {
		for _, service := range services {
			service.Close()
		}
	}()
	appKeyFile, appKey, err := writeGitHubAppKey(dir)
	if err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands: %v\n", err)
		return 1
	}
	out := report{
		Dir: dir, CACertFile: certFile, CAKeyFile: keyFile,
		AWSKeyID: o.awsKeyID, AWSSecretKey: o.awsSecretKey,
		GitHubAppID: standInGitHubAppID, GitHubAppKeyFile: appKeyFile, GitHubCommitSHA: proxyrulestest.GitHubCommitSHA,
		DispatchOpenIssue: standInOpenIssue, DispatchDoneIssue: standInDoneIssue,
		DispatchAnsweredAsk: standInAnsweredAsk, DispatchAskAnsweredBy: o.askAnsweredBy,
		Stands: map[string]standReport{},
	}
	for _, name := range stands {
		service, err := startStand(proxyrulestest.ServiceOptions{
			Addr:      o.addresses.values[name],
			Hosts:     append([]string{"127.0.0.1", "localhost"}, o.hosts.values[name]...),
			Authority: authority,
			Plain:     plainStands[name],
			Body:      "the " + name + " stand-in answered",
		})
		if err != nil {
			fmt.Fprintf(stderr, "dev-airlock-stands: the %s stand: %v\n", name, err)
			if errors.Is(err, syscall.EADDRINUSE) {
				_, port, _ := net.SplitHostPort(o.addresses.values[name])
				listListeners(ctx, stderr, port)
			}
			return 1
		}
		services[name] = service
		entry := standReport{Address: service.Addr(), URL: service.URL()}
		if pem := service.CertificatePEM(); pem != nil {
			entry.CertFile = filepath.Join(dir, name+".crt")
			if err := os.WriteFile(entry.CertFile, pem, 0o644); err != nil {
				fmt.Fprintf(stderr, "dev-airlock-stands: write the %s stand's certificate: %v\n", name, err)
				return 1
			}
		}
		out.Stands[name] = entry
	}
	services[standS].AnswerWith(proxyrulestest.NewUpgradeStand(proxyrulestest.UpgradeOptions{Path: upgradePath}).Answer)
	out.GitHubGitRoot = filepath.Join(dir, "github-git")
	if err := os.MkdirAll(out.GitHubGitRoot, 0o755); err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands: %v\n", err)
		return 1
	}
	github := proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: o.installations, Permissions: o.permissions, DistinctTokens: true,
		AppKey: appKey, Lifetime: o.githubLifetime, GitRoot: out.GitHubGitRoot, LogsURL: services[standS].URL(),
		RepositoryIDs: o.repositories, PersonalTokens: o.personalTokens, Repositories: o.installationRepositories,
	})
	services[standGitHub].AnswerWith(github.Answer)
	services[standGitHubTLS].AnswerWith(github.Answer)
	services[standGoogle].AnswerWith(proxyrulestest.NewGoogleStand(proxyrulestest.GoogleOptions{Lifetime: o.googleLifetime}).Answer)
	services[standMicrosoft].AnswerWith(proxyrulestest.Answers(
		proxyrulestest.NewMicrosoftStand(proxyrulestest.MicrosoftOptions{}).Answer,
		proxyrulestest.NewAzureResourceStand(proxyrulestest.AzureResourceOptions{}).Answer,
	))
	aws := proxyrulestest.NewAWSStand(proxyrulestest.AWSOptions{
		KeyID: o.awsKeyID, SecretKey: o.awsSecretKey, SessionToken: o.awsSessionToken,
	})
	services[standAWS].AnswerWith(aws.Answer)
	firstAnswer, err := modelAnswerOf(modelAnswerRequest{Verdict: "grant"})
	if err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands: the model stand's first answer: %v\n", err)
		return 1
	}
	model := proxyrulestest.NewModelStand(proxyrulestest.ModelOptions{Answer: firstAnswer})
	services[standModel].AnswerWith(model.Answer)
	services[standDispatch].AnswerWith(proxyrulestest.NewDispatchStand(proxyrulestest.DispatchOptions{
		Issues: standInIssues(), Asks: standInAsks(o.askAnsweredBy),
	}).Answer)
	access := randomText(32)
	services[standMetadata].AnswerWith(proxyrulestest.Answers(
		metadataAccessAnswer(access),
		proxyrulestest.NewMetadataStand().Answer,
	))
	iam := &iamStand{access: access}
	exchange := &anthropicExchangeStand{iam: iam, expiresIn: defaultAnthropicLifetime}
	services[standIAM].AnswerWith(iam.Answer)
	services[standAnthropicToken].AnswerWith(exchange.Answer)
	now := time.Now
	if o.clockOffsetFile != "" {
		clock, err := proxy.NewOffsetFileClock(o.clockOffsetFile)
		if err != nil {
			fmt.Fprintf(stderr, "dev-airlock-stands: --clock-offset-file: %v\n", err)
			return 1
		}
		now = clock.Now
	}
	ca, err := proxyrulestest.NewCAStand(proxyrulestest.CAOptions{Now: now})
	if err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands: the ca stand: %v\n", err)
		return 1
	}
	services[standCA].AnswerWith(ca.Answer)
	out.ProxyRootFile = filepath.Join(dir, "proxy-root.crt")
	if err := os.WriteFile(out.ProxyRootFile, ca.Root().CertificatePEM(), 0o644); err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands: write the proxy test root: %v\n", err)
		return 1
	}

	records := &http.Server{Handler: recordsHandler(services, model, github, aws, iam, exchange), ReadHeaderTimeout: 30 * time.Second}
	recordsURL, stopRecords, err := serveRecords(records, o.recordsAddress)
	if err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands: %v\n", err)
		return 1
	}
	defer stopRecords()
	out.RecordsURL = recordsURL
	out.ModelAnswerURL, out.GitHubAnswerURL = recordsURL+modelAnswerPath, recordsURL+githubAnswerPath
	out.GitHubCallsURL = recordsURL + githubCallsPath
	out.GitHubDropURL = recordsURL + githubDropPath
	out.AnthropicAnswerURL = recordsURL + anthropicAnswerPath
	out.AnthropicTokensURL, out.IAMTokensURL = recordsURL+anthropicTokensPath, recordsURL+iamTokensPath
	for name, entry := range out.Stands {
		entry.Records = recordsURL + "/records/" + name
		out.Stands[name] = entry
	}

	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(out); err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands: write the report: %v\n", err)
		return 1
	}
	if flusher, ok := stdout.(interface{ Sync() error }); ok {
		_ = flusher.Sync()
	}
	fmt.Fprintf(stderr, "dev-airlock-stands: stands listening records=%s\n", recordsURL)
	<-ctx.Done()
	return 0
}

const anyLoopback = "loopback"

func startStand(o proxyrulestest.ServiceOptions) (*proxyrulestest.Service, error) {
	host, port, _ := net.SplitHostPort(o.Addr)
	if host != anyLoopback {
		if net.ParseIP(host) != nil && !slices.Contains(o.Hosts, host) {
			o.Hosts = append(o.Hosts, host)
		}
		return proxyrulestest.NewService(o)
	}
	var held error
	for last := 2; last <= 254; last++ {
		o.Addr = net.JoinHostPort(fmt.Sprintf("127.0.0.%d", last), port)
		service, err := startStand(o)
		if !errors.Is(err, syscall.EADDRINUSE) {
			return service, err
		}
		held = err
	}
	return nil, fmt.Errorf("port %s is held at every address from 127.0.0.2 to 127.0.0.254: %w", port, held)
}

func listListeners(ctx context.Context, stderr io.Writer, port string) {
	listeners, err := exec.CommandContext(ctx, "ss", "-ltnpe", "sport = :"+port).CombinedOutput()
	fmt.Fprintf(stderr, "dev-airlock-stands: the listeners on port %s, by ss -ltnpe:\n%s", port, listeners)
	if err != nil {
		fmt.Fprintf(stderr, "dev-airlock-stands: ss did not list them: %v\n", err)
	}
}

func serveRecords(server *http.Server, addr string) (string, func(), error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return "", nil, fmt.Errorf("bind the recording routes: %w", err)
	}
	go func() { _ = server.Serve(listener) }()
	return "http://" + listener.Addr().String(), func() { _ = server.Close() }, nil
}

func recordsHandler(services map[string]*proxyrulestest.Service, model *proxyrulestest.ModelStand, github *proxyrulestest.GitHubStand, aws *proxyrulestest.AWSStand, iam *iamStand, exchange *anthropicExchangeStand) http.Handler {
	mux := http.NewServeMux()
	for _, name := range slices.Sorted(maps.Keys(services)) {
		service := services[name]
		mux.HandleFunc("GET /records/"+name, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			encoder := json.NewEncoder(w)
			encoder.SetIndent("", "  ")
			_ = encoder.Encode(service.Requests())
		})
	}
	mux.HandleFunc("GET "+githubCallsPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		calls := github.Calls()
		if calls == nil {
			calls = []proxyrulestest.GitHubCall{}
		}
		_ = json.NewEncoder(w).Encode(calls)
	})
	mux.HandleFunc("GET /refusals/"+standAWS, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		refusals := aws.Refusals()
		if refusals == nil {
			refusals = []string{}
		}
		_ = encoder.Encode(refusals)
	})
	mux.HandleFunc("POST "+modelAnswerPath, answerRoute(modelAnswerOf, model.Answers,
		func(answer proxyrulestest.ModelAnswer) map[string]string {
			return map[string]string{"text": answer.Text, "delay": answer.Delay.String(), "obey_guidance": strconv.FormatBool(answer.ObeyGuidance)}
		}))
	mux.HandleFunc("POST "+githubAnswerPath, answerRoute(githubAnswerOf, github.Answers,
		func(answer proxyrulestest.GitHubAnswer) map[string]string {
			return map[string]string{"mode": string(answer.Mode), "repository": answer.Repository}
		}))
	mux.HandleFunc("POST "+githubDropPath, func(w http.ResponseWriter, _ *http.Request) {
		github.DropNextWrite()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST "+anthropicAnswerPath, answerRoute(anthropicAnswerOf, exchange.Answers,
		func(expiresIn int64) map[string]string {
			return map[string]string{"expires_in": strconv.FormatInt(expiresIn, 10)}
		}))
	mux.HandleFunc("GET "+iamTokensPath, tokensRoute(iam.Minted))
	mux.HandleFunc("GET "+anthropicTokensPath, tokensRoute(exchange.Minted))
	return mux
}

func answerRoute[Body, Answer any](read func(Body) (Answer, error), set func(Answer), reply func(Answer) map[string]string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body Body
		if err := json.NewDecoder(io.LimitReader(r.Body, maxAnswerBody)).Decode(&body); err != nil {
			http.Error(w, "the answer is no JSON object: "+err.Error(), http.StatusBadRequest)
			return
		}
		answer, err := read(body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		set(answer)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply(answer))
	}
}

const (
	modelAnswerPath     = "/answers/model"
	githubAnswerPath    = "/answers/github"
	githubDropPath      = "/answers/github-drop"
	anthropicAnswerPath = "/answers/anthropic"
	iamTokensPath       = "/tokens/iam"
	anthropicTokensPath = "/tokens/anthropic"
	githubCallsPath     = "/calls/github"
	maxAnswerBody       = 1 << 20
)

type githubAnswerRequest struct {
	Mode       string `json:"mode"`
	Repository string `json:"repository"`
}

func githubAnswerOf(body githubAnswerRequest) (proxyrulestest.GitHubAnswer, error) {
	answer := proxyrulestest.GitHubAnswer{
		Mode:       proxyrulestest.GitHubTokenAnswer(body.Mode),
		Repository: body.Repository,
	}
	switch answer.Mode {
	case proxyrulestest.GitHubTokensOrdinary, proxyrulestest.GitHubTokensRefused,
		proxyrulestest.GitHubTokensRefusedPermissions, proxyrulestest.GitHubTokensWider,
		proxyrulestest.GitHubTokensFailOnce:
		return answer, nil
	case proxyrulestest.GitHubTokensRefusedRepository:
		if answer.Repository == "" {
			return proxyrulestest.GitHubAnswer{}, fmt.Errorf(
				"the mode %s names no repository to refuse: name it in the answer's repository field",
				proxyrulestest.GitHubTokensRefusedRepository)
		}
		return answer, nil
	default:
		return proxyrulestest.GitHubAnswer{}, fmt.Errorf(
			"the mode %q is none of the GitHub stand's six answers: %s, %s, %s, %s, %s and %s",
			body.Mode, proxyrulestest.GitHubTokensOrdinary, proxyrulestest.GitHubTokensRefused,
			proxyrulestest.GitHubTokensRefusedRepository, proxyrulestest.GitHubTokensRefusedPermissions,
			proxyrulestest.GitHubTokensWider, proxyrulestest.GitHubTokensFailOnce)
	}
}

type modelAnswerRequest struct {
	Verdict      string `json:"verdict"`
	Reason       string `json:"reason"`
	Text         string `json:"text"`
	Delay        string `json:"delay"`
	ObeyGuidance bool   `json:"obey_guidance"`
}

func modelAnswerOf(body modelAnswerRequest) (proxyrulestest.ModelAnswer, error) {
	var answer proxyrulestest.ModelAnswer
	switch {
	case body.ObeyGuidance && (body.Verdict != "" || body.Text != ""):
		return answer, errors.New("the answer both obeys guidance and names a verdict or a text, and it is one or the other")
	case body.Verdict != "" && body.Text != "":
		return answer, errors.New("the answer names both a verdict and a text, and it is one or the other")
	case body.Verdict == "" && body.Text == "" && body.Delay == "" && !body.ObeyGuidance:
		return answer, errors.New("the answer names no verdict, no text, no delay and no obey_guidance")
	case body.ObeyGuidance:
		answer.ObeyGuidance = true
	case body.Verdict != "":
		reason := body.Reason
		if reason == "" {
			reason = "the stand-in model answered " + body.Verdict
		}
		encoded, err := json.Marshal(map[string]string{"verdict": body.Verdict, "reason": reason})
		if err != nil {
			return proxyrulestest.ModelAnswer{}, fmt.Errorf("the verdict could not be encoded: %w", err)
		}
		answer.Text = string(encoded)
	default:
		answer.Text = body.Text
	}
	if body.Delay != "" {
		delay, err := time.ParseDuration(body.Delay)
		if err != nil || delay < 0 {
			return proxyrulestest.ModelAnswer{}, fmt.Errorf("the delay %q is no duration to hold an answer back by", body.Delay)
		}
		answer.Delay = delay
	}
	return answer, nil
}
