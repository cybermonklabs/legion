package appops

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

var Reads = []string{
	wire.AppOperationGetApp,
	wire.AppOperationListInstallations,
	wire.AppOperationGetInstallation,
	wire.AppOperationGetRepositoryInstallation,
}

var All = append(slices.Clone(Reads),
	wire.AppOperationListHookDeliveries,
	wire.AppOperationGetHookDelivery,
	wire.AppOperationRedeliverHookDelivery,
)

const maxPerPage = 100

const maxCursorBytes = 256

var ErrInvalid = errors.New("not an App operation the broker makes")

var ErrRepositoryUnnamed = errors.New("the App operation names a repository its call does not carry")

type Call struct {
	Operation  string
	Request    secrets.AppRequest
	Repository string
}

func ValidRepositoryPattern(pattern string) bool {
	owner, name, ok := strings.Cut(pattern, "/")
	return ok && githubname.ValidLogin(owner) && (name == "*" || githubname.ValidRepositoryName(name))
}

func InRepositories(patterns []string, repository string) bool {
	owner, _, _ := strings.Cut(repository, "/")
	for _, pattern := range patterns {
		if strings.EqualFold(pattern, repository) || strings.EqualFold(pattern, owner+"/*") {
			return true
		}
	}
	return false
}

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

func perPage(body wire.AppOperationRequest) error {
	if body.PerPage < 1 || body.PerPage > maxPerPage {
		return fmt.Errorf("%w: %s needs a per_page from 1 to %d", ErrInvalid, body.Operation, maxPerPage)
	}
	return nil
}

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

func CallOf(body wire.AppOperationRequest) (Call, error) {
	return callOf(operations, body)
}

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

type Binding struct {
	Source string
	AppID  string
}

type Answer struct {
	Status int
	Header http.Header
	Body   []byte
}

const OperationMessage = "broker: GitHub answered a GitHub App operation"

var (
	ErrUnbound          = errors.New("no App is bound to this caller's operations")
	ErrSourceUnserved   = errors.New("the policy serves the binding's source as no GitHub App")
	ErrSourceUnreadable = errors.New("the binding's source could not be read")
	ErrIncomplete       = errors.New("GitHub's answer to the App operation did not arrive whole")
)

// Executor makes the App operations. A caller's App is the one Bindings names, its key the stored
// secret the policy serves that App from, read from the store of the set the operation is decided
// under.
type Executor struct {
	Policy   *policy.Current
	GitHub   secrets.GitHubApp
	Bindings map[string]Binding
	// Log takes the github_quota_refusal and github_quota_inspection_gap lines of each 403 or 429
	// GitHub gives an App operation (githubrate.LogRefusal); nil writes them to slog's default.
	Log *slog.Logger
}

// errPolicyMoved is an operation stopped just before it was sent, since the committed policy had
// moved past the one it was decided and signed under.
var errPolicyMoved = fmt.Errorf("%w: it moved while the App operation was signed", policy.ErrPolicyStale)

// Do makes call as caller's App. An operation is a call to GitHub and no transaction of the
// broker's, so no lock can hold the policy still for it. It is decided under the committed
// revision itself (policy.Current.AtHeadRevision), since a revision can narrow the App's tags and no
// later check would find that, and the head is read again once the request is signed and its
// connection open, immediately before it is sent. A policy that moved by then sends nothing, and
// the operation is decided again, a bounded number of times under one policy and afresh under each
// one that activates (policy.Tries). One that was sent is never sent again for the policy's sake.
func (e *Executor) Do(ctx context.Context, caller string, call Call) (Answer, error) {
	if e == nil {
		return Answer{}, ErrUnbound
	}
	binding, bound := e.Bindings[caller]
	if !bound {
		return Answer{}, ErrUnbound
	}
	ctx = policy.OneCatchUp(ctx)
	var tries policy.Tries
	for {
		set, err := e.Policy.AtHeadRevision(ctx)
		if err != nil {
			return Answer{}, err
		}
		if !tries.Under(set) {
			return Answer{}, errPolicyMoved
		}
		answer, err := e.do(ctx, set, caller, binding, call)
		if !errors.Is(err, errPolicyMoved) {
			return answer, err
		}
	}
}

// do is one decision of Do under set, and the call it allows.
func (e *Executor) do(ctx context.Context, set *policy.Set, caller string, binding Binding, call Call) (Answer, error) {
	secretType, storeSource, served := servedApp(set, binding.Source)
	if !served {
		return Answer{}, fmt.Errorf("%w: %s", ErrSourceUnserved, binding.Source)
	}
	value, err := set.Store().Read(ctx, storeSource, secretstore.ReadOptions{})
	if err != nil {
		return Answer{}, fmt.Errorf("%w: %s: %w", ErrSourceUnreadable, binding.Source, err)
	}
	value, _ = policy.TrimLineEnding(value)
	call.Request.Check = func(ctx context.Context) error {
		holds, err := e.Policy.HoldsRevision(ctx, set.Head)
		if err == nil && !holds {
			err = errPolicyMoved
		}
		return err
	}
	response, err := e.GitHub.AppOperation(ctx, secrets.AppSource{Name: binding.Source, Type: secretType, Value: value, AppID: binding.AppID}, call.Request)
	if err != nil {
		return Answer{}, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, wire.AppOperationAnswerLimit+1))
	githubrate.LogRefusal(e.Log, githubrate.AppKey(binding.AppID), binding.AppID, call.Request.Path, response.StatusCode, response.Header,
		body, err == nil && len(body) <= wire.AppOperationAnswerLimit, time.Now())
	switch {
	case err != nil:
		return Answer{}, secrets.AppFailure(ctx, ErrIncomplete, call.Request, err)
	case len(body) > wire.AppOperationAnswerLimit:
		return Answer{}, fmt.Errorf("%w: %s %s answered more than %d bytes", ErrIncomplete, call.Request.Method, call.Request.Path, wire.AppOperationAnswerLimit)
	}
	slog.Info(OperationMessage, "caller", caller, "operation", call.Operation, "app", binding.AppID, "source", binding.Source, "status", response.StatusCode)
	return Answer{Status: response.StatusCode, Header: kept(response.Header), Body: body}, nil
}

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
		value, err := set.Store().Read(ctx, storeSource, secretstore.ReadOptions{})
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

func appIDOf(secretType, value string) (string, error) {
	parsed, err := secrets.ParseValue(secretType, value)
	if err != nil {
		return "", err
	}
	return cmp.Or(parsed.GitHubApp.AppID, parsed.GitHubAppKMS.AppID), nil
}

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

func keptHeader(name string) bool {
	switch name {
	case "Content-Type", "Link", "Retry-After", "X-Github-Request-Id":
		return true
	}
	return strings.HasPrefix(name, "X-Ratelimit-")
}

func kept(header http.Header) http.Header {
	out := http.Header{}
	for name, values := range header {
		if canonical := http.CanonicalHeaderKey(name); keptHeader(canonical) {
			out[canonical] = slices.Clone(values)
		}
	}
	return out
}
