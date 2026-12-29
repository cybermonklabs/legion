package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

type codegraphScopeQuery struct {
	Test bool `query:"test" description:"Read the test scope when true. Defaults to production."`
}

type codegraphSourceInput struct {
	Repo   string `json:"repo" required:"true"`
	Branch string `json:"branch,omitempty" description:"Literal branch name. Defaults to the repository's GitHub default branch."`
	Test   bool   `json:"test,omitempty"`
}

type codegraphSourceRemoval struct {
	Repo string `json:"repo" required:"true"`
	Test bool   `json:"test,omitempty"`
}

type codegraphWithdrawal struct {
	Generation string `json:"generation" required:"true"`
	Test       bool   `json:"test,omitempty"`
}

type codegraphFaultInput struct {
	Repo         string `json:"repo" required:"true"`
	Kind         string `json:"kind" required:"true" enum:"invariant,hold-publish,hold-publish-until,fail-upload"`
	Bucket       string `json:"bucket,omitempty" enum:"us-west1,us-central1"`
	Seconds      int    `json:"seconds,omitempty"`
	EveryAttempt bool   `json:"every_attempt,omitempty"`
}

type codegraphSourceView struct {
	Repo          string `json:"repo"`
	DefaultBranch string `json:"default_branch"`
}

type codegraphSourceList struct {
	Revision int64                 `json:"revision"`
	Sources  []codegraphSourceView `json:"sources"`
}

type codegraphEngineSelection struct {
	Hash string `json:"hash" required:"true"`
	Test bool   `json:"test,omitempty"`
}

type codegraphEngineInput struct {
	Hash          string            `json:"hash" required:"true"`
	Release       string            `json:"release" required:"true"`
	ArchiveSHA256 string            `json:"archive_sha256" required:"true"`
	Engine        json.RawMessage   `json:"engine" required:"true"`
	Settings      map[string]string `json:"settings" required:"true"`
	Test          bool              `json:"test,omitempty"`
}

type codegraphEngineView struct {
	Hash          string            `json:"hash"`
	Release       string            `json:"release"`
	ArchiveSHA256 string            `json:"archive_sha256"`
	Engine        json.RawMessage   `json:"engine"`
	Settings      map[string]string `json:"settings"`
	State         string            `json:"state"`
	ActivatedAt   *time.Time        `json:"activated_at"`
	RetireAt      *time.Time        `json:"retire_at"`
}

type codegraphEngineList struct {
	Engines []codegraphEngineView `json:"engines"`
}

type codegraphProbeInput struct {
	Repo   string `json:"repo" required:"true"`
	Worker string `json:"worker" required:"true"`
	Test   bool   `json:"test" required:"true"`
}

type codegraphProbeReceipt struct {
	Job string `json:"job"`
}

