// Package appops is the broker's typed GitHub App operations, POST /v1/github/app-operations: the
// seven operations a caller may name (wire.AppOperationRequest), each one fixed request to GitHub's
// API made as the App its caller's binding names (BROKER_GITHUB_APP_OPERATIONS), with a JSON Web
// Token the broker signs and keeps (secrets.GitHubApp.AppOperation). The caller is answered
// GitHub's status, the headers it pages and waits by, and the body, and no token, key or other
// header reaches it. Which caller may name which operation is the API package's table of caller
// names, beside the power the route needs.
package appops

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/redact"
)

// Reads are the operations that read the App and its installations, which the daemons may name:
// GET /app, GET /app/installations, GET /app/installations/{id} and
// GET /repos/{owner}/{repo}/installation.
var Reads = []string{
	wire.AppOperationGetApp,
	wire.AppOperationListInstallations,
	wire.AppOperationGetInstallation,
	wire.AppOperationGetRepositoryInstallation,
}

// All is every operation: Reads, and the App webhook's delivery list, a delivery and its
// redelivery, which Dispatch alone may name.
var All = append(slices.Clone(Reads),
	wire.AppOperationListHookDeliveries,
	wire.AppOperationGetHookDelivery,
	wire.AppOperationRedeliverHookDelivery,
)

// maxPerPage is the most entries GitHub lists on one page of installations or deliveries.
const maxPerPage = 100

// maxCursorBytes bounds a delivery listing's cursor, which GitHub writes as a short token
// ("v1_12077215967"): text of that kind, and never long enough to carry anything else.
const maxCursorBytes = 256

// ErrInvalid is a body naming no operation, or arguments its operation does not take or refuses.
var ErrInvalid = errors.New("not an App operation the broker makes")

// ErrRepositoryUnnamed is an operation the table marks as naming a repository whose Call names
// none: a fault of the broker's own table, refused before anything is signed, since the route
// holds an account to its repositories by the repository a Call names.
var ErrRepositoryUnnamed = errors.New("the App operation names a repository its call does not carry")

// Call is one operation a body asked for, checked: its name, the one request GitHub is sent, and
// the repository it names, owner/name, "" for an operation that names none.
type Call struct {
	Operation  string
	Request    secrets.AppRequest
	Repository string
}

// ValidRepositoryPattern is whether pattern is a repository scope's entry: owner/name, a GitHub
// login and a repository's name, or owner/*, every repository of that owner.
func ValidRepositoryPattern(pattern string) bool {
	owner, name, ok := strings.Cut(pattern, "/")
	return ok && githubname.ValidLogin(owner) && (name == "*" || githubname.ValidRepositoryName(name))
}

// InRepositories is whether repository, owner/name, is one patterns names: an owner/name pattern
// of it, or owner/* of its owner. GitHub's logins and repository names ignore letter case, so the
// match does too.
func InRepositories(patterns []string, repository string) bool {
	owner, _, _ := strings.Cut(repository, "/")
	for _, pattern := range patterns {
		if strings.EqualFold(pattern, repository) || strings.EqualFold(pattern, owner+"/*") {
			return true
		}
	}
	return false
}

// operation is one App operation: the arguments it takes, by their JSON names, whether it names a
// repository, and the Call a body of it is, its request and the repository it names, or why its
// arguments are refused.
type operation struct {
	takes           []string
	namesRepository bool
	call            func(wire.AppOperationRequest) (Call, error)
}

