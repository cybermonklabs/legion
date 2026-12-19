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

// requiredKeysClause is the predicate that a payload of kind holds each key the decoder requires of
// it (requiredKeysPath).
func requiredKeysClause(kind OutboxKind) builtSQL {
	conditions := requiredKeysPath(kind)
	if len(conditions) == 0 {
		return "true"
	}
	return builtSQL("outbox.payload @@ " + sqlText(strings.Join(conditions, " && ")) + "::jsonpath")
}

// requiredKeysPath is a jsonpath condition for each scope of kind's requiredKeys: the scope's keys
// are present wherever its discriminator holds its value as a JSON string.
func requiredKeysPath(kind OutboxKind) []string {
	var scopes []requiredKeyScope
	for scope := range requiredKeys {
		if scope.Kind == kind {
			scopes = append(scopes, scope)
		}
	}
	slices.SortFunc(scopes, func(a, b requiredKeyScope) int {
		return strings.Compare(a.Discriminator+"\x00"+a.Value, b.Discriminator+"\x00"+b.Value)
	})
	var conditions []string
	for _, scope := range scopes {
		var keys []string
		for _, key := range requiredKeys[scope] {
			keys = append(keys, "exists($."+jsonPathString(key)+")")
		}
		condition := "(" + strings.Join(keys, " && ") + ")"
		if scope.Discriminator != "" {
			discriminator := "$." + jsonPathString(scope.Discriminator)
			condition = "(!(" + discriminator + `.type() == "string" && ` + discriminator + " == " + jsonPathString(scope.Value) + ") || " + condition + ")"
		}
		conditions = append(conditions, condition)
	}
	return conditions
}

