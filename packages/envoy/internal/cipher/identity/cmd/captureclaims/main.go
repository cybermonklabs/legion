// Command captureclaims is an explicit test-only tool for identity-provider claim fixtures.
// See internal/cipher/identity/README.md for its five modes and their acquisition commands.
//
// Each mode reuses the existing acquisition client. An independently configured issuer and
// audience are passed to oidc.New. Only oidc.Verifier.VerifyClaims supplies the payload used for
// shape checks, sanitization and output. The driver never decodes the token text again.
//
// The output contains sanitized claims and provenance, not a token, signature, OAuth response
// or saved sign-in. Example values and placeholders are derived substitutions, not observed
// identifiers. RawMessage preserves JSON field types and the numeric text of retained times.
// Every leaf's JSON Pointer is listed under its sanitization rule.
//
// Kubernetes requires a pod UID. Compute requires the instance's four string fields.
// Pool and IAM require non-Compute claims. Person requires an observed string hd after
// verification and uses DeviceFlow consent, without reading or writing cached sign-ins.
// The operator must obtain authorization before starting a person capture.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	exitRefused = 1
	exitUsage   = 2
)

// signInTimeout bounds google-person's sign-in, as `agent-secrets login` bounds its own.
const signInTimeout = 15 * time.Minute

// maxTokenBytes is the most of standard input google-iam reads: the bound
// internal/googleidentity reads a metadata server's token answer to.
const maxTokenBytes = 1 << 20

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stderr))
}

// run parses args, whose first word is the mode, and captures that mode's token. A command line
// it refuses exits exitUsage before any token is acquired.
func run(ctx context.Context, args []string, stdin io.Reader, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return exitUsage
	}
	name := args[0]
	m, ok := modes[name]
	if !ok {
		// The word is not printed: a token pasted in the wrong place is never repeated.
		usage(stderr)
		return exitUsage
	}
	var in input
	flags := flag.NewFlagSet("captureclaims "+name, flag.ContinueOnError)
	// flag's parse errors can repeat a pasted credential, even in a boolean value.
	flags.SetOutput(io.Discard)
	m.flags(flags, &in)
	flags.StringVar(&in.out, "out", "", "write the sanitized claims to `file`, which must not exist")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(stderr)
			flags.PrintDefaults()
			return 0
		}
		fmt.Fprintf(stderr, "captureclaims %s: invalid flags; use -h for the accepted flags (values are not printed)\n", name)
		return exitUsage
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "captureclaims %s: it takes no argument beside its flags, and the one given is not printed: a token is never an argument\n", name)
		return exitUsage
	}
	var missing []string
	flags.VisitAll(func(f *flag.Flag) {
		if f.Value.String() == f.DefValue {
			missing = append(missing, "--"+f.Name)
		}
	})
	if len(missing) > 0 {
		fmt.Fprintf(stderr, "captureclaims %s: %s required\n", name, strings.Join(missing, ", "))
		return exitUsage
	}
	if err := oidc.IssuerRefusal("--issuer", in.issuer); err != nil {
		fmt.Fprintf(stderr, "captureclaims %s: %v\n", name, err)
		return exitUsage
	}
	if err := capture(ctx, name, m, in, commandShape(name, flags), stdin, stderr); err != nil {
		fmt.Fprintf(stderr, "captureclaims %s: %v\n", name, err)
		return exitRefused
	}
	fmt.Fprintf(stderr, "captureclaims %s: wrote the sanitized claims of the verified token to the file --out names\n", name)
	return 0
}

func usage(stderr io.Writer) {
	fmt.Fprintf(stderr, "usage: captureclaims <mode> <flags>, where mode is one of %s; captureclaims <mode> -h lists its flags\n",
		strings.Join(slices.Sorted(maps.Keys(modes)), ", "))
}

// commandShape is the command line with a placeholder for each value given, the form the written
// source keeps: the values name the capture's private source.
func commandShape(name string, flags *flag.FlagSet) string {
	words := []string{"captureclaims", name}
	flags.VisitAll(func(f *flag.Flag) {
		words = append(words, "--"+f.Name)
		if f.DefValue != "false" {
			words = append(words, "<"+f.Name+">")
		}
	})
	return strings.Join(words, " ")
}

