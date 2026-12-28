package appops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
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

type Answer struct {
	Status int
	Header http.Header
	Body   []byte
}

const OperationMessage = "broker: GitHub answered a GitHub App operation"

var (
	ErrSourceUnserved   = errors.New("the policy serves the binding profile's credential as no GitHub App")
	ErrSourceUnreadable = errors.New("the binding profile's credential could not be read")
	ErrIncomplete       = errors.New("GitHub's answer to the App operation did not arrive whole")
)

// Source is the credential one App operation is signed as: the credential the caller's binding
// profile names, the secret type and store source the policy serves it from
// (policy.Set.CredentialSource), and the App id the binding profile carries. The App id is the
// binding's and never the stored value's, so a value rewritten to name another App is refused at
// signing (secrets.ErrAppNotBound) rather than signed as whatever it now holds.
type Source struct {
	Credential, Type, StoreSource, AppID string
	// Store is the store StoreSource names a secret of: that of the set the operation is decided
	// under (policy.Set.Store), since two profile generations can read two stores.
	Store secretstore.Reader
	// settings is whether BROKER_GITHUB_APP_OPERATIONS made this binding, on an unconverted store
	// (unconverted.go), and not a binding profile: the executor's refusals of it are then the
	// release before this one's (Source.unreadable, Source.refused).
	settings bool
}

// Executor signs one App operation as the App src names and sends it to GitHub. It reads the
// credential's value at every operation, so a rotated value is used from its next read on.
type Executor struct {
	GitHub secrets.GitHubApp
}

func (e *Executor) Do(ctx context.Context, caller string, src Source, call Call) (Answer, error) {
	value, err := src.Store.Read(ctx, src.StoreSource, secretstore.ReadOptions{})
	if err != nil {
		return Answer{}, fmt.Errorf("%w: %s: %w", src.unreadable(), src.Credential, err)
	}
	value, _ = policy.TrimLineEnding(value)
	response, err := e.GitHub.AppOperation(ctx, secrets.AppSource{Name: src.Credential, Type: src.Type, Value: value, AppID: src.AppID}, call.Request)
	if err != nil {
		return Answer{}, src.refused(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, wire.AppOperationAnswerLimit+1))
	switch {
	case err != nil:
		return Answer{}, secrets.AppFailure(ctx, ErrIncomplete, call.Request, err)
	case len(body) > wire.AppOperationAnswerLimit:
		return Answer{}, fmt.Errorf("%w: %s %s answered more than %d bytes", ErrIncomplete, call.Request.Method, call.Request.Path, wire.AppOperationAnswerLimit)
	}
	slog.Info(OperationMessage, "caller", caller, "operation", call.Operation, "app", src.AppID, "source", src.Credential, "status", response.StatusCode)
	return Answer{Status: response.StatusCode, Header: kept(response.Header), Body: body}, nil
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