// jsonPathString is value as a jsonpath string literal.
func jsonPathString(value string) string {
	quoted, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(quoted)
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
// (jsonType), except that a key whose field carries the `string` option reads a JSON string, as
// encoding/json decodes it (fieldsOf). A key whose value no single JSON type holds is absent.
func readableFieldTypes(t reflect.Type) map[string]string {
	fields := fieldsOf(t)
	types := make(map[string]string, len(fields.byName))
	for name, field := range fields.byName {
		typ := jsonType(field)
		if fields.quoted[name] {
			typ = "string"
		}
		if typ != "" {
			types[name] = typ
		}
	}
	return types
}

// readableShape is the condition every readable payload meets, whatever its kind: an object or JSON
// null, whose crit key, where it holds one, is an array of strings.
const readableShape = `($.type() == "object" || $.type() == "null") && (!exists($.crit) || ($.crit.type() == "array" && !exists($.crit[*].type() ? (@ != "string"))))`

// readableRows is the predicate of readable rows: a row meets readableShape and is of a kind this
// build runs, whose readablePath it matches; a row of any other kind is not readable. Each kind's
// arm is one jsonpath constant, so a plan of a statement that carries the predicate holds one node
// per kind, where the same conditions written as SQL expressions made each such plan megabytes.
func readableRows() builtSQL {
	var arms []string
	for _, lane := range OutboxLanes() {
		for _, kind := range LaneKinds(lane) {
			arms = append(arms, "when "+sqlText(string(kind))+" then outbox.payload @@ "+sqlText(readablePath(kind))+"::jsonpath")
		}
	}
	return builtSQL("(outbox.payload @@ " + sqlText(readableShape) + "::jsonpath and case outbox.kind " + strings.Join(arms, " ") + " else false end)")
}

// readablePath is the jsonpath condition a payload of kind, which meets readableShape, meets where
// the decoder can read it, as far as SQL can tell: its crit names are ones the kind declares, it
// holds each key the decoder requires (requiredKeysPath), each of its keys holds the JSON type its
// field decodes or null, and each of its enumerated values is one the build declares. A JSON null
// payload holds no key, so a kind that requires one refuses it, as the decoder does.
//
// The path is in lax mode, where an array is unwrapped when an accessor or a filter reads it, but
// not by type(): so each type test reads type() and filters the type's name, never the value. A
// set of names is one regular expression (oneOf) rather than a comparison per name, which keeps
// the path, and so each plan of it, small.
func readablePath(kind OutboxKind) string {
	// Decode only the JSON shape, not its semantic validation, to obtain this kind's type. The
	// probe holds each key the shape decode itself requires: a dispatch_message's body and a
	// wait_due's id; every other kind ignores the key it does not declare.
	payload, _, unreadable := decodeOutboxJSON(OutboxRow{Kind: kind, Payload: []byte(`{"body":"","id":"probe"}`)})
	if unreadable != nil {
		panic(fmt.Sprintf("cannot derive outbox payload type for %s: %s", kind, unreadable))
	}
	conditions := []string{critNamesPath(kind)}
	conditions = append(conditions, requiredKeysPath(kind)...)
	if typed := fieldTypesPath(readableFieldTypes(reflect.TypeOf(payload))); typed != "" {
		conditions = append(conditions, typed)
	}
	conditions = append(conditions, enumeratedPaths(kind)...)
	return strings.Join(conditions, " && ")
}

// fieldTypesPath is the condition that each key of types holds a value of its JSON type or null,
// or "" where types is empty. keyvalue() reads only an object, so a JSON null payload, which holds
// no key, meets it before keyvalue() is read.
func fieldTypesPath(types map[string]string) string {
	if len(types) == 0 {
		return ""
	}
	namesOf := map[string][]string{}
	for name, typ := range types {
		namesOf[typ] = append(namesOf[typ], name)
	}
	var wrong []string
	for _, typ := range slices.Sorted(maps.Keys(namesOf)) {
		wrong = append(wrong, "(@.key like_regex "+oneOf(namesOf[typ])+" && @.value.type() != "+jsonPathString(typ)+")")
	}
	return `($.type() == "null" || !exists($.keyvalue() ? (@.value.type() != "null" && (` + strings.Join(wrong, " || ") + `))))`
}

// critNamesPath is the condition that each string of a payload's crit array, which readableShape
// holds to strings, is a name kind declares (CritNames).
func critNamesPath(kind OutboxKind) string {
	if names := CritNames[kind]; len(names) > 0 {
		return `!exists($.crit[*] ? (!(@ like_regex ` + oneOf(names) + `)))`
	}
	return `!exists($.crit[*])`
}

// enumeratedPaths is a condition for each of kind's enumeratedFields that holds every value at its
// path to JSON null or one of the values it may take. like_regex, as a comparison with a string,
// answers unknown for a value that is not a string, which the filter leaves out.
func enumeratedPaths(kind OutboxKind) []string {
	var conditions []string
	for _, entry := range enumeratedFields {
		if entry.Kind != kind {
			continue
		}
		values := slices.Clone(entry.Values)
		if entry.Empty {
			values = append(values, "")
		}
		conditions = append(conditions, "!exists("+entry.Path+" ? (@ != null && !(@ like_regex "+oneOf(values)+")))")
	}
	return conditions
}

// oneOf is a jsonpath string holding a regular expression that matches exactly the strings of
// values. Each character but an ASCII letter, digit or underscore is escaped, which a regular
// expression reads as that character.
func oneOf(values []string) string {
	sorted := slices.Sorted(slices.Values(values))
	escaped := make([]string, 0, len(sorted))
	for _, value := range slices.Compact(sorted) {
		var b strings.Builder
		for _, r := range value {
			switch {
			case r < 0x20 || r > 0x7e:
				panic(fmt.Sprintf("outbox predicate: %q holds a character a regular expression cannot quote", value))
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
				b.WriteRune(r)
			default:
				b.WriteByte('\\')
				b.WriteRune(r)
			}
		}
		escaped = append(escaped, b.String())
	}
	return jsonPathString("^(?:" + strings.Join(escaped, "|") + ")$")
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