var operations = map[string]operation{
	wire.AppOperationGetApp: {
		call: func(wire.AppOperationRequest) (Call, error) {
			return Call{Request: get("/app", nil)}, nil
		},
	},
	wire.AppOperationListInstallations: {
		takes: []string{"page", "per_page"},
		call: func(body wire.AppOperationRequest) (Call, error) {
			if body.Page < 1 {
				return Call{}, fmt.Errorf("%w: listInstallations needs a page from 1", ErrInvalid)
			}
			if err := perPage(body); err != nil {
				return Call{}, err
			}
			return Call{Request: get("/app/installations", url.Values{"page": {strconv.Itoa(body.Page)}, "per_page": {strconv.Itoa(body.PerPage)}})}, nil
		},
	},
	wire.AppOperationGetInstallation: {
		takes: []string{"installation_id"},
		call: func(body wire.AppOperationRequest) (Call, error) {
			if body.InstallationID < 1 {
				return Call{}, fmt.Errorf("%w: getInstallation needs an installation_id from 1", ErrInvalid)
			}
			return Call{Request: get("/app/installations/"+strconv.FormatInt(body.InstallationID, 10), nil)}, nil
		},
	},
	wire.AppOperationGetRepositoryInstallation: {
		takes:           []string{"owner", "repo"},
		namesRepository: true,
		call: func(body wire.AppOperationRequest) (Call, error) {
			if !githubname.ValidLogin(body.Owner) || !githubname.ValidRepositoryName(body.Repo) {
				return Call{}, fmt.Errorf("%w: getRepositoryInstallation needs an owner that is a GitHub login and a repo that is a repository's name", ErrInvalid)
			}
			return Call{
				Request:    get("/repos/"+url.PathEscape(body.Owner)+"/"+url.PathEscape(body.Repo)+"/installation", nil),
				Repository: body.Owner + "/" + body.Repo,
			}, nil
		},
	},
	wire.AppOperationListHookDeliveries: {
		takes: []string{"per_page", "cursor"},
		call: func(body wire.AppOperationRequest) (Call, error) {
			if err := perPage(body); err != nil {
				return Call{}, err
			}
			query := url.Values{"per_page": {strconv.Itoa(body.PerPage)}}
			if body.Cursor != "" {
				if len(body.Cursor) > maxCursorBytes || strings.ContainsFunc(body.Cursor, func(r rune) bool { return r <= ' ' || r > '~' }) {
					return Call{}, fmt.Errorf("%w: listHookDeliveries takes a cursor of at most %d printable ASCII characters with no space, as a rel=\"next\" link names it", ErrInvalid, maxCursorBytes)
				}
				query.Set("cursor", body.Cursor)
			}
			return Call{Request: get("/app/hook/deliveries", query)}, nil
		},
	},
	wire.AppOperationGetHookDelivery: {
		takes: []string{"delivery_id"},
		call: func(body wire.AppOperationRequest) (Call, error) {
			if body.DeliveryID < 1 {
				return Call{}, fmt.Errorf("%w: getHookDelivery needs a delivery_id from 1", ErrInvalid)
			}
			return Call{Request: get("/app/hook/deliveries/"+strconv.FormatInt(body.DeliveryID, 10), nil)}, nil
		},
	},
	wire.AppOperationRedeliverHookDelivery: {
		takes: []string{"delivery_id"},
		call: func(body wire.AppOperationRequest) (Call, error) {
			if body.DeliveryID < 1 {
				return Call{}, fmt.Errorf("%w: redeliverHookDelivery needs a delivery_id from 1", ErrInvalid)
			}
			return Call{Request: secrets.AppRequest{Method: http.MethodPost, Path: "/app/hook/deliveries/" + strconv.FormatInt(body.DeliveryID, 10) + "/attempts", Once: true}}, nil
		},
	},
}

func get(path string, query url.Values) secrets.AppRequest {
	return secrets.AppRequest{Method: http.MethodGet, Path: path, Query: query}
}

// perPage refuses a body whose per_page is not 1 to maxPerPage.
func perPage(body wire.AppOperationRequest) error {
	if body.PerPage < 1 || body.PerPage > maxPerPage {
		return fmt.Errorf("%w: %s needs a per_page from 1 to %d", ErrInvalid, body.Operation, maxPerPage)
	}
	return nil
}

// given is the arguments body sets, by their JSON names in sorted order: each one that is not its
// zero value.
func given(body wire.AppOperationRequest) []string {
	var set []string
	for _, argument := range [...]struct {
		name  string
		isSet bool
	}{
		{"cursor", body.Cursor != ""},
		{"delivery_id", body.DeliveryID != 0},
		{"installation_id", body.InstallationID != 0},
		{"owner", body.Owner != ""},
		{"page", body.Page != 0},
		{"per_page", body.PerPage != 0},
		{"repo", body.Repo != ""},
	} {
		if argument.isSet {
			set = append(set, argument.name)
		}
	}
	return set
}

// CallOf checks body, a decoded POST /v1/github/app-operations body, and answers the Call its
// operation makes (callOf on the operations table).
func CallOf(body wire.AppOperationRequest) (Call, error) {
	return callOf(operations, body)
}

