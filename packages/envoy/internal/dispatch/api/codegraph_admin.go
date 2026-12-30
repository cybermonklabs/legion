package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

type codegraphScopeQuery struct {
	Test bool `query:"test" description:"Read the test scope when true. Defaults to production."`
}

type codegraphSourceInput struct {
	Repo              string `json:"repo" required:"true"`
	Branch            string `json:"branch,omitempty" description:"Literal branch name. Defaults to the repository's GitHub default branch."`
	Test              bool   `json:"test,omitempty"`
	RepositoryID      *int64 `json:"repositoryId,omitempty" description:"Expected GitHub repository ID. Required for authorization-only enrollment."`
	AuthorizationOnly bool   `json:"authorization_only,omitempty" description:"Enroll an approved test repository for hosted authorization only."`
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
	RepositoryID  int64  `json:"repositoryId"`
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
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	list, err := codegraphsched.NewAdmin(pool, s.Clock().Now).ListSources(r.Context(), core.V2Query[codegraphScopeQuery](r).Test)
	if err != nil {
		s.writeCodegraphError(w, r, err)
		return
	}
	answer := codegraphSourceList{Revision: list.Revision, Sources: make([]codegraphSourceView, 0, len(list.Sources))}
	for _, source := range list.Sources {
		if source.Enabled {
			answer.Sources = append(answer.Sources, codegraphSourceView{Repo: source.Repo, RepositoryID: source.RepositoryID, DefaultBranch: source.DefaultBranch})
		}
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) addCodegraphSource(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[codegraphSourceInput](r)
	parts := codegraphRepository.FindStringSubmatch(input.Repo)
	if parts == nil {
		core.WriteError(w, r, apicode.InvalidBody, "repo must name github.com/owner/repository")
		return
	}
	repo := strings.ToLower(input.Repo)
	source := codegraphsched.Source{Repo: repo, DefaultBranch: input.Branch, Test: input.Test, Enabled: true, AuthorizationOnly: input.AuthorizationOnly}
	approvedID := s.Deps.CodegraphAuthorizationOnlySources[repo]
	if input.AuthorizationOnly {
		if !input.Test {
			core.WriteError(w, r, apicode.InvalidBody, "authorization-only enrollment requires test=true")
			return
		}
		if !s.verifyCodegraphTestBuckets(w, r) {
			return
		}
		if approvedID <= 0 || input.RepositoryID == nil || *input.RepositoryID != approvedID {
			core.WriteError(w, r, apicode.InvalidBody, "authorization-only enrollment requires an approved repository and exact GitHub repository ID")
			return
		}
		source.RepositoryID = approvedID
	} else {
		if approvedID > 0 {
			core.WriteError(w, r, apicode.InvalidBody, "the approved repository requires authorization-only enrollment")
			return
		}
		metadata, err := s.codegraphRepositoryMetadata(r.Context(), parts[1], parts[2])
		if err != nil || metadata.ID <= 0 || !strings.EqualFold(metadata.FullName, parts[1]+"/"+parts[2]) {
			core.WriteError(w, r, apicode.SourceAccess, "GitHub did not verify the repository's current name, ID and default branch")
			return
		}
		if input.RepositoryID != nil && *input.RepositoryID != metadata.ID {
			core.WriteError(w, r, apicode.InvalidBody, "repositoryId does not match the repository's GitHub ID")
			return
		}
		source.RepositoryID = metadata.ID
		if source.DefaultBranch == "" {
			source.DefaultBranch = metadata.DefaultBranch
		}
	}
	s.mutateCodegraph(w, r, func(ctx context.Context, admin *codegraphsched.Admin) error {
		return admin.AddSource(ctx, source)
	})
}

func (s *server) codegraphRepositoryMetadata(ctx context.Context, owner, repo string) (githubapp.RepositoryAnswer, error) {
	app := s.Deps.GitHub
	metadata, err := app.Repository(ctx, "", owner, repo)
	if errors.Is(err, githubapp.ErrRepositoryUnreadable) {
		token, tokenErr := app.RepositoryToken(ctx, owner, repo)
		if tokenErr != nil {
			return githubapp.RepositoryAnswer{}, tokenErr
		}
		metadata, err = app.Repository(ctx, token, owner, repo)
	}
	return metadata, err
}

func (s *server) removeCodegraphSource(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[codegraphSourceRemoval](r)
	s.mutateCodegraph(w, r, func(ctx context.Context, admin *codegraphsched.Admin) error {
		return admin.RemoveSource(ctx, input.Repo, input.Test)
	})
}

func (s *server) withdrawCodegraphGeneration(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[codegraphWithdrawal](r)
	s.mutateCodegraph(w, r, func(ctx context.Context, admin *codegraphsched.Admin) error {
		return admin.Withdraw(ctx, input.Generation, input.Test)
	})
}

func (s *server) faultCodegraphSource(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[codegraphFaultInput](r)
	s.mutateCodegraph(w, r, func(ctx context.Context, admin *codegraphsched.Admin) error {
		return admin.SetFault(ctx, input.Repo, codegraphsched.Fault{
			Kind: input.Kind, Bucket: input.Bucket, Seconds: input.Seconds, EveryAttempt: input.EveryAttempt,
		})
	})
}

func (s *server) listCodegraphEngines(w http.ResponseWriter, r *http.Request) {
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	engines, err := codegraphsched.NewAdmin(pool, s.Clock().Now).ListEngines(r.Context(), core.V2Query[codegraphScopeQuery](r).Test)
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
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) addCodegraphEngine(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[codegraphEngineInput](r)
	var compact bytes.Buffer
	if !codegraphRelease.MatchString(input.Release) || !codegraphDigest.MatchString(input.ArchiveSHA256) ||
		json.Compact(&compact, input.Engine) != nil || len(compact.Bytes()) == 0 || compact.Bytes()[0] != '{' {
		core.WriteError(w, r, apicode.InvalidBody, "a release tag, archive SHA-256, and engine JSON object are required")
		return
	}
	var identity codegraphEngineIdentity
	if err := json.Unmarshal(compact.Bytes(), &identity); err != nil || identity.CLI != strings.TrimPrefix(input.Release, "v") {
		core.WriteError(w, r, apicode.InvalidBody, "engine CLI version does not match the release tag")
		return
	}
	digest := sha256.Sum256(compact.Bytes())
	if input.Hash != hex.EncodeToString(digest[:]) {
		core.WriteError(w, r, apicode.InvalidBody, "hash does not match the engine JSON")
		return
	}
	if input.Settings == nil {
		core.WriteError(w, r, apicode.InvalidBody, "settings must be an object")
		return
	}
	if err := identity.verifySettings(input.Settings); err != nil {
		core.WriteError(w, r, apicode.InvalidBody, err.Error())
		return
	}
	s.mutateCodegraph(w, r, func(ctx context.Context, admin *codegraphsched.Admin) error {
		return admin.AddEngine(ctx, codegraphsched.Engine{
			Hash: input.Hash, Release: input.Release, ArchiveSHA256: input.ArchiveSHA256,
			JSON: compact.Bytes(), Settings: input.Settings, Test: input.Test,
		})
	})
}

type codegraphEngineIdentity struct {
	CLI                  string `json:"cli"`
	AmbiguousNameCeiling uint64 `json:"ambiguousNameCeiling"`
	ParseTimeoutMS       uint64 `json:"parseTimeoutMs"`
	ValueReferences      *bool  `json:"valueReferences"`
}

func (identity codegraphEngineIdentity) verifySettings(settings map[string]string) error {
	// These are the fork's defaults for an unset setting in base engine-id.
	ambiguousNameCeiling, parseTimeoutMS := uint64(500), uint64(10000)
	valueReferences := true
	for setting, value := range settings {
		if strings.ContainsRune(value, 0) {
			return errors.New("settings must contain no NUL bytes")
		}
		if err := codegraphbases.CheckEngineSetting(setting); err != nil {
			return err
		}
		var target *uint64
		switch setting {
		case codegraphbases.AmbiguousNameCeilingSetting:
			target = &ambiguousNameCeiling
		case codegraphbases.ParseTimeoutSetting:
			target = &parseTimeoutMS
		case codegraphbases.ValueReferencesSetting:
			valueReferences = value != "0"
			continue
		default:
			return fmt.Errorf("engine setting %q has no engine JSON field to check", setting)
		}
		if value != "" {
			parsed, err := strconv.ParseUint(strings.TrimSpace(value), 10, 53)
			if err != nil || parsed == 0 {
				return fmt.Errorf("%s must be a positive decimal integer or empty", setting)
			}
			*target = parsed
		}
	}
	if identity.AmbiguousNameCeiling != ambiguousNameCeiling {
		return errors.New("engine JSON does not match CODEGRAPH_AMBIGUOUS_NAME_CEILING")
	}
	if identity.ParseTimeoutMS != parseTimeoutMS {
		return errors.New("engine JSON does not match CODEGRAPH_PARSE_TIMEOUT_MS")
	}
	if identity.ValueReferences == nil || *identity.ValueReferences != valueReferences {
		return errors.New("engine JSON does not match CODEGRAPH_VALUE_REFS")
	}
	return nil
}

func (s *server) changeCodegraphEngine(change func(*codegraphsched.Admin, context.Context, string, bool) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		input := core.V2Body[codegraphEngineSelection](r)
		s.mutateCodegraph(w, r, func(ctx context.Context, admin *codegraphsched.Admin) error {
			return change(admin, ctx, input.Hash, input.Test)
		})
	}
}