var (
	codegraphRepository = regexp.MustCompile(`(?i)^github\.com/([a-z0-9][a-z0-9-]*)/([a-z0-9_][a-z0-9_.-]*|\.[a-z0-9_][a-z0-9_.-]*)$`)
	codegraphRelease    = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z]+(?:[.+-][0-9A-Za-z]+)*)?$`)
	codegraphDigest     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func (s *server) listCodegraphSources(w http.ResponseWriter, r *http.Request) {
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	list, err := codegraphsched.NewAdmin(pool, s.clock().Now).ListSources(r.Context(), v2Query[codegraphScopeQuery](r).Test)
	if err != nil {
		s.writeCodegraphError(w, r, err)
		return
	}
	answer := codegraphSourceList{Revision: list.Revision, Sources: make([]codegraphSourceView, 0, len(list.Sources))}
	for _, source := range list.Sources {
		if source.Enabled {
			answer.Sources = append(answer.Sources, codegraphSourceView{Repo: source.Repo, DefaultBranch: source.DefaultBranch})
		}
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) addCodegraphSource(w http.ResponseWriter, r *http.Request) {
	input := v2Body[codegraphSourceInput](r)
	if input.Branch == "" {
		parts := codegraphRepository.FindStringSubmatch(input.Repo)
		if parts == nil {
			writeError(w, r, apicode.InvalidBody, "repo must name github.com/owner/repository")
			return
		}
		branch, err := s.codegraphDefaultBranch(r.Context(), parts[1], parts[2])
		if err != nil {
			writeError(w, r, apicode.SourceAccess, "could not read the repository's default branch from GitHub; supply --branch to configure it explicitly")
			return
		}
		input.Branch = branch
	}
	s.mutateCodegraph(w, r, func(ctx context.Context, admin *codegraphsched.Admin) error {
		return admin.AddSource(ctx, codegraphsched.Source{Repo: input.Repo, DefaultBranch: input.Branch, Test: input.Test, Enabled: true})
	})
}

func (s *server) codegraphDefaultBranch(ctx context.Context, owner, repo string) (string, error) {
	app := s.deps.GitHub
	metadata, err := app.Repository(ctx, "", owner, repo)
	if errors.Is(err, githubapp.ErrRepositoryUnreadable) {
		token, tokenErr := app.RepositoryToken(ctx, owner, repo)
		if tokenErr != nil {
			return "", tokenErr
		}
		metadata, err = app.Repository(ctx, token, owner, repo)
	}
	return metadata.DefaultBranch, err
}

func (s *server) removeCodegraphSource(w http.ResponseWriter, r *http.Request) {
	input := v2Body[codegraphSourceRemoval](r)
	s.mutateCodegraph(w, r, func(ctx context.Context, admin *codegraphsched.Admin) error {
		return admin.RemoveSource(ctx, input.Repo, input.Test)
	})
}

func (s *server) withdrawCodegraphGeneration(w http.ResponseWriter, r *http.Request) {
	input := v2Body[codegraphWithdrawal](r)
	s.mutateCodegraph(w, r, func(ctx context.Context, admin *codegraphsched.Admin) error {
		return admin.Withdraw(ctx, input.Generation, input.Test)
	})
}

func (s *server) faultCodegraphSource(w http.ResponseWriter, r *http.Request) {
	input := v2Body[codegraphFaultInput](r)
	s.mutateCodegraph(w, r, func(ctx context.Context, admin *codegraphsched.Admin) error {
		return admin.SetFault(ctx, input.Repo, codegraphsched.Fault{
			Kind: input.Kind, Bucket: input.Bucket, Seconds: input.Seconds, EveryAttempt: input.EveryAttempt,
		})
	})
}

func (s *server) listCodegraphEngines(w http.ResponseWriter, r *http.Request) {
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	engines, err := codegraphsched.NewAdmin(pool, s.clock().Now).ListEngines(r.Context(), v2Query[codegraphScopeQuery](r).Test)
	if err != nil {
		s.writeCodegraphError(w, r, err)
		return
	}
	answer := codegraphEngineList{Engines: make([]codegraphEngineView, 0, len(engines))}
	for _, engine := range engines {
		answer.Engines = append(answer.Engines, codegraphEngineView{
			Hash: engine.Hash, Release: engine.Release, ArchiveSHA256: engine.ArchiveSHA256,
			Engine: engine.JSON, Settings: engine.Settings, State: string(engine.State),
			ActivatedAt: engine.ActivatedAt, RetireAt: engine.RetireAt,
		})
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) addCodegraphEngine(w http.ResponseWriter, r *http.Request) {
	input := v2Body[codegraphEngineInput](r)
	var compact bytes.Buffer
	if !codegraphRelease.MatchString(input.Release) || !codegraphDigest.MatchString(input.ArchiveSHA256) ||
		json.Compact(&compact, input.Engine) != nil || len(compact.Bytes()) == 0 || compact.Bytes()[0] != '{' {
		writeError(w, r, apicode.InvalidBody, "a release tag, archive SHA-256, and engine JSON object are required")
		return
	}
	var version struct {
		CLI string `json:"cli"`
	}
	if err := json.Unmarshal(compact.Bytes(), &version); err != nil || version.CLI != strings.TrimPrefix(input.Release, "v") {
		writeError(w, r, apicode.InvalidBody, "engine CLI version does not match the release tag")
		return
	}
	digest := sha256.Sum256(compact.Bytes())
	if input.Hash != hex.EncodeToString(digest[:]) {
		writeError(w, r, apicode.InvalidBody, "hash does not match the engine JSON")
		return
	}
	if input.Settings == nil {
		writeError(w, r, apicode.InvalidBody, "settings must be an object")
		return
	}
	for _, value := range input.Settings {
		if strings.ContainsRune(value, 0) {
			writeError(w, r, apicode.InvalidBody, "settings must contain no NUL bytes")
			return
		}
	}
	s.mutateCodegraph(w, r, func(ctx context.Context, admin *codegraphsched.Admin) error {
		return admin.AddEngine(ctx, codegraphsched.Engine{
			Hash: input.Hash, Release: input.Release, ArchiveSHA256: input.ArchiveSHA256,
			JSON: compact.Bytes(), Settings: input.Settings, Test: input.Test,
		})
	})
}

func (s *server) changeCodegraphEngine(change func(*codegraphsched.Admin, context.Context, string, bool) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		input := v2Body[codegraphEngineSelection](r)
		s.mutateCodegraph(w, r, func(ctx context.Context, admin *codegraphsched.Admin) error {
			return change(admin, ctx, input.Hash, input.Test)
		})
	}
}

func (s *server) requestCodegraphProbe(w http.ResponseWriter, r *http.Request) {
	input := v2Body[codegraphProbeInput](r)
	if !input.Test {
		writeError(w, r, apicode.InvalidBody, "fetch probes require test=true")
		return
	}
	var receipt codegraphProbeReceipt
	if s.writeCodegraph(w, r, func(ctx context.Context, admin *codegraphsched.Admin) error {
		var err error
		receipt.Job, err = admin.EnqueueFetchProbe(ctx, input.Repo, input.Worker)
		return err
	}) {
		WriteJSON(w, http.StatusAccepted, receipt)
	}
}

func (s *server) getCodegraphProbe(w http.ResponseWriter, r *http.Request) {
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	status, err := codegraphsched.NewAdmin(pool, s.clock().Now).FetchProbe(r.Context(), r.PathValue("job"))
	if err != nil {
		s.writeCodegraphError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, status)
}

func (s *server) mutateCodegraph(w http.ResponseWriter, r *http.Request, mutate func(context.Context, *codegraphsched.Admin) error) {
	if s.writeCodegraph(w, r, mutate) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *server) writeCodegraph(w http.ResponseWriter, r *http.Request, mutate func(context.Context, *codegraphsched.Admin) error) bool {
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	defer tx.Rollback(ctx)
	if err := mutate(ctx, codegraphsched.NewAdminTx(tx, s.clock().Now)); err != nil {
		s.writeCodegraphError(w, r, err)
		return false
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *server) writeCodegraphError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, codegraphsched.ErrInvalid):
		writeError(w, r, apicode.InvalidBody, err.Error())
	case errors.Is(err, codegraphsched.ErrNotFound):
		writeError(w, r, apicode.NotFound, err.Error())
	case errors.Is(err, codegraphsched.ErrConflict):
		writeError(w, r, apicode.AlreadyActioned, err.Error())
	default:
		s.writeHandlerError(w, r, err)
	}
}

func codegraphAdminWrite(resource, description string, input any, handler http.HandlerFunc) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/" + resource, Versions: onlyV2,
		Caller: callerRule{Kind: callerAdminApprove}, Sight: sightPath, Scope: scopeProject,
		ProjectOf: projectPathCodegraphOwner, OwnProjectOnly: true,
		Description: description, Handler: handler, Resource: resource, Kind: kindCollection,
		GoingExempt: "a CodeGraph operator changes base settings directly",
		Body:        requestBody{Kind: bodyJSON, Type: input},
		Shape:       routeShape{Status: http.StatusNoContent},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, adminRequiredRefusal, projectMissingRefusal,
			{Condition: apicode.CodegraphInputInvalid, Code: apicode.InvalidBody},
			{Condition: apicode.CodegraphRowMissing, Code: apicode.NotFound},
			{Condition: apicode.CodegraphWriteConflict, Code: apicode.AlreadyActioned},
		},
	}
}
