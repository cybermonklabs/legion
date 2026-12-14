// legion_observations.go serves GET /api/v1/projects/{key}/legion/observations and GET
// /api/v2/projects/{key}/legion/observations, one both-version Legion row (OfINFRA979):
// the recorded changes of one project's Legion fields within one or two time
// windows, paged by SQL. The common /api/v2 decoder reads neither mount, so the handler validates
// its own query.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// legionObservationsQuery is the query the row declares for the OpenAPI documents; the handler
// reads the same keys itself (readLegionObservationsQuery). It does not embed pageQuery, whose
// bounds belong to a row the decoder reads.
type legionObservationsQuery struct {
	From        time.Time  `query:"from" required:"true"`
	To          time.Time  `query:"to" required:"true"`
	CompareFrom *time.Time `query:"compare_from"`
	CompareTo   *time.Time `query:"compare_to"`
	Issue       *string    `query:"issue"`
	Field       *string    `query:"field"`
	Limit       int        `query:"limit" min:"1" max:"1000" default:"1000"`
	Offset      int        `query:"offset" min:"0" default:"0"`
}

// legionObservationItem is one recorded change: its issue key (empty for the project's own
// fields), its field, the JSON value the daemon reported (null for a field that left), and when
// Dispatch recorded it. The internal id that breaks ties between equal times is not part of it.
type legionObservationItem struct {
	Issue      string          `json:"issue"`
	Field      string          `json:"field"`
	Value      json.RawMessage `json:"value"`
	ObservedAt time.Time       `json:"observed_at"`
}

const legionObservationsMaxLimit = 1000

// legionObservationsFrom selects the union of two half-open windows with one disjunction, so a
// row in both is read once. A second window left out binds NULL, which makes its arm false.
// Both arms are bounded by the project and the time of the existing (project, observed_at)
// index. There is no issue join: a key Dispatch does not hold is still recorded history.
const legionObservationsFrom = `
  from legion_observations
 where project = $1
   and ((observed_at >= $2 and observed_at < $3)
        or (observed_at >= $6 and observed_at < $7))
   and ($4::text is null or issue_key = $4)
   and ($5::text is null or field = $5)`

// LegionObservationsCountQuery counts every row the page query selects before its paging.
// The handler and the real-process scenario's plan evidence share both texts.
const LegionObservationsCountQuery = `select count(*)` + legionObservationsFrom

// LegionObservationsPageQuery reads one page in time order, equal times in insertion order.
const LegionObservationsPageQuery = `select issue_key, field, value, observed_at` + legionObservationsFrom + `
 order by observed_at, id
 limit $8 offset $9`

// legionObservationHistory selects the indexed windows and one keyed predecessor per issue,
// field and window. The predecessor reads legion_observations_point backwards; it never scans the
// project's earlier history. Its bound is a row comparison over that index's columns, which with
// the equalities means observed_at < start_at. With a plain observed_at bound the planner may
// walk legion_observations_project_observed_at backwards instead, through every field of the
// project; only legion_observations_point can take the row comparison as an index condition.
const legionObservationHistory = `
with window_rows as materialized (
	select id, issue_key, field, value, observed_at` + legionObservationsFrom + `
), window_firsts as (
	select distinct issue_key, field, bounds.start_at
	from window_rows
	cross join (values ($2::timestamptz, $3::timestamptz),
	                   ($6::timestamptz, $7::timestamptz)) bounds(start_at, end_at)
	where observed_at >= bounds.start_at and observed_at < bounds.end_at
), predecessors as (
	select distinct previous.*
	from window_firsts first_seen
	cross join lateral (
		select id, issue_key, field, value, observed_at
		from legion_observations
		where project = $1 and issue_key = first_seen.issue_key and field = first_seen.field
		  and (issue_key, field, observed_at) < (first_seen.issue_key, first_seen.field, first_seen.start_at)
		order by observed_at desc
		limit 1
	) previous
), history as (
	select window_rows.*, true as in_window from window_rows
	union all
	select predecessors.*, false as in_window from predecessors
	where not exists (select 1 from window_rows where window_rows.id = predecessors.id)
)`

