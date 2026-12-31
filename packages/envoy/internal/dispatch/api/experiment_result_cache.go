package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	experimentCacheUnavailable = "Not ready. Current access could not be verified."
	experimentCacheLive        = "live"
	experimentCacheHit         = "hit"
	experimentCacheWithheld    = "withheld"

	experimentCacheRefreshEvery = time.Minute
	experimentCacheRefreshLimit = 2 * time.Minute
	experimentCacheAccessLimit  = 3 * time.Second
	experimentCacheWorkLimit    = 4
	experimentCacheCopyLimit    = 256
	experimentCacheCopyIDLimit  = 256
	experimentCacheScopeLimit   = 64 << 10
	experimentCacheReadBudget   = 96 << 20
)

var errExperimentCacheScopeChanged = errors.New("experiment item read scope changed")

type experimentCacheReader struct {
	kind, id, project, authority string
}

func experimentCacheReaderOf(actor model.Actor) (experimentCacheReader, error) {
	argument, err := access.CredentialArgument(actor)
	reader := experimentCacheReader{kind: actor.Kind, id: actor.ID, authority: string(argument)}
	if actor.Project != nil {
		reader.project = *actor.Project
	}
	return reader, err
}

type experimentCacheKey struct {
	reader         experimentCacheReader
	project, label string
	from, to       time.Time
	exact          bool
}

type experimentCacheScope struct {
	keys, issueVersions string
	authority           experimentCacheAuthority
}

type experimentCacheAuthority struct {
	visibility, person, groups, projects string
}

type experimentCacheSelection struct {
	scope, others   experimentCacheScope
	store           telemetry.Scope
	keys, otherKeys []string

	tokenExpiresAt, tokenExpiresBy time.Time
}

type experimentCacheToken struct {
	id, owner string
	readOnly  bool
}

type experimentCacheRequest struct {
	key      experimentCacheKey
	token    experimentCacheToken
	reusable bool
}

func (s *server) experimentItemRequest(r *http.Request, key experimentCacheKey) (experimentCacheRequest, error) {
	caller, human, admitted := core.AdmittedCallerOf(r)
	if !admitted {
		return experimentCacheRequest{}, core.ErrNoAdmittedCaller
	}
	reader, err := experimentCacheReaderOf(caller)
	if err != nil {
		return experimentCacheRequest{}, err
	}
	key.reader = reader
	if s.Telemetry != nil {
		key.exact = s.Telemetry.ExactExperimentHours()
	}
	req := experimentCacheRequest{key: key, reusable: human && caller.Act == nil}
	if credential := caller.Credential; credential.TokenID != "" && !credential.TokenExpiresAt.IsZero() {
		owner := caller.ID
		if caller.Owner != nil {
			owner = *caller.Owner
		}
		req.token = experimentCacheToken{id: credential.TokenID, owner: model.CanonicalLogin(owner), readOnly: credential.ReadOnly}
		req.reusable = false
	}
	return req, nil
}

