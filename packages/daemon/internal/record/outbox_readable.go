package record

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/store/outboxread"
)

type enumeratedField struct {
	Kind   OutboxKind
	Path   string
	Values []string
	Empty  bool
}

type requiredKeyScope struct {
	Kind          OutboxKind
	Discriminator string
	Value         string
}

func stringValues[T ~string](values []T) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		result = append(result, string(value))
	}
	return result
}

var enumeratedFields = func() []enumeratedField {
	steps := stringValues(DesignSteps)
	return []enumeratedField{
		{OutboxKindDispatchStatus, "$.kind", stringValues(StatusRowKinds), false},
		{OutboxKindNotice, "$.kind", stringValues(validNoticeKinds), false},
		{OutboxKindControllerNotice, "$.kind", stringValues(slices.Sorted(maps.Keys(controllerNoticeClasses))), false},
		{OutboxKindControllerNotice, "$.decision", stringValues(validDecisionKinds), true},
		{OutboxKindControllerNotice, "$.pause.by.kind", []string{PauseByController, PauseByOperator}, false},
		{OutboxKindSupervise, "$.op", stringValues(validSuperviseOps), false},
		{OutboxKindSupervise, "$.wakeKind", validWakeKinds, true},
		{OutboxKindMergeForward, "$.step", stringValues(slices.Sorted(maps.Keys(mergeForwardRoles))), false},
		{OutboxKindMergeForward, "$.why", []string{string(ConflictMergeNext), string(ConflictRulesUnread), string(ConflictRequiresCurrent), string(ConflictCheckNotGreen)}, true},
		{OutboxKindStepRecord, "$.result", stepRecordResults, false},
		{OutboxKindPendingBasisSeed, "$.step", steps, false},
		{OutboxKindGatedStepsPublish, "$.steps[*]", steps, false},
		{OutboxKindDesignGatesPublish, "$.gates[*].step", append(slices.Clone(steps), "decisions"), false},
		{OutboxKindMergeRead, "$.requester", stringValues(mergeReadRequesters), false},
		{OutboxKindMergeRead, "$.progress.stage", mergeReadStages, true},
		{OutboxKindMergeRead, "$.progress.state", mergeReadStates, true},
		{OutboxKindMergeRead, "$.progress.bases[*].source", mergeReadBaseSources, false},
		{OutboxKindMergeRead, "$.progress.candidates[*].source", mergeReadCandidateSources, false},
		{OutboxKindStateChange, "$.changes[*].field", stringValues(stateevent.Fields), false},
	}
}()