// callOf checks body against table's entry for its operation and answers that entry's Call. An
// operation table does not hold, an argument the operation does not take, and an argument the
// operation refuses are each ErrInvalid, naming which; an entry that names a repository and
// answers a Call naming none is ErrRepositoryUnnamed.
func callOf(table map[string]operation, body wire.AppOperationRequest) (Call, error) {
	op, known := table[body.Operation]
	if !known {
		return Call{}, fmt.Errorf("%w: the operation is one of %s, got %q", ErrInvalid, strings.Join(All, ", "), body.Operation)
	}
	for _, argument := range given(body) {
		if !slices.Contains(op.takes, argument) {
			return Call{}, fmt.Errorf("%w: %s takes no %s", ErrInvalid, body.Operation, argument)
		}
	}
	call, err := op.call(body)
	if err != nil {
		return Call{}, err
	}
	if op.namesRepository && call.Repository == "" {
		return Call{}, fmt.Errorf("%w: %s", ErrRepositoryUnnamed, body.Operation)
	}
	call.Operation = body.Operation
	return call, nil
}

// Binding is one entry of BROKER_GITHUB_APP_OPERATIONS: the stored github-app or github-app-kms
// secret a caller's operations are made as, by its policy name, and the App id that secret must
// name.
type Binding struct {
	Source string
	AppID  string
}

// Answer is GitHub's answer to one operation as the broker carries it: its status, the headers a
// caller reads (keptHeader), and its whole body.
type Answer struct {
	Status int
	Header http.Header
	Body   []byte
}

// OperationMessage is logged, at INFO, for each operation GitHub answered, followed by caller=,
// operation=, app=, source= and status=. None of them is a credential.
const OperationMessage = "broker: GitHub answered a GitHub App operation"

// The failures of an operation before or after GitHub's answer that are the broker's own, each
// wrapping its cause where it has one. Cloud KMS's failure to sign is secrets.ErrKMSUnsigned, and
// the failures of an operation GitHub did not answer are secrets.ErrAppNotBound,
// secrets.ErrAppUnsigned and secrets.ErrAppUnanswered.
var (
	// ErrUnbound is a caller BROKER_GITHUB_APP_OPERATIONS binds to no App.
	ErrUnbound = errors.New("no App is bound to this caller's operations")
	// ErrSourceUnserved is a binding whose source the live policy serves as no github-app or
	// github-app-kms secret: absent, refused, or of another type.
	ErrSourceUnserved = errors.New("the policy serves the binding's source as no GitHub App")
	// ErrSourceUnreadable is a binding whose source's value the store did not answer.
	ErrSourceUnreadable = errors.New("the binding's source could not be read")
	// ErrIncomplete is an answer GitHub began and the broker did not read whole: cut off, past
	// wire.AppOperationAnswerLimit, or ended by the request's deadline.
	ErrIncomplete = errors.New("GitHub's answer to the App operation did not arrive whole")
)

// Executor makes the App operations of the callers Bindings binds: each read of its binding's
// source from the live policy (Policy) and the store (Store), and signed and sent by GitHub, the
// broker's GitHub App minter. A nil Executor binds no caller.
type Executor struct {
	Policy   *policy.Current
	Store    secretstore.Reader
	GitHub   secrets.GitHubApp
	Bindings map[string]Binding
}

// Do makes call as caller's binding names: it reads the binding's source as the live policy serves
// it and the store holds it now, and has GitHub answer the call's one request as that App. It reads
// the answer whole, up to wire.AppOperationAnswerLimit, and keeps the headers a caller reads.
func (e *Executor) Do(ctx context.Context, caller string, call Call) (Answer, error) {
	if e == nil {
		return Answer{}, ErrUnbound
	}
	binding, bound := e.Bindings[caller]
	if !bound {
		return Answer{}, ErrUnbound
	}
	secretType, storeSource, served := servedApp(e.Policy.Get(), binding.Source)
	if !served {
		return Answer{}, fmt.Errorf("%w: %s", ErrSourceUnserved, binding.Source)
	}
	value, err := e.Store.Read(ctx, storeSource, secretstore.ReadOptions{})
	if err != nil {
		return Answer{}, fmt.Errorf("%w: %s: %w", ErrSourceUnreadable, binding.Source, err)
	}
	value, _ = policy.TrimLineEnding(value)
	response, err := e.GitHub.AppOperation(ctx, secrets.AppSource{Name: binding.Source, Type: secretType, Value: value, AppID: binding.AppID}, call.Request)
	if err != nil {
		return Answer{}, err
	}
	defer response.Body.Close()
	// GitHub's answer is relayed to the caller as data (redact.ReadAnswer, then StreamTo), and no
	// word of it prints here.
	read, err := redact.ReadAnswer(response, wire.AppOperationAnswerLimit)
	switch {
	case errors.Is(err, redact.ErrAnswerTooLarge):
		return Answer{}, fmt.Errorf("%w: %s %s answered more than %d bytes", ErrIncomplete, call.Request.Method, call.Request.Path, wire.AppOperationAnswerLimit)
	case err != nil:
		return Answer{}, secrets.AppFailure(ctx, ErrIncomplete, call.Request, err)
	}
	var body bytes.Buffer
	_, _ = read.StreamTo(&body)
	slog.Info(OperationMessage, "caller", caller, "operation", call.Operation, "app", binding.AppID, "source", binding.Source, "status", response.StatusCode)
	return Answer{Status: response.StatusCode, Header: kept(response.Header), Body: body.Bytes()}, nil
}