var experimentCacheSelectionSQL = `
	with token as materialized (
		select projects, revoked_at, expires_at from agent_tokens
		where not $6 and id = nullif($4, '')::uuid and owner = $5
		union all
		select '{}'::text[], revoked_at, expires_at from agent_read_tokens
		where $6 and id = nullif($4, '')::uuid and owner = $5
	), credential as (
		select case when $4 = '' then $3::jsonb
			else jsonb_set($3::jsonb, '{listed}', coalesce(to_jsonb(token.projects), '[]'::jsonb)) end as argument,
			token.revoked_at, token.expires_at
		from (values (1)) as seed(n) left join token on true
	), allowed as materialized (
		select ` + access.ResolveArgumentSQL("credential.argument") + ` as viewer, revoked_at, expires_at
		from credential
	), visible as materialized (
		select jsonb_array_elements_text(viewer->'sees') as key from allowed
	)
	select viewer, expires_at, revoked_at is not null, clock_timestamp(),
		coalesce((select xmin::text from people where email = viewer->>'person'), ''),
		array(select (member.group_name, member.xmin::text)::text
			from access_group_members member
			where member.person = viewer->>'person' and exists (
				select 1 from project_access listed join visible on visible.key = listed.project_key
				where listed.principal_kind = 'group' and listed.principal = member.group_name)
			order by member.group_name collate "C"),
		array(select (revision.project_key, sum(revision.weight))::text
			from question_project_revisions revision join visible on visible.key = revision.project_key
			group by revision.project_key order by revision.project_key collate "C"),
		roster.keys, roster.versions, roster.other_keys, roster.other_versions
	from allowed cross join lateral (
		select array_agg(i.key order by i.key) filter (where $2 = any(i.labels)) as keys,
			coalesce(string_agg(i.xmin::text, ',' order by i.key) filter (where $2 = any(i.labels)), '') as versions,
			array_agg(i.key order by i.key) filter (where not ($2 = any(i.labels))) as other_keys,
			coalesce(string_agg(i.xmin::text, ',' order by i.key) filter (where not ($2 = any(i.labels))), '') as other_versions
		from issues i where $2 <> '' and i.project_key = $1 and ($7 or $2 = any(i.labels))
			and ` + access.ProjectClause("i.project_key", "allowed.viewer") + `
	) roster`

func (s *server) experimentCacheSelect(ctx context.Context, req experimentCacheRequest, others bool) (experimentCacheSelection, error) {
	var selected experimentCacheSelection
	var encoded []byte
	var expires *time.Time
	var revoked bool
	var sent, checkedAt time.Time
	var groups, projects []string
	token := req.token
	if token.id != "" {
		sent = s.Clock().Now()
	}
	err := s.Deps.Store.Pool.QueryRow(ctx, experimentCacheSelectionSQL, req.key.project, req.key.label,
		req.key.reader.authority, token.id, token.owner, token.readOnly, others).
		Scan(&encoded, &expires, &revoked, &checkedAt, &selected.scope.authority.person, &groups, &projects,
			&selected.keys, &selected.scope.issueVersions, &selected.otherKeys, &selected.others.issueVersions)
	switch {
	case err != nil:
		return experimentCacheSelection{}, err
	case revoked:
		return experimentCacheSelection{}, core.Errorf(apicode.TokenRevoked, "agent token has been revoked")
	case expires != nil && !checkedAt.Before(*expires):
		return experimentCacheSelection{}, experimentCacheTokenExpired(*expires)
	case token.id != "" && expires == nil:
		return experimentCacheSelection{}, core.Errorf(apicode.Unauthorized, "invalid bearer token")
	}
	if expires != nil {
		selected.tokenExpiresAt = *expires
		selected.tokenExpiresBy = sent.Add(expires.Sub(checkedAt))
	}
	viewer, err := access.ArgumentViewer(encoded)
	if err != nil {
		return experimentCacheSelection{}, err
	}
	if !viewer.Reads(req.key.project) {
		return experimentCacheSelection{}, core.Errorf(apicode.ProjectNotFound, "project not found")
	}
	selected.scope.keys = strings.Join(selected.keys, "\x00")
	selected.scope.authority.visibility = string(encoded)
	selected.scope.authority.groups = strings.Join(groups, "\x00")
	selected.scope.authority.projects = strings.Join(projects, "\x00")
	selected.others.keys = strings.Join(selected.otherKeys, "\x00")
	selected.others.authority = selected.scope.authority
	selected.store = telemetry.Scope{Project: req.key.project, Visible: viewer.Sees}
	return selected, nil
}

func experimentLabelNotFound(project, label string) error {
	return core.Errorf(apicode.NotFound, "no issue of %s this caller may read carries the label %s", project, label)
}

func experimentCacheTokenExpired(expires time.Time) *apicode.Refused {
	return core.Errorf(apicode.TokenExpired,
		"agent token expired at %s; its owner mints a new one in Settings", expires.Format(time.RFC3339Nano))
}