// input is a command line's flags. Each mode sets the ones it takes (mode.flags), and every one of
// them is required.
type input struct {
	tokenFile, externalTokenFile, poolAudience, serviceAccount string
	issuer, audience, out                                      string
	stdinToken                                                 bool
}

// mode is one kind of token: the flags it takes beside --out, where its token comes from, and the
// shape its verified payload must have.
type mode struct {
	flags  func(flags *flag.FlagSet, in *input)
	source func(in input, stdin io.Reader, stderr io.Writer) (source, error)
	shape  shape
}

// source is where a mode's token comes from and what it is verified against.
type source struct {
	issuer, audience string
	// trust names where issuer and audience come from, and acquisition how acquire reads the
	// token, in the words the written source keeps.
	trust, acquisition string
	acquire            func(ctx context.Context) (string, error)
}

// flagTrust is the trust of every mode that takes --issuer and --audience.
const flagTrust = "the issuer --issuer names and the audience --audience names"

var modes = map[string]mode{
	"kubernetes": {
		flags: func(flags *flag.FlagSet, in *input) {
			flags.StringVar(&in.tokenFile, "token-file", "", "read the pod's mounted projected service-account token from `file`")
			trustFlags(flags, in)
		},
		source: func(in input, _ io.Reader, _ io.Writer) (source, error) {
			return identitySource(in,
				"cipherclient.NewProjectedToken(<token-file>).Token: the projected service-account token the pod's runtime mounts",
				cipherclient.NewProjectedToken(in.tokenFile)), nil
		},
		shape: podShape,
	},
	"google-compute": {
		flags: trustFlags,
		source: func(in input, _ io.Reader, _ io.Writer) (source, error) {
			return identitySource(in, metadataAcquisition(), cipherclient.NewMetadataIdentity(in.audience)), nil
		},
		shape: computeShape,
	},
	"google-pool": {
		flags: func(flags *flag.FlagSet, in *input) {
			flags.StringVar(&in.externalTokenFile, "external-token-file", "", "read the external credential the workload identity pool federates from `file`")
			flags.StringVar(&in.poolAudience, "pool-audience", "", "trade the credential at the workload identity pool `provider`, by its full //iam.googleapis.com/ resource name")
			flags.StringVar(&in.serviceAccount, "service-account", "", "mint the identity token as the service `account` the pool may act as")
			trustFlags(flags, in)
		},
		source: func(in input, _ io.Reader, _ io.Writer) (source, error) {
			return identitySource(in,
				"cipherclient.PoolIdentity.Token: the credential in <external-token-file> (cipherclient.NewProjectedToken) traded at "+
					cipherclient.DefaultSecurityTokenServiceURL+" for <pool-audience>, and the federated access token spent on IAM Credentials' generateIdToken at "+
					cipherclient.DefaultIAMCredentialsURL+" for <service-account>, with the audience <audience> and includeEmail true",
				&cipherclient.PoolIdentity{
					Subject: cipherclient.NewProjectedToken(in.externalTokenFile), Audience: in.poolAudience,
					ServiceAccount: in.serviceAccount, TokenAudience: in.audience, HTTP: cipherclient.HTTPClient(),
				}), nil
		},
		shape: nonComputeShape,
	},
	"google-iam": {
		flags: func(flags *flag.FlagSet, in *input) {
			flags.BoolVar(&in.stdinToken, "stdin-token", false, "read the token from standard input")
			trustFlags(flags, in)
		},
		source: func(in input, stdin io.Reader, _ io.Writer) (source, error) {
			return source{
				issuer: in.issuer, audience: in.audience, trust: flagTrust,
				acquisition: "the identity token on standard input, written there by the command that minted it",
				acquire:     func(context.Context) (string, error) { return readToken(stdin) },
			}, nil
		},
		shape: nonComputeShape,
	},
	"google-person": {
		flags:  func(*flag.FlagSet, *input) {},
		source: personSource,
		shape:  personShape,
	},
}