// LegionObservationsMetadataQuery returns only distinct keys, including the predecessors'
// references. Its paths and reference kinds come from legionObservationKinds.
const LegionObservationsMetadataQuery = legionObservationHistory + `
select distinct kind, key from (
	select 'issue' as kind, issue_key as key from history
	union all
	select paths.kind, named.value #>> '{}' as key
	from history
	join unnest($8::text[], $9::text[], $10::text[]) paths(field, path, kind) on paths.field = history.field
	cross join lateral jsonb_path_query(history.value, paths.path::jsonpath, '{}'::jsonb, true) named(value)
	where jsonb_typeof(named.value) = 'string'
) keys
where key <> ''
order by kind, key`

// LegionObservationsStreamQuery supplies raw predecessors before the final window selection.
// LAG therefore sees a predecessor before either window, not just the previous selected row.
const LegionObservationsStreamQuery = legionObservationHistory + `
select issue_key, field, value, observed_at, previous
from (
	select history.*, lag(value) over (partition by issue_key, field order by observed_at, id) as previous
	from history
) compared
where in_window
order by observed_at, id`

// legionObservationKinds is the shared writer-field inventory, allowed-member schema and
// reference declaration. Metadata and Go projection read these same reference paths.
type legionObservationKind struct {
	field       string
	prefix      bool
	shape       string
	members     []legionObservationMember
	projectMaps [][]string
}

type legionObservationMember struct {
	path      []string
	shape     string
	reference string
	drop      bool
	omit      []string
}

var legionObservationKinds = []legionObservationKind{
	{field: legion.FieldPhase, shape: "string"},
	{field: legion.FieldSlot, shape: "number"},
	{field: legion.FieldStepRole, shape: "string"},
	{field: legion.ClaimFieldPrefix, prefix: true, shape: "string"},
	{field: legion.FieldTree, shape: "string", members: []legionObservationMember{
		{reference: "issue"},
	}},
	{field: legion.FieldAdmission, shape: "object", members: []legionObservationMember{
		{path: []string{"cap"}, shape: "number"},
		{path: []string{"p0Holders"}, shape: "number"},
		{path: []string{"active", "*"}, shape: "string", reference: "issue", drop: true},
		{path: []string{"waiting", "*"}, shape: "string", reference: "issue", drop: true},
		{path: []string{"trees", "*"}, shape: "string", reference: "issue", drop: true},
		{path: []string{"rank", "setting"}, shape: "string"},
		{path: []string{"rank", "order", "*"}, shape: "string", reference: "issue", drop: true},
		{path: []string{"rank", "readAt"}, shape: "string"},
		{path: []string{"rank", "unread", "reason"}, shape: "string"},
		{path: []string{"rank", "unread", "since"}, shape: "string"},
		{path: []string{"blocked", "*", "issue"}, shape: "string", reference: "issue", drop: true},
		{path: []string{"blocked", "*", "blockedBy", "*"}, shape: "string", reference: "issue", drop: true},
	}},
	{field: legion.FieldWaitingOn, shape: "object", members: []legionObservationMember{
		{path: []string{"kind"}, shape: "string"},
		{path: []string{"ask"}, shape: "string", reference: "ask", drop: true, omit: []string{"ask"}},
		{path: []string{"artifactId"}, shape: "string", reference: "artifact", drop: true, omit: []string{"artifactId", "gateVersion"}},
		{path: []string{"gateVersion"}, shape: "number"},
		{path: []string{"since"}, shape: "string"},
		{path: []string{"answeredAt"}, shape: "string"},
		{path: []string{"answeredBy"}, shape: "string"},
	}},
	{field: legion.FieldSettings, shape: "object", members: legionSettingsMembers(), projectMaps: [][]string{{"projects"}}},
}