// Unresolved is a line for each caller whose every operation the route would refuse, in caller
// order: what the boot logs. listed is each caller name BROKER_API_ACCOUNTS lists that may make App
// operations, and one with no binding is a line; so is each binding whose source set, a live
// policy, serves as no App, whose value the store does not answer, or whose value names another
// App than the binding, each read as an operation reads it (servedApp, Store.Read).
func (e *Executor) Unresolved(ctx context.Context, set *policy.Set, listed []string) []string {
	var bindings map[string]Binding
	if e != nil {
		bindings = e.Bindings
	}
	callers := map[string]bool{}
	for _, caller := range listed {
		callers[caller] = true
	}
	for caller := range bindings {
		callers[caller] = true
	}
	var lines []string
	for _, caller := range slices.Sorted(maps.Keys(callers)) {
		binding, bound := bindings[caller]
		if !bound {
			lines = append(lines, caller+": BROKER_API_ACCOUNTS lists it, and BROKER_GITHUB_APP_OPERATIONS binds it to no App")
			continue
		}
		entry := fmt.Sprintf("%s=%s:%s", caller, binding.Source, binding.AppID)
		secretType, storeSource, served := servedApp(set, binding.Source)
		if !served {
			lines = append(lines, fmt.Sprintf("%s: the policy serves %s as no github-app or github-app-kms secret", entry, binding.Source))
			continue
		}
		value, err := e.Store.Read(ctx, storeSource, secretstore.ReadOptions{})
		if err != nil {
			lines = append(lines, fmt.Sprintf("%s: the store did not answer %s's value: %v", entry, binding.Source, err))
			continue
		}
		value, _ = policy.TrimLineEnding(value)
		if named, err := appIDOf(secretType, value); err != nil || named != binding.AppID {
			lines = append(lines, fmt.Sprintf("%s: %s names App %s, not the binding's", entry, binding.Source, named))
		}
	}
	return lines
}

// appIDOf is the App id value, a github-app or github-app-kms secret's, names.
func appIDOf(secretType, value string) (string, error) {
	parsed, err := secrets.ParseValue(secretType, value)
	if err != nil {
		return "", err
	}
	return cmp.Or(parsed.GitHubApp.AppID, parsed.GitHubAppKMS.AppID), nil
}

// servedApp is the type and store source of name, a github-app or github-app-kms secret, as set
// serves it, and whether it does. Such a secret is served through its profiles and access words alone
// (policy.ReasonGitHubAppByName), each of which carries its source's type and store source, so it
// is read from the first of them set serves: name's own profile, else one of another name. A
// source all of whose profiles set refuses, or whose value it refused, is served by none.
func servedApp(set *policy.Set, name string) (secretType, storeSource string, served bool) {
	for _, candidate := range append([]string{name}, set.ProfilesOf(name)...) {
		secret, ok := set.Secrets[candidate]
		if !ok || (secret.Profile != nil && secret.Profile.Source != name) {
			continue
		}
		secretType, storeSource, minted, err := policy.ParseTypeSource(secret.Source)
		if err == nil && minted && policy.ActsAsGitHubApp(secretType) {
			return secretType, storeSource, true
		}
	}
	return "", "", false
}

// keptHeader is whether an answer carries GitHub's header name: its body's type, its pages
// (Link), its rate limits (X-RateLimit-*), how long it asks a caller to wait (Retry-After), and
// the id GitHub's support names a request by. No other header of GitHub's reaches the caller.
func keptHeader(name string) bool {
	switch name {
	case "Content-Type", "Link", "Retry-After", "X-Github-Request-Id":
		return true
	}
	return strings.HasPrefix(name, "X-Ratelimit-")
}

// kept is header's headers that keptHeader keeps, by their canonical names.
func kept(header http.Header) http.Header {
	out := http.Header{}
	for name, values := range header {
		if canonical := http.CanonicalHeaderKey(name); keptHeader(canonical) {
			out[canonical] = slices.Clone(values)
		}
	}
	return out
}