func experimentCacheAuthorizationError(err error) *apicode.Refused {
	refused, ok := errors.AsType[*apicode.Refused](err)
	if ok {
		switch refused.Code {
		case apicode.ProjectNotFound, apicode.TokenRevoked, apicode.TokenExpired, apicode.Unauthorized:
			return refused
		}
	}
	return nil
}

func (s *server) experimentCacheWindow(ctx context.Context, req experimentCacheRequest, want experimentCacheScope, host string, others bool) (experimentReading, error) {
	var changed atomic.Bool
	var denied atomic.Pointer[apicode.Refused]
	read, err := s.readExperimentWindowOf(ctx, func(ctx context.Context) (telemetry.Scope, experimentSelection, error) {
		selected, err := s.experimentCacheSelect(ctx, req, others)
		if refused := experimentCacheAuthorizationError(err); refused != nil {
			denied.CompareAndSwap(nil, refused)
			return telemetry.Scope{}, experimentSelection{}, errExperimentOutOfReach
		}
		keys, scope := selected.keys, selected.scope
		if others {
			keys, scope = selected.otherKeys, selected.others
		}
		if err != nil || len(selected.keys) == 0 || scope != want {
			changed.Store(true)
			return telemetry.Scope{}, experimentSelection{}, errExperimentCacheScopeChanged
		}
		return selected.store, experimentSelection{keys: keys}, nil
	}, req.key.from, req.key.to, host)
	if refused := denied.Load(); refused != nil {
		return experimentReading{}, refused
	}
	if changed.Load() {
		return experimentReading{}, errExperimentCacheScopeChanged
	}
	return read, err
}

type experimentCacheWork struct {
	key   experimentCacheKey
	scope experimentCacheScope
}

type experimentCacheGeneration struct {
	id     uint64
	cutoff time.Time
	reads  map[*experimentCacheWork]experimentReading
}

type experimentCacheCopy struct {
	epoch       uint64
	observation uint64
}

type experimentResultCache struct {
	provider core.ExperimentAccessProvider

	mu           sync.Mutex
	epoch        <-chan struct{}
	fence        uint64
	current      core.ExperimentAccessSignal
	copies       map[string]experimentCacheCopy
	observations uint64
	stopped      bool
	refreshing   bool
	recent       []*experimentCacheWork
	sequence     uint64
	published    *experimentCacheGeneration
}

func (s *server) startExperimentResultCache() {
	settings := s.Deps.Experiments
	if s.Deps.Store == nil || s.Telemetry == nil || !settings.ResultCachePublicOnly && settings.ResultCacheAccess == nil {
		return
	}
	cache := &experimentResultCache{provider: settings.ResultCacheAccess, epoch: s.SocketAccess.Epoch()}
	s.experimentResults = cache
	s.ExperimentActivityHandler = s.getProjectExperimentActivity
	s.Detached.Go(func() {
		for {
			if s.Clock().Sleep(s.Lifetime, experimentCacheRefreshEvery) != nil {
				return
			}
			s.refreshExperimentResults(s.Lifetime)
			cache.mu.Lock()
			stopped := cache.stopped
			cache.mu.Unlock()
			if stopped {
				return
			}
		}
	})
}

func (c *experimentResultCache) discard() {
	c.fence++
	c.published = nil
	c.recent = nil
}

func (s *server) experimentCacheFenceLocked() uint64 {
	cache := s.experimentResults
	if epoch := s.SocketAccess.Epoch(); cache.epoch != epoch {
		cache.epoch = epoch
		cache.discard()
	}
	if s.Lifetime.Err() != nil && !cache.stopped {
		cache.stopped = true
		cache.discard()
	}
	return cache.fence
}