// legionSettingsMembers follows the daemon's typed api.Settings. "*" is an array entry and "#"
// a value of a declared name-keyed map; only projects is a Dispatch-project-keyed map.
// Deployment model names are not Dispatch references, even when they look like issue keys.
func legionSettingsMembers() []legionObservationMember {
	var members []legionObservationMember
	add := func(shape, paths string) {
		for _, path := range strings.Fields(paths) {
			members = append(members, legionObservationMember{path: strings.Split(path, "."), shape: shape})
		}
	}
	add("string", `project bind advertise_host state_dir daemon_url omp_invocation instructions plan_guidance
		private_name_rules_file envoy_url dispatch_url controller
		omp_launch_prefix.* provider_keys.* nats_urls.*
		runtime.name runtime.tmux.pane_env.* runtime.tmux.pi_config_files.* runtime.tmux.take_over
		runtime.kubernetes.namespace runtime.kubernetes.image runtime.kubernetes.storage_class
		runtime.kubernetes.issue_volume runtime.kubernetes.session_store runtime.kubernetes.setup.*
		runtime.kubernetes.test_postgres_disk runtime.kubernetes.scheduling.node_selector.#
		runtime.kubernetes.scheduling.tolerations.*.key runtime.kubernetes.scheduling.tolerations.*.operator
		runtime.kubernetes.scheduling.tolerations.*.value runtime.kubernetes.scheduling.tolerations.*.effect
		runtime.kubernetes.scheduling.priority_class runtime.kubernetes.agent_secrets.url
		runtime.kubernetes.agent_secrets.audience runtime.kubernetes.agent_secrets.exchange_audience
		runtime.kubernetes.plugins.pi_legion runtime.kubernetes.plugins.pi_envoy
		runtime.kubernetes.repository_cache.volume runtime.kubernetes.sandbox.type
		runtime.kubernetes.sandbox.microvm.compute_class runtime.kubernetes.sandbox.microvm.runtime_class
		runtime.kubernetes.sandbox.microvm.storage_class runtime.kubernetes.sandbox.microvm.metadata.workload_pool
		runtime.kubernetes.sandbox.microvm.metadata.identity_provider
		projects.#.slack_channels.* projects.#.memory.mode projects.#.memory.config_files.*
		projects.#.memory.instructions projects.#.production_check projects.#.default_steps.*
		projects.#.experiments.*.name projects.#.experiments.*.mode projects.#.experiments.*.unit
		projects.#.experiments.*.roles.* projects.#.experiments.*.on_variant
		projects.#.experiments.*.variants.*.name projects.#.experiments.*.variants.*.config_files.*
		projects.#.experiments.*.variants.*.instructions projects.#.experiments.*.variants.*.plan
		projects.#.deploys.*.repo projects.#.deploys.*.workflow projects.#.deploys.*.step
		gates.design.* github_apps.implement.app_id github_apps.implement.installations.#
		github_apps.review.app_id github_apps.review.installations.# capabilities.decided.#
		worker_backends.# role_config_files.#.* role_prompt_files.# models.*
		repository_renames.*.from repository_renames.*.to
		hooks.*.name hooks.*.on hooks.*.moves.* hooks.*.roles.* hooks.*.prompt_file
		roles.*.name roles.*.type roles.*.model roles.*.github_app roles.*.prompt_file role_types.*`)
	add("number", `port admission_cap admission_p0_bound worker_stream_port
		worker_boot_timeout_seconds worker_rpc_timeout_seconds worker_stop_timeout_seconds
		tree_stop_timeout_seconds slow_command_timeout_seconds probe_interval_seconds controller_wake_interval_seconds
		worker_boot_registration_deadline_intervals launch_failure_limit prompt_failure_limit prompt_retire_limit
		worker_wakes_per_minute worker_wake_burst linger_hours production_check_hours pod_update_grace_minutes
		stalled_tree_notice_hours worker_silence_minutes worker_background_hours pod_update_max_open_rounds
		pod_update_rounds_per_minute review_round_cap controller_turn_bound_minutes controller_session_max_age_hours
		max_fix_attempts runtime.kubernetes.agent_secrets.token_expiry_seconds
		runtime.kubernetes.repository_cache.refresh_minutes runtime.kubernetes.repository_cache.retain_hours
		runtime.kubernetes.idle_release.idle_minutes runtime.kubernetes.idle_release.backstop_minutes
		runtime.kubernetes.volume_trim.high_percent runtime.kubernetes.volume_trim.low_percent
		runtime.kubernetes.volume_trim.min_age_minutes runtime.kubernetes.volume_trim.interval_seconds
		runtime.kubernetes.sandbox.microvm.default_memory projects.#.experiments.*.variants.*.weight
		worker_stall_backstop_hours.# hooks.*.every`)
	add("boolean", `dispatch_token_broker runtime.kubernetes.test_postgres
		runtime.kubernetes.volume_trim.enabled runtime.kubernetes.sandbox.microvm.keep_volume`)
	for _, pod := range []string{"issue", "controller"} {
		prefix := "runtime.kubernetes.resources." + pod + "."
		for _, field := range []string{"cpu", "cpu_request", "memory", "memory_request", "ephemeral_storage", "ephemeral_storage_request"} {
			add("string", prefix+field)
		}
	}
	for _, field := range []string{"cpu", "cpu_request", "memory", "memory_request", "ephemeral_storage", "ephemeral_storage_request"} {
		add("string", "runtime.kubernetes.repository_cache.resources."+field)
	}
	for _, pod := range []string{"issue_pods", "controller_pod"} {
		prefix := "runtime.kubernetes.memory_guard." + pod + "."
		add("boolean", prefix+"enabled")
		for _, field := range []string{"act_percent", "floor_percent", "wait_seconds", "interval_milliseconds"} {
			add("number", prefix+field)
		}
	}
	members = append(members, legionObservationMember{
		path: []string{"runtime", "kubernetes", "sandbox", "canary_issues", "*"}, shape: "string", reference: "issue", drop: true,
	})
	return members
}