// A scoped key is required only when the decoder requires it for every row in that scope.
// An unknown discriminator gets no additional requirements; the enum clause judges it separately.
var requiredKeys = map[requiredKeyScope][]string{
	{Kind: OutboxKindDispatchMessage}:                                                                {"body"},
	{Kind: OutboxKindDispatchStatus}:                                                                 {"kind", "status"},
	{Kind: OutboxKindSupervise}:                                                                      {"op"},
	{Kind: OutboxKindSupervise, Discriminator: "op", Value: "start"}:                                 {"op", "tree", "role"},
	{Kind: OutboxKindSupervise, Discriminator: "op", Value: "tree_close"}:                            {"op", "linger"},
	{Kind: OutboxKindSupervise, Discriminator: "op", Value: "retire_task"}:                           {"op", "role", "phase"},
	{Kind: OutboxKindSupervise, Discriminator: "op", Value: "retire_look"}:                           {"op", "role", "checkLook", "checkOpenedAt"},
	{Kind: OutboxKindSupervise, Discriminator: "op", Value: "pause_stop"}:                            {"op", "role", "pause"},
	{Kind: OutboxKindSupervise, Discriminator: "wakeKind", Value: pods.WakePause}:                    {"pause"},
	{Kind: OutboxKindTaskBranch}:                                                                     {"task"},
	{Kind: OutboxKindTaskPullRequestsClose}:                                                          {"numbers", "comment"},
	{Kind: OutboxKindTaskCopyRemove}:                                                                 {"task", "branch"},
	{Kind: OutboxKindWaitDue}:                                                                        {"id"},
	{Kind: OutboxKindPendingBasisSeed}:                                                               {"step", "artifactId", "basisArtifactId", "basisVersion", "ask", "generation", "registeredAt"},
	{Kind: OutboxKindReparentSeed}:                                                                   {"parent", "tree", "ran"},
	{Kind: OutboxKindCloseRead}:                                                                      {"generation"},
	{Kind: OutboxKindCloseWaitPublish}:                                                               {"generation"},
	{Kind: OutboxKindIssueSuspend}:                                                                   {"tree", "generation", "treeGeneration"},
	{Kind: OutboxKindIssueBundle}:                                                                    {"tree", "generation", "treeGeneration"},
	{Kind: OutboxKindIssueRelease}:                                                                   {"tree", "generation", "treeGeneration"},
	{Kind: OutboxKindWorkspaceRemove}:                                                                {"linger"},
	{Kind: OutboxKindNotice}:                                                                         {"kind"},
	{Kind: OutboxKindNotice, Discriminator: "kind", Value: string(AgentDecisionNotice)}:              {"agent_decision", "kind"},
	{Kind: OutboxKindControllerNotice}:                                                               {"kind"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(ParkedDecisionNotice)}:   {"actor", "decision", "kind", "ref", "root"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(ProjectPausedNotice)}:    {"kind", "pause"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(ProjectResumedNotice)}:   {"kind", "pause"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(IntakeGaveUpNotice)}:     {"count", "giveUps", "kind"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(ArchitectStalledNotice)}: {"kind", "reason"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(UpdateStalledNotice)}:    {"kind", "update"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(AgentQuestionNotice)}:    {"kind", "question"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(AgentDecisionNotice)}:    {"agent_decision", "kind"},
	{Kind: OutboxKindRoleMessage}:                                                                    {"role", "body"},
	{Kind: OutboxKindGatedStepsPublish}:                                                              {"project"},
	{Kind: OutboxKindDesignGatesPublish}:                                                             {"issue"},
	{Kind: OutboxKindRoleHoldersPublish}:                                                             {"issue"},
	{Kind: OutboxKindStateChange}:                                                                    {"project", "issue", "run", "changes"},
	{Kind: OutboxKindStateAdmission}:                                                                 {"project", "run", "admission"},
	{Kind: OutboxKindStateBoot}:                                                                      {"project", "run", "settings"},
	{Kind: OutboxKindCheckWake}:                                                                      {"look", "reason"},
	{Kind: OutboxKindCheckLook}:                                                                      {"look"},
	{Kind: OutboxKindRetroBound}:                                                                     {"generation"},
	{Kind: OutboxKindPhaseEnded}:                                                                     {"role", "from", "to", "reason"},
	{Kind: OutboxKindHookPrompt}:                                                                     {"hook", "role", "from", "to", "count", "prompt"},
	{Kind: OutboxKindCapPrompt}:                                                                      {"role", "claim", "body"},
	{Kind: OutboxKindUpdateAsk}:                                                                      {"role", "round", "text"},
	{Kind: OutboxKindMergeQueueRead}:                                                                 {"number", "head"},
	{Kind: OutboxKindMergeQueueRemoval}:                                                              {"number", "head"},
	{Kind: OutboxKindConflictConfirm}:                                                                {"number", "head", "firstReadAt"},
	{Kind: OutboxKindForwardMergeRead}:                                                               {"id", "generation", "number", "head"},
	{Kind: OutboxKindMergeForward}:                                                                   {"step", "role", "head", "base", "phase", "pullRequest"},
	{Kind: OutboxKindMergeForward, Discriminator: "step", Value: string(MergeForwardAsk)}:            {"step", "why"},
	{Kind: OutboxKindStepRecord}:                                                                     {"id", "task", "kind", "role"},
	{Kind: OutboxKindPlanRecord}:                                                                     {"id"},
	{Kind: OutboxKindPullRequestLinkRead}:                                                            {"repo", "number"},
	{Kind: OutboxKindPullRequestBranchRead}:                                                          {"repo", "number", "generation", "branches"},
	{Kind: OutboxKindMergeRead}:                                                                      {"issue", "generation", "requester", "request"},
	{Kind: OutboxKindAgentMessage}:                                                                   {"role", "session", "text"},
}