// trustFlags are --issuer and --audience, what a token is verified against.
func trustFlags(flags *flag.FlagSet, in *input) {
	flags.StringVar(&in.issuer, "issuer", "", "verify the token against the published keys of the trusted `issuer`")
	flags.StringVar(&in.audience, "audience", "", "verify that the token was issued to `audience`")
}

// identitySource is the source of a mode whose token one cipherclient.Source answers.
func identitySource(in input, acquisition string, identity cipherclient.Source) source {
	return source{
		issuer: in.issuer, audience: in.audience, trust: flagTrust, acquisition: acquisition,
		acquire: func(ctx context.Context) (string, error) {
			token, _, err := identity.Token(ctx)
			return token, err
		},
	}
}

// metadataAcquisition says how google-compute reads its token, and from which metadata server:
// the one of the machine the command runs on, or the one GCE_METADATA_HOST names, whose host is
// not kept, since it can name a private address.
func metadataAcquisition() string {
	server := "metadata.google.internal, the metadata server of the machine the command ran on"
	if os.Getenv(googleidentity.MetadataHostVar) != "" {
		server = "the metadata server " + googleidentity.MetadataHostVar + " named, whose host is not kept"
	}
	return "cipherclient.NewMetadataIdentity(<audience>).Token: GET /computeMetadata/v1/instance/service-accounts/default/identity?audience=<audience>&format=full at " +
		server + ", with Metadata-Flavor: Google and through no proxy"
}

// readToken is the token on stdin, read whole.
func readToken(stdin io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(stdin, maxTokenBytes+1))
	if err != nil {
		return "", fmt.Errorf("read the token on standard input: %w", redact.File(err))
	}
	if len(data) > maxTokenBytes {
		return "", fmt.Errorf("standard input holds more than %d bytes, more than a token", maxTokenBytes)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", errors.New("standard input holds no token")
	}
	return token, nil
}

// personSource is google-person's source: the device-flow client cipherclient.SignInFlow reads,
// whose issuer and client id the token is verified against, and the device authorization grant a
// person consents to on a device of their own. Of the SignIn that Wait answers only the ID token
// is read: its refresh token goes out of scope with it.
func personSource(_ input, _ io.Reader, stderr io.Writer) (source, error) {
	flow, err := cipherclient.SignInFlow(os.Getenv)
	if err != nil {
		return source{}, err
	}
	if flow == nil {
		return source{}, fmt.Errorf("no device-flow client is configured: set %s and %s, and %s for an issuer other than Google's",
			cipherclient.SignInClientIDVar, cipherclient.SignInClientSecretFileVar, cipherclient.SignInIssuerVar)
	}
	return source{
		issuer: flow.Issuer, audience: flow.ClientID,
		trust: "the issuer and the client id cipherclient.SignInFlow reads (" +
			cipherclient.SignInIssuerVar + ", " + cipherclient.SignInClientIDVar + ")",
		acquisition: "cipherclient.DeviceFlow Start and Wait: the device authorization grant of the client cipherclient.SignInFlow reads, " +
			"to which the person consented on a device of their own; the ID token of the issuer's answer, whose refresh and access tokens stayed in memory and were dropped",
		acquire: func(ctx context.Context) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, signInTimeout)
			defer cancel()
			authorization, err := flow.Start(ctx)
			if err != nil {
				return "", err
			}
			fmt.Fprintln(stderr, "To sign in, open "+redact.URL(authorization.VerificationURI)+" and type the code "+redact.OneLine(authorization.UserCode))
			signedIn, err := flow.Wait(ctx, authorization)
			if err != nil {
				return "", err
			}
			return signedIn.IDToken, nil
		},
	}, nil
}