func legionObservationKindOf(field string) *legionObservationKind {
	for index := range legionObservationKinds {
		kind := &legionObservationKinds[index]
		if field == kind.field || kind.prefix && strings.HasPrefix(field, kind.field) {
			return kind
		}
	}
	return nil
}

// legionObservationReferenceColumns binds the same paths the Go filter visits as strict SQL
// JSON paths. Silent path evaluation leaves an absent optional field absent, without lax array
// wrapping that would read keys the Go traversal does not read.
func legionObservationReferenceColumns() (fields, paths, kinds []string) {
	for _, kind := range legionObservationKinds {
		for _, reference := range kind.members {
			if reference.reference == "" {
				continue
			}
			path := "strict $"
			for _, step := range reference.path {
				if step == "*" {
					path += "[*]"
				} else if step == "#" {
					path += ".*"
				} else {
					path += "." + strconv.Quote(step)
				}
			}
			fields = append(fields, kind.field)
			paths = append(paths, path)
			kinds = append(kinds, reference.reference)
		}
	}
	return fields, paths, kinds
}

var legionObservationReferenceFields, legionObservationReferencePaths, legionObservationReferenceKinds = legionObservationReferenceColumns()

// legionObservationValue uses exact JSON numbers when rebuilding declared object members.
func legionObservationValue(value json.RawMessage) (any, error) {
	if len(value) == 0 {
		return nil, nil
	}
	var decoded any
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.UseNumber()
	err := decoder.Decode(&decoded)
	return decoded, err
}

// legionObservationKeys reads the same typed reference paths the metadata statement extracts.
func legionObservationKeys(item legionObservationItem) (legionReferenceKeys, error) {
	keys := legionReferenceKeys{issues: []string{item.Issue}}
	kind := legionObservationKindOf(item.Field)
	if kind == nil {
		return keys, nil
	}
	value, err := legionObservationValue(item.Value)
	if err != nil {
		return keys, err
	}
	for _, reference := range kind.members {
		switch reference.reference {
		case "issue":
			keys.issues = legionObservationKeysAt(keys.issues, value, reference.path)
		case "ask":
			keys.asks = legionObservationKeysAt(keys.asks, value, reference.path)
		case "artifact":
			keys.artifacts = legionObservationKeysAt(keys.artifacts, value, reference.path)
		}
	}
	return keys, nil
}

func legionObservationKeysAt(keys []string, value any, path []string) []string {
	if len(path) == 0 {
		if key, ok := value.(string); ok {
			keys = append(keys, key)
		}
		return keys
	}
	if path[0] == "*" {
		if entries, ok := value.([]any); ok {
			for _, entry := range entries {
				keys = legionObservationKeysAt(keys, entry, path[1:])
			}
		}
	} else if path[0] == "#" {
		if entries, ok := value.(map[string]any); ok {
			for _, entry := range entries {
				keys = legionObservationKeysAt(keys, entry, path[1:])
			}
		}
	} else if object, ok := value.(map[string]any); ok {
		keys = legionObservationKeysAt(keys, object[path[0]], path[1:])
	}
	return keys
}