// sqlCannotCheck names value checks that need a grammar, another field, or the row's issue.
var sqlCannotCheck = []string{
	"cap_prompt:$.claim", "controller_notice:$.actor", "hook_prompt:$.from", "hook_prompt:$.to",
	"merge_forward:$.role", "merge_read:$.issue", "phase_ended:$.to", "plan_record:$.id",
	"state_admission:$.project", "state_boot:$.project", "state_change:$.issue", "state_change:$.project",
	"step_record:$.id", "step_record:$.kind", "supervise:$.role",
	"issue_bundle:$.role", "step_record:$.step", "task_copy_remove:$.branch", "task_branch:$.heads.*",
}

func requiredKeysClause(kind OutboxKind) builtSQL {
	var scopes []requiredKeyScope
	for scope := range requiredKeys {
		if scope.Kind == kind {
			scopes = append(scopes, scope)
		}
	}
	slices.SortFunc(scopes, func(a, b requiredKeyScope) int {
		return strings.Compare(a.Discriminator+"\x00"+a.Value, b.Discriminator+"\x00"+b.Value)
	})
	var clauses []string
	for _, scope := range scopes {
		var keys []string
		for _, key := range requiredKeys[scope] {
			keys = append(keys, "outbox.payload ? "+sqlText(key))
		}
		clause := "(" + strings.Join(keys, " and ") + ")"
		if scope.Discriminator != "" {
			clause = "(outbox.payload->>" + sqlText(scope.Discriminator) + " is distinct from " + sqlText(scope.Value) + " or " + clause + ")"
		}
		clauses = append(clauses, clause)
	}
	if len(clauses) == 0 {
		return "true"
	}
	return builtSQL(strings.Join(clauses, " and "))
}

func jsonType(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Interface || reflect.PointerTo(t).Implements(jsonUnmarshaler) {
		return ""
	}
	if reflect.PointerTo(t).Implements(textUnmarshaler) {
		return "string"
	}
	switch t.Kind() {
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			return "string"
		}
		return "array"
	case reflect.Array:
		return "array"
	case reflect.Map, reflect.Struct:
		return "object"
	}
	return ""
}

// readableFieldTypes is the JSON type of each key encoding/json decodes into the struct type t
// (jsonType), except that a scalar field tagged `,string` reads a JSON string, as encoding/json
// decodes it. A key whose value no single JSON type holds is absent.
func readableFieldTypes(t reflect.Type) map[string]string {
	fields := fieldsOf(t).byName
	types := make(map[string]string, len(fields))
	for name, field := range fields {
		if typ := jsonType(field); typ != "" {
			types[name] = typ
		}
	}
	for name := range quotedFields(t) {
		if _, kept := fields[name]; kept {
			types[name] = "string"
		}
	}
	return types
}

// quotedFields is the keys of t's fields, an untagged embedded struct's promoted ones among them,
// that encoding/json reads from a JSON string: a bool, number or string field (or a pointer to
// one) whose tag carries the `string` option. A field of t shadows a promoted one of its name.
func quotedFields(t reflect.Type) map[string]bool {
	quoted := map[string]bool{}
	own := map[string]bool{}
	var embedded []reflect.Type
	for i := range t.NumField() {
		field := t.Field(i)
		name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "-" && options == "" {
			continue
		}
		if field.Anonymous && name == "" {
			inner := field.Type
			if inner.Kind() == reflect.Pointer {
				inner = inner.Elem()
			}
			if inner.Kind() == reflect.Struct {
				embedded = append(embedded, inner)
				continue
			}
		}
		if !field.IsExported() {
			continue
		}
		if name == "" {
			name = field.Name
		}
		own[name] = true
		kind := field.Type.Kind()
		if kind == reflect.Pointer {
			kind = field.Type.Elem().Kind()
		}
		scalar := kind == reflect.Bool || kind == reflect.String || (kind >= reflect.Int && kind <= reflect.Float64)
		if scalar && slices.Contains(strings.Split(options, ","), "string") {
			quoted[name] = true
		}
	}
	for _, inner := range embedded {
		for name := range quotedFields(inner) {
			if !own[name] {
				quoted[name] = true
			}
		}
	}
	return quoted
}