func (s *server) experimentCacheProofStart(ctx context.Context, fence uint64) (uint64, bool) {
	cache := s.experimentResults
	cache.mu.Lock()
	defer cache.mu.Unlock()
	return cache.observations, s.experimentCacheFenceLocked() == fence && !cache.stopped && ctx.Err() == nil
}

func usableExperimentSignal(signal core.ExperimentAccessSignal) bool {
	return signal.Complete && signal.Copy != "" && signal.Epoch != 0 && signal.DependencyRevision != ""
}

func (c *experimentResultCache) proofSuperseded(signal core.ExperimentAccessSignal, observation uint64) bool {
	highest := c.copies[signal.Copy]
	return highest.observation > observation && signal.Epoch < highest.epoch
}

func (c *experimentResultCache) observe(signal core.ExperimentAccessSignal) bool {
	if len(signal.Copy) > experimentCacheCopyIDLimit {
		return false
	}
	highest, known := c.copies[signal.Copy]
	if known {
		switch {
		case highest.epoch == 0:
			return false
		case signal.Epoch < highest.epoch:
			c.copies[signal.Copy] = experimentCacheCopy{}
			return false
		case signal.Epoch == highest.epoch:
			return true
		}
	} else if len(c.copies) == experimentCacheCopyLimit {
		return false
	}
	if c.copies == nil {
		c.copies = make(map[string]experimentCacheCopy)
	}
	c.observations++
	c.copies[signal.Copy] = experimentCacheCopy{epoch: signal.Epoch, observation: c.observations}
	return true
}

func (c *experimentResultCache) holdsProof(signal core.ExperimentAccessSignal) bool {
	return c.provider == nil || c.current == signal && c.copies[signal.Copy].epoch == signal.Epoch
}