// projectLegionObservationValue rebuilds known kinds from allowed members and filters references.
// Nil means an unknown kind or unsupported shape, not a JSON null that ends a known field.
func projectLegionObservationValue(population legionPopulation, field string, raw json.RawMessage) (json.RawMessage, error) {
	kind := legionObservationKindOf(field)
	if kind == nil {
		return nil, nil
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return json.RawMessage("null"), nil
	}
	// Values come from jsonb, so a scalar's first byte determines its shape. Keep those
	// canonical bytes instead of decoding and allocating twice for every streamed phase row.
	if len(kind.members) == 0 && (kind.shape == "string" || kind.shape == "number") {
		if kind.shape == "string" && raw[0] == '"' ||
			kind.shape == "number" && (raw[0] == '-' || raw[0] >= '0' && raw[0] <= '9') {
			return raw, nil
		}
		return nil, nil
	}
	value, err := legionObservationValue(raw)
	if err != nil {
		return nil, err
	}
	if !legionObservationShape(value, kind.shape) {
		return nil, nil
	}
	if kind.shape == "object" {
		var allowed any = map[string]any{}
		for _, member := range kind.members {
			if projected, present := legionObservationMemberOf(allowed, value, member.path, member.shape); present {
				allowed = projected
			}
		}
		value = allowed
	}
	value = projectLegionObservationReferences(population, kind, value)
	for _, path := range kind.projectMaps {
		projectLegionSettingsProjects(population, value, path)
	}
	if field == legion.FieldAdmission {
		if admission, ok := value.(map[string]any); ok {
			admission["p0Holders"] = nil
		}
	}
	return json.Marshal(value)
}

// projectLegionObservationReferences is the shared reference filter for declared historical
// values and for current waits that their existing decoder has successfully read.
func projectLegionObservationReferences(population legionPopulation, kind *legionObservationKind, value any) any {
	for _, reference := range kind.members {
		if reference.reference != "" {
			value, _ = projectLegionObservationReference(population, value, reference.path, reference)
		}
	}
	return value
}

func projectLegionSettingsProjects(population legionPopulation, value any, path []string) {
	object, ok := value.(map[string]any)
	if !ok {
		return
	}
	if len(path) == 0 {
		for project := range object {
			if !population.viewer.SeesProject(project) {
				delete(object, project)
			}
		}
		return
	}
	projectLegionSettingsProjects(population, object[path[0]], path[1:])
}

func legionObservationShape(value any, shape string) bool {
	if value == nil {
		return true
	}
	switch shape {
	case "string":
		_, ok := value.(string)
		return ok
	case "number":
		_, ok := value.(json.Number)
		return ok
	case "object":
		_, ok := value.(map[string]any)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	}
	return false
}

// legionObservationMemberOf copies only one declared path, merging it with members already kept.
func legionObservationMemberOf(destination, source any, path []string, shape string) (any, bool) {
	if len(path) == 0 {
		return source, legionObservationShape(source, shape)
	}
	if path[0] == "#" {
		entries, ok := source.(map[string]any)
		if !ok {
			return destination, false
		}
		kept, ok := destination.(map[string]any)
		if !ok {
			kept = make(map[string]any, len(entries))
		}
		for key, entry := range entries {
			if value, present := legionObservationMemberOf(kept[key], entry, path[1:], shape); present {
				kept[key] = value
			}
		}
		return kept, true
	}
	if path[0] == "*" {
		entries, ok := source.([]any)
		if !ok {
			return destination, false
		}
		kept, ok := destination.([]any)
		if !ok {
			kept = make([]any, len(entries))
		}
		for index, entry := range entries {
			if value, present := legionObservationMemberOf(kept[index], entry, path[1:], shape); present {
				kept[index] = value
			}
		}
		return kept, true
	}
	object, ok := source.(map[string]any)
	if !ok {
		return destination, false
	}
	entry, present := object[path[0]]
	if !present {
		return destination, false
	}
	kept, ok := destination.(map[string]any)
	if !ok {
		kept = map[string]any{}
	}
	value, present := legionObservationMemberOf(kept[path[0]], entry, path[1:], shape)
	if present {
		kept[path[0]] = value
	}
	return kept, present
}