// capture acquires m's token, verifies it, and writes its sanitized claims to in.out. The verifier
// is built before the token is acquired, so an issuer that cannot be read asks no person for
// consent and mints nothing.
func capture(ctx context.Context, name string, m mode, in input, command string, stdin io.Reader, stderr io.Writer) error {
	if err := checkOut(in.out); err != nil {
		return err
	}
	src, err := m.source(in, stdin, stderr)
	if err != nil {
		return err
	}
	discovery, cancel := context.WithTimeout(ctx, oidc.DiscoveryTimeout)
	verifier, err := oidc.New(discovery, src.issuer, src.audience)
	cancel()
	if err != nil {
		return fmt.Errorf("read the trusted issuer: %w", redact.Class(err))
	}
	token, err := src.acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire the token: %w", redact.Class(err))
	}
	claims, sanitized, err := verified(ctx, verifier, token, m.shape)
	if err != nil {
		return err
	}
	data, err := encodeDocument(document{
		About: about,
		Source: provenance{
			Captured:     time.Now().UTC().Format(time.DateOnly),
			Mode:         name,
			Command:      command,
			Acquisition:  src.acquisition,
			Verification: "oidc.Verifier.VerifyClaims against " + src.trust + ", before shape checks, sanitization or output; the verified payload holds " + m.shape.rule(),
		},
		Sanitization: sanitized,
		Claims:       claims,
	})
	if err != nil {
		return err
	}
	return write(in.out, data)
}

// verified is the sanitized payload of token and the report of its sanitization, once verifier
// has verified token and its payload holds s. The payload is read only through VerifyClaims, so
// nothing is read of a token whose signature, issuer, audience or expiry fails, and what is read
// is what the signature covers. A refusal names the class of the failure and no part of the token.
func verified(ctx context.Context, verifier *oidc.Verifier, token string, s shape) (json.RawMessage, report, error) {
	var payload map[string]json.RawMessage
	if _, err := verifier.VerifyClaims(ctx, token, &payload); err != nil {
		return nil, report{}, fmt.Errorf("the token did not verify (%s), so nothing of it is written", oidc.Reason(err))
	}
	if err := s.check(payload); err != nil {
		return nil, report{}, fmt.Errorf("%w, so nothing of it is written", err)
	}
	return sanitize(payload, s.examples)
}

// shape is what a mode's verified payload must hold before anything of it is written, each claim
// by its JSON Pointer, and the example values sanitize writes for the claims a typed provider
// reads. No key of these pointers holds a "/" or a "~", so each pointer splits on "/".
type shape struct {
	// nonemptyStrings must each be a nonempty string, booleanOrString each a boolean or a
	// string (the two ways Google writes email_verified), and absent each missing.
	nonemptyStrings, booleanOrString, absent []string
	examples                                 map[string]string
}

// exampleIssuer is the example value of an iss that is not Google's own.
const exampleIssuer = "https://issuer.example"

var (
	podShape = shape{
		nonemptyStrings: []string{"/sub", "/kubernetes.io/pod/uid"},
		examples: map[string]string{
			"/iss":                               exampleIssuer,
			"/aud":                               "example-audience",
			"/sub":                               "system:serviceaccount:example-namespace:example-account",
			"/kubernetes.io/namespace":           "example-namespace",
			"/kubernetes.io/serviceaccount/name": "example-account",
			"/kubernetes.io/pod/uid":             "00000000-0000-4000-8000-000000000001",
		},
	}
	computeShape = shape{
		nonemptyStrings: []string{
			"/email", "/google/compute_engine/project_id", "/google/compute_engine/zone",
			"/google/compute_engine/instance_name", "/google/compute_engine/instance_id",
		},
		booleanOrString: []string{"/email_verified"},
		examples:        machineExamples,
	}
	nonComputeShape = shape{
		nonemptyStrings: []string{"/email"},
		booleanOrString: []string{"/email_verified"},
		absent:          []string{"/google/compute_engine"},
		examples:        machineExamples,
	}
	personShape = shape{
		nonemptyStrings: []string{"/sub", "/email", "/hd"},
		booleanOrString: []string{"/email_verified"},
		examples: map[string]string{
			"/iss":   exampleIssuer,
			"/aud":   "example-client.apps.googleusercontent.com",
			"/sub":   "100000000000000000002",
			"/email": "person@example.com",
			"/hd":    "example.com",
		},
	}
	// machineExamples are the example values of a Google token a service account presents, the
	// instance's among them, in the forms the Google provider's own tests write.
	machineExamples = map[string]string{
		"/iss":                                 exampleIssuer,
		"/aud":                                 "example-audience",
		"/sub":                                 "100000000000000000001",
		"/email":                               "example-account@example-project.iam.gserviceaccount.com",
		"/google/compute_engine/project_id":    "example-project",
		"/google/compute_engine/zone":          "example-zone-a",
		"/google/compute_engine/instance_name": "example-vm-1",
		"/google/compute_engine/instance_id":   "1234567890",
	}
)