func (s *server) requestCodegraphProbe(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[codegraphProbeInput](r)
	if !input.Test {
		core.WriteError(w, r, apicode.InvalidBody, "fetch probes require test=true")
		return
	}
	var receipt codegraphProbeReceipt
	if s.writeCodegraph(w, r, func(ctx context.Context, admin *codegraphsched.Admin) error {
		var err error
		receipt.Job, err = admin.EnqueueFetchProbe(ctx, input.Repo, input.Worker)
		return err
	}) {
		core.WriteJSON(w, http.StatusAccepted, receipt)
	}
}

func (s *server) getCodegraphProbe(w http.ResponseWriter, r *http.Request) {
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	status, err := codegraphsched.NewAdmin(pool, s.Clock().Now).FetchProbe(r.Context(), r.PathValue("job"))
	if err != nil {
		s.writeCodegraphError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, status)
}

func (s *server) mutateCodegraph(w http.ResponseWriter, r *http.Request, mutate func(context.Context, *codegraphsched.Admin) error) {
	if s.writeCodegraph(w, r, mutate) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *server) writeCodegraph(w http.ResponseWriter, r *http.Request, mutate func(context.Context, *codegraphsched.Admin) error) bool {
	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	defer tx.Rollback(ctx)
	admin := codegraphsched.NewAdminTx(tx, s.Clock().Now).WithBuildProfileCheck(s.Deps.CodegraphBuildProfile)
	if err := mutate(ctx, admin); err != nil {
		s.writeCodegraphError(w, r, err)
		return false
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *server) writeCodegraphError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, codegraphsched.ErrInvalid):
		core.WriteError(w, r, apicode.InvalidBody, err.Error())
	case errors.Is(err, codegraphsched.ErrNotFound):
		core.WriteError(w, r, apicode.NotFound, err.Error())
	case errors.Is(err, codegraphsched.ErrConflict):
		core.WriteError(w, r, apicode.AlreadyActioned, err.Error())
	default:
		s.WriteHandlerError(w, r, err)
	}
}

func codegraphAdminWrite(resource, description string, input any, handler http.HandlerFunc) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/" + resource, Versions: core.OnlyV2,
		Caller: core.CallerRule{Kind: core.CallerAdminApproveForAPI}, Sight: core.SightPathForAPI, Scope: core.ScopeProjectForAPI,
		ProjectOf: core.ProjectPathCodegraphOwner, OwnProjectOnly: true,
		Description: description, Handler: handler, Resource: resource, Kind: core.KindCollectionForAPI,
		GoingExempt: "a CodeGraph operator changes base settings directly",
		Body:        core.RequestBody{Kind: core.BodyJSON, Type: input},
		Shape:       core.RouteShape{Status: http.StatusNoContent},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, adminRequiredRefusal, core.ProjectMissingRefusal,
			{Condition: apicode.CodegraphInputInvalid, Code: apicode.InvalidBody},
			{Condition: apicode.CodegraphRowMissing, Code: apicode.NotFound},
			{Condition: apicode.CodegraphWriteConflict, Code: apicode.AlreadyActioned},
		},
	}
}