func projectLegionObservationReference(population legionPopulation, value any, path []string, reference legionObservationMember) (any, bool) {
	if len(path) == 0 {
		if key, ok := value.(string); ok && population.hidesReference(reference.reference, key) {
			return nil, !reference.drop
		}
		return value, true
	}
	if path[0] == "#" {
		if entries, ok := value.(map[string]any); ok {
			for key, entry := range entries {
				projected, keep := projectLegionObservationReference(population, entry, path[1:], reference)
				if keep {
					entries[key] = projected
				} else {
					delete(entries, key)
				}
			}
		}
		return value, true
	}
	if path[0] == "*" {
		if entries, ok := value.([]any); ok {
			kept := entries[:0]
			for _, entry := range entries {
				projected, keep := projectLegionObservationReference(population, entry, path[1:], reference)
				if keep {
					kept = append(kept, projected)
				}
			}
			clear(entries[len(kept):])
			return kept, true
		}
	} else if object, ok := value.(map[string]any); ok {
		if entry, present := object[path[0]]; present {
			projected, keep := projectLegionObservationReference(population, entry, path[1:], reference)
			if !keep {
				if len(path) == 1 && len(reference.omit) > 0 {
					for _, member := range reference.omit {
						delete(object, member)
					}
					return object, true
				}
				return nil, false
			}
			object[path[0]] = projected
		}
	}
	return value, true
}

// streamVisibleLegionObservations holds only the requested page. SQL supplies each row's raw
// predecessor from its full issue/field history, even when it lies outside the selected windows.
func streamVisibleLegionObservations(rows pgx.Rows, population legionPopulation, query legionObservationsQuery) ([]legionObservationItem, int, error) {
	defer rows.Close()
	items := make([]legionObservationItem, 0, query.Limit)
	total := 0
	for rows.Next() {
		var item legionObservationItem
		var previous json.RawMessage
		if err := rows.Scan(&item.Issue, &item.Field, &item.Value, &item.ObservedAt, &previous); err != nil {
			return nil, 0, err
		}
		if population.hidesIssue(item.Issue) {
			continue
		}
		value, err := projectLegionObservationValue(population, item.Field, item.Value)
		if err != nil {
			return nil, 0, err
		}
		if value == nil {
			continue
		}
		before, err := projectLegionObservationValue(population, item.Field, previous)
		if err != nil {
			return nil, 0, err
		}
		if bytes.Equal(value, before) {
			continue
		}
		if total >= query.Offset && len(items) < query.Limit {
			item.Value, item.ObservedAt = value, item.ObservedAt.UTC()
			items = append(items, item)
		}
		total++
	}
	return items, total, rows.Err()
}

// readVisibleLegionObservations keeps metadata, sight and streaming in one request-store
// snapshot. A caller that supplies its transaction keeps ownership of that transaction.
func readVisibleLegionObservations(ctx context.Context, q queryer, arguments []any, query legionObservationsQuery) ([]legionObservationItem, int, error) {
	var opened pgx.Tx
	if pool, ok := q.(*store.Pool); ok {
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return nil, 0, err
		}
		opened, q = tx, tx
		defer opened.Rollback(ctx)
	}
	metadataArguments := append(arguments[:7:7], legionObservationReferenceFields, legionObservationReferencePaths, legionObservationReferenceKinds)
	rows, err := q.Query(ctx, LegionObservationsMetadataQuery, metadataArguments...)
	if err != nil {
		return nil, 0, err
	}
	keys := legionReferenceKeys{}
	for rows.Next() {
		var kind, key string
		if err := rows.Scan(&kind, &key); err != nil {
			rows.Close()
			return nil, 0, err
		}
		keys.add(kind, key)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, 0, err
	}
	population, err := readLegionPopulation(ctx, q, nil, keys)
	if err != nil {
		return nil, 0, err
	}
	rows, err = q.Query(ctx, LegionObservationsStreamQuery, arguments[:7]...)
	if err != nil {
		return nil, 0, err
	}
	items, total, err := streamVisibleLegionObservations(rows, population, query)
	if err != nil {
		return nil, 0, err
	}
	if opened != nil {
		if err := opened.Commit(ctx); err != nil {
			return nil, 0, err
		}
	}
	return items, total, nil
}