// check is nil where payload holds s, and otherwise names the first claim that breaks it, by its
// pointer and its JSON type, never by its value.
func (s shape) check(payload map[string]json.RawMessage) error {
	for _, pointer := range s.nonemptyStrings {
		raw, err := claimAt(payload, pointer)
		if err != nil {
			return err
		}
		if kind := kindOf(raw); kind != kindString {
			return fmt.Errorf("the verified payload's %s is %s, not a string", pointer, kind)
		}
		var text string
		if json.Unmarshal(raw, &text) != nil || text == "" {
			return fmt.Errorf("the verified payload's %s is an empty string", pointer)
		}
	}
	for _, pointer := range s.booleanOrString {
		raw, err := claimAt(payload, pointer)
		if err != nil {
			return err
		}
		if kind := kindOf(raw); kind != kindBoolean && kind != kindString {
			return fmt.Errorf("the verified payload's %s is %s, not a boolean or a string", pointer, kind)
		}
	}
	for _, pointer := range s.absent {
		if _, err := claimAt(payload, pointer); err == nil {
			return fmt.Errorf("the verified payload carries %s, which a token of this mode never carries", pointer)
		}
	}
	return nil
}

// rule is what check holds, in the words the written source keeps.
func (s shape) rule() string {
	var parts []string
	for _, held := range []struct {
		what     string
		pointers []string
	}{
		{"a nonempty string at ", s.nonemptyStrings},
		{"a boolean or a string at ", s.booleanOrString},
		{"nothing at ", s.absent},
	} {
		if len(held.pointers) > 0 {
			parts = append(parts, held.what+strings.Join(held.pointers, ", "))
		}
	}
	return strings.Join(parts, "; ")
}

// claimAt is the value at pointer in payload, each step of it an object's member. It names the
// claim that is missing, or the first step that is no object where the pointer goes on.
func claimAt(payload map[string]json.RawMessage, pointer string) (json.RawMessage, error) {
	keys := strings.Split(strings.TrimPrefix(pointer, "/"), "/")
	members := payload
	for i, key := range keys {
		raw, ok := members[key]
		if !ok {
			return nil, fmt.Errorf("the verified payload carries no %s", pointer)
		}
		if i == len(keys)-1 {
			return raw, nil
		}
		if kind := kindOf(raw); kind != kindObject {
			return nil, fmt.Errorf("the verified payload's /%s is %s, not an object", strings.Join(keys[:i+1], "/"), kind)
		}
		members = nil
		if json.Unmarshal(raw, &members) != nil {
			return nil, fmt.Errorf("the verified payload's /%s is not an object this command reads", strings.Join(keys[:i+1], "/"))
		}
	}
	return nil, fmt.Errorf("the verified payload carries no %s", pointer)
}

// The JSON types kindOf names, each with the article a refusal reads it with.
const (
	kindObject  = "an object"
	kindArray   = "an array"
	kindString  = "a string"
	kindNumber  = "a number"
	kindBoolean = "a boolean"
	kindNull    = "null"
)

// kindOf is the JSON type of raw, a value encoding/json has read.
func kindOf(raw json.RawMessage) string {
	raw = bytes.TrimLeft(raw, " \t\r\n")
	if len(raw) == 0 {
		return kindNull
	}
	switch raw[0] {
	case '{':
		return kindObject
	case '[':
		return kindArray
	case '"':
		return kindString
	case 't', 'f':
		return kindBoolean
	case 'n':
		return kindNull
	default:
		return kindNumber
	}
}

// keptClaims are numeric times retained verbatim. Other types at these paths are sanitized.
var keptClaims = map[string]bool{
	"/iat": true, "/exp": true, "/nbf": true, "/auth_time": true, "/kubernetes.io/warnafter": true,
}