func (s *server) experimentCacheAccess(ctx context.Context, scope telemetry.Scope, fence uint64) (core.ExperimentAccessSignal, bool) {
	cache := s.experimentResults
	askCtx, cancel := context.WithTimeout(ctx, experimentCacheAccessLimit)
	defer cancel()
	var signal core.ExperimentAccessSignal
	var observation uint64
	var allowed, preparing bool
	if cache.provider == nil {
		privacy, err := access.ReadPrivacy(askCtx, s.Deps.Store.Pool, nil)
		preparing = err == nil && len(privacy) > 0
		allowed = err == nil && !preparing
	} else {
		var ok bool
		observation, ok = s.experimentCacheProofStart(askCtx, fence)
		if !ok {
			return signal, false
		}
		var err error
		signal, err = cache.provider.Current(askCtx, scope)
		allowed = err == nil && usableExperimentSignal(signal)
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if preparing && !cache.stopped {
		cache.stopped = true
		cache.discard()
	}
	if cache.stopped || s.experimentCacheFenceLocked() != fence || ctx.Err() != nil {
		return signal, false
	}
	allowed = allowed && askCtx.Err() == nil
	if allowed && cache.provider != nil {
		if cache.proofSuperseded(signal, observation) {
			return signal, false
		}
		allowed = cache.observe(signal)
	}
	if !allowed || usableExperimentSignal(cache.current) && cache.current != signal {
		if allowed {
			cache.current = signal
		}
		cache.discard()
		return signal, false
	}
	cache.current = signal
	return signal, true
}

func (c *experimentResultCache) forget(work *experimentCacheWork) {
	if index := slices.Index(c.recent, work); index >= 0 {
		c.recent = slices.Delete(c.recent, index, index+1)
	}
	if c.published != nil {
		delete(c.published.reads, work)
	}
}

func (c *experimentResultCache) forgetOtherRosters(project, label string, roster experimentCacheScope) {
	for _, work := range slices.Backward(c.recent) {
		if work.key.project == project && work.key.label == label &&
			(work.scope.keys != roster.keys || work.scope.issueVersions != roster.issueVersions) {
			c.forget(work)
		}
	}
}

func (c *experimentResultCache) remember(key experimentCacheKey, scope experimentCacheScope) *experimentCacheWork {
	c.forgetOtherRosters(key.project, key.label, scope)
	for i, work := range c.recent {
		if work.key != key {
			continue
		}
		if work.scope == scope {
			copy(c.recent[1:i+1], c.recent[:i])
			c.recent[0] = work
			return work
		}
		c.forget(work)
		break
	}
	a := scope.authority
	if len(scope.keys)+len(scope.issueVersions)+len(a.visibility)+len(a.person)+len(a.groups)+len(a.projects)+
		len(key.reader.authority) > experimentCacheScopeLimit {
		return nil
	}
	if len(c.recent) == experimentCacheWorkLimit {
		c.forget(c.recent[len(c.recent)-1])
	}
	work := &experimentCacheWork{key: key, scope: scope}
	c.recent = slices.Insert(c.recent, 0, work)
	return work
}

func (s *server) experimentCacheFill(ctx context.Context, req experimentCacheRequest, selected experimentCacheSelection,
	signal core.ExperimentAccessSignal, fence uint64,
) (experimentReading, error, bool) {
	cache := s.experimentResults
	if cache.provider == nil {
		read, err := s.experimentCacheWindow(ctx, req, selected.scope, "", false)
		return read, err, true
	}
	var read experimentReading
	var readErr error
	proved := s.readExperimentWithinProof(ctx, selected.store, signal, fence, func(fillCtx context.Context) error {
		read, readErr = s.experimentCacheWindow(fillCtx, req, selected.scope, "", false)
		return readErr
	})
	return read, readErr, proved
}

func (s *server) readExperimentWithinProof(ctx context.Context, scope telemetry.Scope,
	signal core.ExperimentAccessSignal, fence uint64, read func(context.Context) error,
) bool {
	cache := s.experimentResults
	observation, ok := s.experimentCacheProofStart(ctx, fence)
	if !ok {
		return false
	}
	ran := false
	proof, err := cache.provider.Fill(ctx, scope, func(fillCtx context.Context) error {
		ran = true
		return read(fillCtx)
	})
	if err != nil || !usableExperimentSignal(proof) {
		return false
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if s.experimentCacheFenceLocked() != fence || cache.stopped || ctx.Err() != nil {
		return false
	}
	if cache.proofSuperseded(proof, observation) {
		return false
	}
	observed := cache.observe(proof)
	if !cache.holdsProof(cache.current) {
		cache.discard()
	}
	return observed && ran && proof == signal
}

func (s *server) refreshExperimentResults(ctx context.Context) bool {
	cache := s.experimentResults
	if cache == nil || ctx.Err() != nil {
		return false
	}
	cache.mu.Lock()
	fence := s.experimentCacheFenceLocked()
	if cache.stopped || cache.refreshing || len(cache.recent) == 0 {
		cache.mu.Unlock()
		return false
	}
	cache.refreshing = true
	work := slices.Clone(cache.recent)
	cache.mu.Unlock()
	defer func() {
		cache.mu.Lock()
		cache.refreshing = false
		cache.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(poolguard.ForConcurrentWorker(ctx), experimentCacheRefreshLimit)
	defer cancel()
	stop := context.AfterFunc(s.Lifetime, cancel)
	defer stop()
	type filledWindow struct {
		read   experimentReading
		scope  telemetry.Scope
		signal core.ExperimentAccessSignal
	}
	filled := make(map[*experimentCacheWork]filledWindow, len(work))
	budget := experimentCacheReadBudget
	for _, item := range work {
		req := experimentCacheRequest{key: item.key}
		selected, err := s.experimentCacheSelect(ctx, req, false)
		if err != nil || selected.scope != item.scope {
			cache.mu.Lock()
			cache.forget(item)
			cache.mu.Unlock()
			continue
		}
		signal, ok := s.experimentCacheAccess(ctx, selected.store, fence)
		if !ok {
			return false
		}
		read, err, proved := s.experimentCacheFill(ctx, req, selected, signal, fence)
		if !proved {
			s.invalidateExperimentCache(fence)
			return false
		}
		if err != nil || read.failure != nil || read.incompleteReason() != nil || len(read.ties) == 0 ||
			len(read.measurementErrors) != 0 || read.pageError != (experimentMeasurementError{}) {
			continue
		}
		if size := experimentCacheReadingSize(read); size <= budget {
			budget -= size
			filled[item] = filledWindow{read: read, scope: selected.store, signal: signal}
		}
	}
	if cache.provider != nil {
		for _, window := range filled {
			if signal, ok := s.experimentCacheAccess(ctx, window.scope, fence); !ok || signal != window.signal {
				return false
			}
		}
	}
	reads := make(map[*experimentCacheWork]experimentReading, len(filled))
	for item, window := range filled {
		selected, err := s.experimentCacheSelect(ctx, experimentCacheRequest{key: item.key}, false)
		if err != nil || selected.scope != item.scope {
			cache.mu.Lock()
			cache.forget(item)
			cache.mu.Unlock()
			continue
		}
		reads[item] = window.read
	}
	for item := range reads {
		window := filled[item]
		if signal, ok := s.experimentCacheAccess(ctx, window.scope, fence); !ok || signal != window.signal {
			return false
		}
		if cache.provider == nil {
			break
		}
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if s.experimentCacheFenceLocked() != fence || cache.stopped || ctx.Err() != nil {
		return false
	}
	for item := range reads {
		if !slices.Contains(cache.recent, item) || !cache.holdsProof(filled[item].signal) {
			delete(reads, item)
		}
	}
	cache.published = nil
	if len(reads) == 0 {
		return false
	}
	cache.sequence++
	cache.published = &experimentCacheGeneration{id: cache.sequence, cutoff: s.Clock().Now().UTC(), reads: reads}
	return true
}

func (s *server) invalidateExperimentCache(fence uint64) {
	cache := s.experimentResults
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if s.experimentCacheFenceLocked() == fence {
		cache.discard()
	}
}

func experimentCacheReadingSize(read experimentReading) int {
	size := 256*cap(read.ties) + 384*cap(read.sums) + 256*cap(read.exactHours) +
		32*cap(read.pageStarts) + 128*(len(read.calledBefore)+len(read.measurementErrors))
	for _, tie := range read.ties {
		size += len(tie.IssueKey) + len(tie.Host) + len(tie.SessionID) + len(tie.WorkerRole) + len(tie.FoundBy) +
			len(tie.ScopeBinding) + 16*cap(tie.Periods)
	}
	for _, sum := range read.sums {
		size += len(sum.Host) + len(sum.SessionID) + len(sum.IssueKey) + len(sum.ScopeBinding) +
			24*cap(sum.States) + 32*cap(sum.Tools) + 16*cap(sum.MeasurementBindings)
		if sum.PricedPUSD != nil {
			// The exact cost is a big.Int of its own: its header and its words.
			size += 32 + 8*len(sum.PricedPUSD.Bits())
		}
		for _, state := range sum.States {
			size += len(state.State)
		}
		for _, tool := range sum.Tools {
			size += len(tool.Class)
		}
		for _, binding := range sum.MeasurementBindings {
			size += len(binding)
		}
	}
	for _, hour := range read.exactHours {
		size += len(hour.IssueKey) + len(hour.Host) + len(hour.SessionID) + len(hour.ScopeBinding) + 16*cap(hour.MeasurementBindings)
		for _, binding := range hour.MeasurementBindings {
			size += len(binding)
		}
	}
	return size
}

type experimentItemWindow struct {
	read              experimentReading
	err               error
	authorizationErr  *apicode.Refused
	keys              []string
	status            string
	request           experimentCacheRequest
	scope             experimentCacheScope
	storeScope        telemetry.Scope
	work              *experimentCacheWork
	generation        *experimentCacheGeneration
	fence             uint64
	signal            core.ExperimentAccessSignal
	otherScope        *experimentCacheScope
	skipOthers        bool
	retiredGeneration bool
}

func withheldExperimentWindow(req experimentCacheRequest, keys []string) experimentItemWindow {
	return experimentItemWindow{request: req, keys: keys, status: experimentCacheWithheld,
		read: experimentReading{tieFailure: new(experimentCacheUnavailable)}}
}

func withheldExperimentWindowAfterSelection(req experimentCacheRequest, keys []string, err error) experimentItemWindow {
	window := withheldExperimentWindow(req, keys)
	window.authorizationErr = experimentCacheAuthorizationError(err)
	return window
}

func (s *server) experimentPrimaryWindow(r *http.Request, req experimentCacheRequest, keys []string, forceLive bool) experimentItemWindow {
	ctx := r.Context()
	key := req.key
	live := experimentItemWindow{request: req, keys: keys, status: experimentCacheLive}
	if s.Telemetry == nil {
		return live
	}
	ordinaryRead := func() (experimentReading, error) {
		return s.readExperimentWindow(ctx, r, key.project, func(ctx context.Context, viewer model.Viewer) (experimentSelection, error) {
			keys, err := s.experimentLabelKeys(ctx, viewer, key.project, key.label)
			return experimentSelection{keys: keys}, err
		}, key.from, key.to, "")
	}
	cache := s.experimentResults
	if cache == nil {
		live.read, live.err = ordinaryRead()
		return live
	}
	cache.mu.Lock()
	fence := s.experimentCacheFenceLocked()
	stopped := cache.stopped
	cache.mu.Unlock()
	if stopped {
		return withheldExperimentWindow(req, keys)
	}
	selected, err := s.experimentCacheSelect(ctx, req, false)
	if err != nil || len(selected.keys) == 0 {
		return withheldExperimentWindowAfterSelection(req, selected.keys, err)
	}
	signal, ok := s.experimentCacheAccess(ctx, selected.store, fence)
	if !ok {
		return withheldExperimentWindow(req, selected.keys)
	}
	if cache.provider != nil {
		after, err := s.experimentCacheSelect(ctx, req, false)
		if err != nil || after.scope != selected.scope {
			return withheldExperimentWindowAfterSelection(req, after.keys, err)
		}
	}
	live.keys, live.scope, live.fence, live.signal = selected.keys, selected.scope, fence, signal
	live.storeScope = selected.store
	cache.mu.Lock()
	if s.experimentCacheFenceLocked() != fence || cache.stopped || !cache.holdsProof(signal) {
		cache.mu.Unlock()
		return withheldExperimentWindow(req, selected.keys)
	}
	if req.reusable {
		live.work = cache.remember(key, selected.scope)
	}
	if !forceLive && live.work != nil && cache.published != nil {
		if read, hit := cache.published.reads[live.work]; hit {
			live.status, live.generation, live.read = experimentCacheHit, cache.published, read
		}
	}
	cache.mu.Unlock()
	if live.generation != nil {
		return live
	}
	var proved bool
	live.read, live.err, proved = s.experimentCacheFill(ctx, req, selected, signal, fence)
	if !proved {
		s.invalidateExperimentCache(fence)
	}
	if !proved || errors.Is(live.err, errExperimentCacheScopeChanged) || experimentCacheAuthorizationError(live.err) != nil {
		return withheldExperimentWindowAfterSelection(req, selected.keys, live.err)
	}
	return live
}

func (s *server) checkExperimentWindow(r *http.Request, window experimentItemWindow) (status string, keys []string, othersCurrent bool, err error) {
	if window.authorizationErr != nil {
		return "", nil, false, window.authorizationErr
	}
	cache := s.experimentResults
	if cache == nil {
		return window.status, window.keys, true, nil
	}
	ctx := r.Context()
	cache.mu.Lock()
	fence := s.experimentCacheFenceLocked()
	cache.mu.Unlock()
	allowed := window.status != experimentCacheWithheld
	if allowed && cache.provider != nil {
		signal, ok := s.experimentCacheAccess(ctx, window.storeScope, fence)
		allowed = ok && signal == window.signal
	}
	if err := s.checkExperimentCaller(r, window.request); err != nil {
		return "", nil, false, err
	}
	selected, err := s.experimentCacheSelect(ctx, window.request, window.otherScope != nil)
	if err != nil {
		return "", nil, false, err
	}
	allowed = allowed && len(selected.keys) != 0
	if allowed {
		signal, ok := s.experimentCacheAccess(ctx, window.storeScope, fence)
		allowed = ok && signal == window.signal
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if !selected.tokenExpiresBy.IsZero() && !s.Clock().Now().Before(selected.tokenExpiresBy) {
		return "", nil, false, experimentCacheTokenExpired(selected.tokenExpiresAt)
	}
	if s.experimentCacheFenceLocked() != fence || cache.stopped || ctx.Err() != nil {
		return experimentCacheWithheld, selected.keys, false, nil
	}
	cache.forgetOtherRosters(window.request.key.project, window.request.key.label, selected.scope)
	if !allowed || !cache.holdsProof(window.signal) {
		return experimentCacheWithheld, selected.keys, false, nil
	}
	sameScope := selected.scope == window.scope && window.fence == fence
	if window.generation != nil {
		_, resident := window.generation.reads[window.work]
		if !sameScope {
			cache.forget(window.work)
		}
		if !sameScope || !window.retiredGeneration && (!resident || cache.published != window.generation) {
			return experimentCacheLive, selected.keys, false, nil
		}
	} else if !sameScope {
		cache.forget(window.work)
		return experimentCacheWithheld, selected.keys, false, nil
	}
	return window.status, selected.keys, window.otherScope == nil || selected.others == *window.otherScope, nil
}

func (s *server) checkExperimentCaller(r *http.Request, req experimentCacheRequest) error {
	if req.token.id != "" {
		return nil
	}
	caller, human, admitted := core.AdmittedCallerOf(r)
	if !admitted {
		return core.ErrNoAdmittedCaller
	}
	kind, _ := s.CredentialOf(r)
	switch {
	case human && caller.Act == nil:
		login, err := s.SignInLogin(r)
		if err != nil {
			return err
		}
		if model.CanonicalLogin(login) != model.CanonicalLogin(caller.ID) {
			return core.Errorf(apicode.Unauthorized, "the request's sign-in has changed")
		}
	case kind == core.CredentialBrokerToken:
		return (&apiissues.Server{Server: s.Server}).RecheckBrokerWriter(r, s.Deps.Store.Pool, caller)
	case kind == core.CredentialServiceToken:
		current, _, err := s.OptionalActor(r.WithContext(context.WithValue(r.Context(), core.ResolvedCallerKey{}, struct{}{})))
		if err != nil {
			return err
		}
		if !access.ResolvesAlike(current, caller) {
			return core.Errorf(apicode.Unauthorized, "the request's service credential has changed")
		}
	}
	return nil
}

func (window experimentItemWindow) writeCacheHeaders(w http.ResponseWriter) {
	w.Header().Set("Dispatch-Experiment-Cache", window.status)
	w.Header().Set("Cache-Control", "no-store")
	if generation := window.generation; generation != nil {
		w.Header().Set("Dispatch-Experiment-Generation", strconv.FormatUint(generation.id, 10))
		w.Header().Set("Dispatch-Experiment-Cutoff", generation.cutoff.Format(time.RFC3339Nano))
	}
}

func (window experimentItemWindow) telemetryStatus(reader *telemetry.Reader, err error) core.TelemetryStatus {
	if window.status == experimentCacheWithheld {
		return core.TelemetryStatus{State: core.TelemetryFailed, Note: new(experimentCacheUnavailable)}
	}
	return core.TelemetryStatusOf(reader, cmp.Or(window.err, err))
}