// readLegionObservations is the route's version-independent reader, including the unchanged
// count/page path for a viewer that sees every project and for explicit full-system reads.
func readLegionObservations(ctx context.Context, q queryer, project string, query legionObservationsQuery) ([]legionObservationItem, int, error) {
	arguments := []any{project, query.From, query.To, query.Issue, query.Field, query.CompareFrom, query.CompareTo, query.Limit, query.Offset}
	if viewer, ok := store.ViewerFrom(ctx); ok && !viewer.SeesEveryProject() {
		return readVisibleLegionObservations(ctx, q, arguments, query)
	}
	var total int
	if err := q.QueryRow(ctx, LegionObservationsCountQuery, arguments[:7]...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := q.Query(ctx, LegionObservationsPageQuery, arguments...)
	if err != nil {
		return nil, 0, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (legionObservationItem, error) {
		var item legionObservationItem
		err := row.Scan(&item.Issue, &item.Field, &item.Value, &item.ObservedAt)
		item.ObservedAt = item.ObservedAt.UTC()
		return item, err
	})
	return items, total, err
}

// listLegionObservations answers both mounts. Restricted readers stream one visible history
// before counting and paging; full readers keep the existing SQL count and bounded page read.
func (s *server) listLegionObservations(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	// Ahead of the project check, which reads the pool too: a server with no store is answered
	// DATABASE_UNAVAILABLE rather than a read of a pool it does not have.
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	project, ok := s.legionProject(w, r)
	if !ok {
		return
	}
	query, err := readLegionObservationsQuery(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items, total, err := readLegionObservations(r.Context(), pool, project, query)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(items, total, pageQuery{Limit: query.Limit, Offset: query.Offset}))
}

// readLegionObservationsQuery reads the query as the /api/v2 decoder reads it: a query string
// that does not parse is 400 INVALID_QUERY, a single-valued key given twice is refused under its
// own code. A key the row does not declare is ignored, as on the other both-version Legion
// rows. The windows are required; issue and field are exact when present, an empty value included.
func readLegionObservationsQuery(r *http.Request) (legionObservationsQuery, error) {
	query := legionObservationsQuery{Limit: legionObservationsMaxLimit}
	given, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return query, errorf(apicode.InvalidQuery, "the query is no query string this route can read: %v", err)
	}
	once := func(key string, code apicode.Code) (string, bool, error) {
		values := given[key]
		switch len(values) {
		case 0:
			return "", false, nil
		case 1:
			return values[0], true, nil
		}
		return "", false, errorf(code, "%s is given %d times; it takes one value", key, len(values))
	}
	bound := func(key string) (legionObservationBound, bool, error) {
		raw, present, err := once(key, apicode.InvalidQuery)
		if err != nil || !present {
			return legionObservationBound{}, present, err
		}
		parsed, err := parseLegionObservationBound(raw)
		if err != nil {
			return legionObservationBound{}, true, errorf(apicode.InvalidQuery, "%s must be an RFC3339 time, such as 2026-11-17T09:00:00Z", key)
		}
		return parsed, true, nil
	}
	window := func(fromKey, toKey string) (from, to legionObservationBound, present bool, err error) {
		from, hasFrom, err := bound(fromKey)
		if err != nil {
			return from, to, false, err
		}
		to, hasTo, err := bound(toKey)
		if err != nil {
			return from, to, false, err
		}
		switch {
		case hasFrom != hasTo:
			return from, to, false, errorf(apicode.InvalidQuery, "%s and %s must be given together", fromKey, toKey)
		case hasFrom && from.after(to):
			return from, to, false, errorf(apicode.InvalidQuery, "%s must not be after %s", fromKey, toKey)
		}
		return from, to, hasFrom, nil
	}
	from, to, present, err := window("from", "to")
	if err != nil {
		return query, err
	}
	if !present {
		return query, errorf(apicode.InvalidQuery, "from and to are required")
	}
	query.From, query.To = from.ceilToMicrosecond(), to.ceilToMicrosecond()
	if compareFrom, compareTo, present, err := window("compare_from", "compare_to"); err != nil {
		return query, err
	} else if present {
		start, end := compareFrom.ceilToMicrosecond(), compareTo.ceilToMicrosecond()
		query.CompareFrom, query.CompareTo = &start, &end
	}
	for _, filter := range []struct {
		key  string
		into **string
	}{{"issue", &query.Issue}, {"field", &query.Field}} {
		value, present, err := once(filter.key, apicode.InvalidQuery)
		if err != nil {
			return query, err
		}
		if present {
			*filter.into = &value
		}
	}
	if raw, present, err := once("limit", apicode.InvalidLimit); err != nil {
		return query, err
	} else if present {
		limit, err := strconv.ParseInt(raw, 10, 0)
		if err != nil || limit < 1 || limit > legionObservationsMaxLimit {
			return query, errorf(apicode.InvalidLimit, "limit must be one integer from 1 to %d", legionObservationsMaxLimit)
		}
		query.Limit = int(limit)
	}
	if raw, present, err := once("offset", apicode.InvalidOffset); err != nil {
		return query, err
	} else if present {
		offset, err := strconv.ParseInt(raw, 10, 0)
		if err != nil || offset < 0 {
			return query, errorf(apicode.InvalidOffset, "offset must be one integer of 0 or more")
		}
		query.Offset = int(offset)
	}
	return query, nil
}