// googleIssuers are the iss of Google's own issuer, which is public and kept. go-oidc takes the
// form without the scheme as Google's too.
var googleIssuers = []string{"https://accounts.google.com", "accounts.google.com"}

// report is the JSON Pointer of every value sanitize wrote, under the rule that wrote it, each list
// sorted.
type report struct {
	Example     []string `json:"example"`
	Placeholder []string `json:"placeholder"`
	Masked      []string `json:"masked"`
	Kept        []string `json:"kept"`
}

// allowedClaims is the complete public capture schema. Unknown fields, including unknown
// nested keys, are omitted rather than copied into either claims or sanitization provenance.
// Array elements use their array's rule key, without an index.
var allowedClaims = map[string]bool{
	"/iss": true, "/sub": true, "/aud": true, "/exp": true, "/iat": true, "/nbf": true, "/jti": true,
	"/azp": true, "/auth_time": true, "/email": true, "/email_verified": true, "/hd": true,
	"/kubernetes.io": true, "/kubernetes.io/namespace": true, "/kubernetes.io/warnafter": true,
	"/kubernetes.io/node": true, "/kubernetes.io/node/name": true, "/kubernetes.io/node/uid": true,
	"/kubernetes.io/pod": true, "/kubernetes.io/pod/name": true, "/kubernetes.io/pod/uid": true,
	"/kubernetes.io/serviceaccount": true, "/kubernetes.io/serviceaccount/name": true, "/kubernetes.io/serviceaccount/uid": true,
	"/google": true, "/google/compute_engine": true,
	"/google/compute_engine/project_id": true, "/google/compute_engine/project_number": true,
	"/google/compute_engine/zone": true, "/google/compute_engine/instance_name": true,
	"/google/compute_engine/instance_id": true, "/google/compute_engine/instance_creation_timestamp": true,
}

// sanitize consumes the verified payload, retains only allowedClaims, and records how each
// retained leaf was sanitized. Numeric time text and all retained JSON types are preserved.
func sanitize(payload map[string]json.RawMessage, examples map[string]string) (json.RawMessage, report, error) {
	s := sanitizer{examples: examples, report: report{Example: []string{}, Placeholder: []string{}, Masked: []string{}, Kept: []string{}}}
	claims, err := s.object(payload, "", "")
	if err != nil {
		return nil, report{}, errors.New("the verified payload could not be sanitized")
	}
	for _, list := range [][]string{s.report.Example, s.report.Placeholder, s.report.Masked, s.report.Kept} {
		slices.Sort(list)
	}
	return claims, s.report, nil
}

// sanitizer writes one payload's values, and records which rule wrote each.
type sanitizer struct {
	examples map[string]string
	report   report
}

// pointerEscape escapes a key as a JSON Pointer's reference token (RFC 6901).
var pointerEscape = strings.NewReplacer("~", "~0", "/", "~1")

// object writes each member of an object. key is the object's pointer with no array index, which
// the rules are read by, and at its pointer, which the report names.
func (s *sanitizer) object(members map[string]json.RawMessage, key, at string) (json.RawMessage, error) {
	for name, raw := range members {
		token := "/" + pointerEscape.Replace(name)
		if !allowedClaims[key+token] {
			delete(members, name)
			continue
		}
		value, err := s.value(raw, key+token, at+token)
		if err != nil {
			return nil, err
		}
		members[name] = value
	}
	return encode(members)
}