func readableRows() builtSQL {
	var arms []string
	for _, lane := range OutboxLanes() {
		for _, kind := range LaneKinds(lane) {
			// Decode only the JSON shape, not its semantic validation, to obtain this kind's type. The
			// probe holds each key the shape decode itself requires: a dispatch_message's body and a
			// wait_due's id; every other kind ignores the key it does not declare.
			payload, _, unreadable := decodeOutboxJSON(OutboxRow{Kind: kind, Payload: []byte(`{"body":"","id":"probe"}`)})
			if unreadable != nil {
				panic(fmt.Sprintf("cannot derive outbox payload type for %s: %s", kind, unreadable))
			}
			allowed, err := json.Marshal(CritNames[kind])
			if err != nil {
				panic(err)
			}
			if string(allowed) == "null" {
				allowed = []byte("[]")
			}
			clauses := []string{"(not (outbox.payload ? 'crit') or (jsonb_typeof(outbox.payload->'crit') = 'array' and outbox.payload->'crit' <@ " + sqlText(string(allowed)) + "::jsonb))", string(requiredKeysClause(kind))}
			types := readableFieldTypes(reflect.TypeOf(payload))
			for _, name := range slices.Sorted(maps.Keys(types)) {
				clauses = append(clauses, "coalesce(jsonb_typeof(outbox.payload->"+sqlText(name)+"), 'null') in ("+sqlText(types[name])+", 'null')")
			}
			clauses = append(clauses, enumeratedClauses(kind)...)
			arms = append(arms, "when "+sqlText(string(kind))+" then (case when jsonb_typeof(outbox.payload) = 'null' then true when jsonb_typeof(outbox.payload) <> 'object' then false else ("+strings.Join(clauses, " and ")+") end)")
		}
	}
	return builtSQL("(case outbox.kind " + strings.Join(arms, " ") + " else false end)")
}

// enumeratedClauses is a clause for each of kind's enumeratedFields that holds every value at its
// path to JSON null or one of the values it may take.
func enumeratedClauses(kind OutboxKind) []string {
	var clauses []string
	for _, entry := range enumeratedFields {
		if entry.Kind != kind {
			continue
		}
		comparisons := []string{"@ != null"}
		for _, value := range entry.Values {
			quoted, err := json.Marshal(value)
			if err != nil {
				panic(err)
			}
			comparisons = append(comparisons, "@ != "+string(quoted))
		}
		if entry.Empty {
			comparisons = append(comparisons, `@ != ""`)
		}
		path := entry.Path + " ? (" + strings.Join(comparisons, " && ") + ")"
		clauses = append(clauses, "not jsonb_path_exists(outbox.payload, "+sqlText(path)+", '{}'::jsonb, true)")
	}
	return clauses
}

var outboxReadable = readableRows()

// OutboxReadableSQL returns the predicate store's copy is held equal to.
func OutboxReadableSQL() string { return string(outboxReadable) }

func init() {
	outboxread.Register(func(id int64, kind, issue string, payload []byte) error {
		_, unreadable := DecodeOutboxPayload(OutboxRow{ID: id, Kind: OutboxKind(kind), Issue: issue, Payload: payload})
		if unreadable != nil {
			return fmt.Errorf("%s", unreadable)
		}
		return nil
	}, string(outboxReadable))
}