// legionObservationBound is one RFC3339 bound with every fractional digit it was written with.
// time.Time keeps nanoseconds only, and PostgreSQL stores microseconds, so a bound is compared
// at the exact moment it names and then rounded up to the next stored microsecond.
type legionObservationBound struct {
	whole    time.Time
	fraction string
}

// time.Parse also reads comma fractions, one-digit hours and out-of-range zone offsets.
// Check the RFC3339 shape first, without limiting the number of fractional digits.
var legionObservationBoundRFC3339 = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?(?:Z|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])$`)

var errLegionObservationBoundShape = errors.New("the bound does not have the RFC3339 shape")

// parseLegionObservationBound reads an RFC3339 time, with or without fractional seconds of any
// length. Its fraction has no trailing zeros, so 0.5 and 0.500000000 are one moment.
func parseLegionObservationBound(raw string) (legionObservationBound, error) {
	if !legionObservationBoundRFC3339.MatchString(raw) {
		return legionObservationBound{}, errLegionObservationBoundShape
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return legionObservationBound{}, err
	}
	var fraction string
	if at := strings.IndexByte(raw, '.'); at >= 0 {
		end := at + 1
		for end < len(raw) && raw[end] >= '0' && raw[end] <= '9' {
			end++
		}
		fraction = strings.TrimRight(raw[at+1:end], "0")
	}
	return legionObservationBound{whole: parsed.UTC().Truncate(time.Second), fraction: fraction}, nil
}

// after reports whether the bound names a later moment than other.
func (b legionObservationBound) after(other legionObservationBound) bool {
	if !b.whole.Equal(other.whole) {
		return b.whole.After(other.whole)
	}
	// With trailing zeros removed, lexicographic digit order is fractional numeric order;
	// a strict prefix is the smaller fraction.
	return b.fraction > other.fraction
}

// ceilToMicrosecond is the least stored microsecond at or after the bound: the bound itself when
// it has no digit past the sixth, else the next microsecond. The driver truncates a finer time
// down, which would admit a row stamped before a lower bound and refuse one before an upper bound.
func (b legionObservationBound) ceilToMicrosecond() time.Time {
	count := 0
	for index := range 6 {
		count *= 10
		if index < len(b.fraction) {
			count += int(b.fraction[index] - '0')
		}
	}
	at := b.whole.Add(time.Duration(count) * time.Microsecond)
	if len(b.fraction) > 6 {
		at = at.Add(time.Microsecond)
	}
	return at
}