// value writes raw, the value at pointer at, whose rules are those of key: an array's elements
// take the rules of the array.
func (s *sanitizer) value(raw json.RawMessage, key, at string) (json.RawMessage, error) {
	kind := kindOf(raw)
	switch {
	case kind == kindObject:
		var members map[string]json.RawMessage
		if err := json.Unmarshal(raw, &members); err != nil {
			return nil, err
		}
		return s.object(members, key, at)
	case kind == kindArray:
		var elements []json.RawMessage
		if err := json.Unmarshal(raw, &elements); err != nil {
			return nil, err
		}
		for i, element := range elements {
			written, err := s.value(element, key, at+"/"+strconv.Itoa(i))
			if err != nil {
				return nil, err
			}
			elements[i] = written
		}
		return encode(elements)
	case (keptClaims[key] && kind == kindNumber) || kind == kindBoolean || kind == kindNull ||
		(key == "/email_verified" && (bytes.Equal(bytes.TrimSpace(raw), []byte(`"true"`)) || bytes.Equal(bytes.TrimSpace(raw), []byte(`"false"`)))) ||
		(key == "/iss" && googleIssuer(raw)):
		s.report.Kept = append(s.report.Kept, at)
		return raw, nil
	case kind == kindNumber:
		s.report.Masked = append(s.report.Masked, at)
		return masked(raw), nil
	}
	if example, ok := s.examples[key]; ok {
		s.report.Example = append(s.report.Example, at)
		return encode(example)
	}
	s.report.Placeholder = append(s.report.Placeholder, at)
	return encode("<" + strings.TrimPrefix(key, "/") + ">")
}

// googleIssuer reports whether raw is the iss of Google's own issuer.
func googleIssuer(raw json.RawMessage) bool {
	var issuer string
	return json.Unmarshal(raw, &issuer) == nil && slices.Contains(googleIssuers, issuer)
}

// masked is raw, a JSON number, with each digit written as 1: still a number, of the same form.
func masked(raw json.RawMessage) json.RawMessage {
	for i, c := range raw {
		if c >= '0' && c <= '9' {
			raw[i] = '1'
		}
	}
	return raw
}

// encode is v as JSON on one line, with no HTML escaping, so a placeholder's angle brackets read
// as written.
func encode(v any) (json.RawMessage, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

// about is what a written file says of itself.
var about = []string{
	"The sanitized payload of one verified identity token. oidc.Verifier.VerifyClaims checks signature, issuer, audience and expiry before the driver projects or sanitizes claims. No token, signature or OAuth credential is retained.",
	"claims retains only the allowlisted provider and registered fields, with their JSON types. Unknown fields are omitted. sanitization lists each retained leaf's JSON Pointer: example is a derived neutral replacement, placeholder is a derived pointer label, masked replaces each numeric digit with 1, and kept retains the signed value. Numeric time claims, booleans, null, the strings true/false at email_verified, and Google's public issuer are retained.",
	"source.command replaces private settings with placeholders. Record actual source identity and, for stdin input, the actual upstream producer command in private capture evidence. Derived substitutions are not observed source identifiers.",
}

// document is what --out holds.
type document struct {
	About        []string        `json:"about"`
	Source       provenance      `json:"source"`
	Sanitization report          `json:"sanitization"`
	Claims       json.RawMessage `json:"claims"`
}

// provenance is how the claims were acquired and verified, with a placeholder for every value the
// command was given.
type provenance struct {
	Captured     string `json:"captured"`
	Mode         string `json:"mode"`
	Command      string `json:"command"`
	Acquisition  string `json:"acquisition"`
	Verification string `json:"verification"`
}

// encodeDocument is d as the indented JSON --out holds, with no HTML escaping.
func encodeDocument(d document) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(d); err != nil {
		return nil, errors.New("the capture could not be encoded")
	}
	return buffer.Bytes(), nil
}

// checkOut refuses an --out that names a file that is there already, or one in no directory,
// before any token is acquired: a capture writes one new file and replaces none.
func checkOut(out string) error {
	if _, err := os.Lstat(out); err == nil {
		return errors.New("--out names a file that is there already: a capture writes a new file and replaces none")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("check the file --out names: %w", redact.File(err))
	}
	info, err := os.Stat(filepath.Dir(out))
	if err != nil {
		return fmt.Errorf("check the directory of the file --out names: %w", redact.File(err))
	}
	if !info.IsDir() {
		return errors.New("the directory of the file --out names is not a directory")
	}
	return nil
}

// write writes data to out, a new file, and leaves no part of it behind when the write fails.
func write(out string, data []byte) error {
	file, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create the file --out names: %w", redact.File(err))
	}
	_, err = file.Write(data)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(out)
		return fmt.Errorf("write the file --out names: %w", redact.File(err))
	}
	return nil
}
