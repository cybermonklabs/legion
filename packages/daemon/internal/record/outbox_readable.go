package record

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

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
		{OutboxKindSupervise, "$.recovery.case", stringValues([]RecoveryCase{
			RecoveryTookNothing, RecoveryClaimUnreachable, RecoveryProviderErrors, RecoveryFailedWorker,
		}), false},
		{OutboxKindMergeForward, "$.step", stringValues(slices.Sorted(maps.Keys(mergeForwardRoles))), false},
		{OutboxKindMergeForward, "$.why", []string{string(ConflictMergeNext), string(ConflictRulesUnread), string(ConflictRequiresCurrent), string(ConflictCheckNotGreen)}, true},
		{OutboxKindStepRecord, "$.result", stepRecordResults, false},
		{OutboxKindAttestationRecord, "$.verdict", attestationVerdicts, false},
		{OutboxKindPendingBasisSeed, "$.step", steps, false},
		{OutboxKindGatedStepsPublish, "$.steps[*]", steps, false},
		{OutboxKindDesignGatesPublish, "$.gates[*].step", append(slices.Clone(steps), "decisions"), false},
		{OutboxKindMergeRead, "$.requester", stringValues(mergeReadRequesters), false},
		{OutboxKindMergeRead, "$.progress.stage", mergeReadStages, true},
		{OutboxKindMergeRead, "$.progress.state", mergeReadStates, true},
		{OutboxKindMergeRead, "$.progress.bases[*].source", mergeReadBaseSources, false},
		{OutboxKindMergeRead, "$.progress.candidates[*].source", mergeReadCandidateSources, false},
		{OutboxKindStateChange, "$.changes[*].field", stringValues(stateevent.Fields), false},
		{OutboxKindCorePoint, "$.point", corePoints, false},
		{OutboxKindCoreOutage, "$.action", coreOutageActions, false},
	}
}()

// A scoped key is required only when the decoder requires it for every row in that scope.
// An unknown discriminator gets no additional requirements; the enum clause judges it separately.
var requiredKeys = map[requiredKeyScope][]string{
	{Kind: OutboxKindDispatchMessage}:                                                                        {"body"},
	{Kind: OutboxKindDispatchStatus}:                                                                         {"kind", "status"},
	{Kind: OutboxKindSupervise}:                                                                              {"op"},
	{Kind: OutboxKindSupervise, Discriminator: "op", Value: "start"}:                                         {"op", "tree", "role"},
	{Kind: OutboxKindSupervise, Discriminator: "op", Value: "tree_close"}:                                    {"op", "linger"},
	{Kind: OutboxKindSupervise, Discriminator: "op", Value: "retire_task"}:                                   {"op", "role", "phase"},
	{Kind: OutboxKindSupervise, Discriminator: "op", Value: "retire_look"}:                                   {"op", "role", "checkLook", "checkOpenedAt"},
	{Kind: OutboxKindSupervise, Discriminator: "op", Value: "pause_stop"}:                                    {"op", "role", "pause"},
	{Kind: OutboxKindSupervise, Discriminator: "op", Value: "compact"}:                                        {"op", "tree", "role", "recovery"},
	{Kind: OutboxKindSupervise, Discriminator: "op", Value: "fresh_session"}:                                  {"op", "tree", "role", "recovery"},
	{Kind: OutboxKindSupervise, Discriminator: "wakeKind", Value: pods.WakePause}:                            {"pause"},
	{Kind: OutboxKindTaskBranch}:                                                                             {"task"},
	{Kind: OutboxKindTaskPullRequestsClose}:                                                                  {"numbers", "comment"},
	{Kind: OutboxKindTaskCopyRemove}:                                                                         {"task", "branch"},
	{Kind: OutboxKindWaitDue}:                                                                                {"id"},
	{Kind: OutboxKindPendingBasisSeed}:                                                                       {"step", "artifactId", "basisArtifactId", "basisVersion", "ask", "generation", "registeredAt"},
	{Kind: OutboxKindReparentSeed}:                                                                           {"parent", "tree", "ran"},
	{Kind: OutboxKindCloseRead}:                                                                              {"generation"},
	{Kind: OutboxKindCloseWaitPublish}:                                                                       {"generation"},
	{Kind: OutboxKindIssueSuspend}:                                                                           {"tree", "generation", "treeGeneration"},
	{Kind: OutboxKindIssueBundle}:                                                                            {"tree", "generation", "treeGeneration"},
	{Kind: OutboxKindIssueRelease}:                                                                           {"tree", "generation", "treeGeneration"},
	{Kind: OutboxKindWorkspaceRemove}:                                                                        {"linger"},
	{Kind: OutboxKindNotice}:                                                                                 {"kind"},
	{Kind: OutboxKindNotice, Discriminator: "kind", Value: string(AgentDecisionNotice)}:                      {"agent_decision", "kind"},
	{Kind: OutboxKindNotice, Discriminator: "kind", Value: string(CoreObligationOwnerNotice)}:                {"claim", "kind", "obligation"},
	{Kind: OutboxKindControllerNotice}:                                                                       {"kind"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(ParkedDecisionNotice)}:           {"actor", "decision", "kind", "ref", "root"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(ProjectPausedNotice)}:            {"kind", "pause"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(ProjectResumedNotice)}:           {"kind", "pause"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(IntakeGaveUpNotice)}:             {"count", "giveUps", "kind"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(ArchitectStalledNotice)}:         {"kind", "reason"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(UpdateStalledNotice)}:            {"kind", "update"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(AgentQuestionNotice)}:            {"kind", "question"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(AgentDecisionNotice)}:            {"agent_decision", "kind"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(CoreObligationControllerNotice)}: {"kind", "obligation"},
	{Kind: OutboxKindControllerNotice, Discriminator: "kind", Value: string(CoreObligationAlertNotice)}:      {"kind", "obligation"},
	{Kind: OutboxKindRoleMessage}:                                                                            {"role", "body"},
	{Kind: OutboxKindGatedStepsPublish}:                                                                      {"project"},
	{Kind: OutboxKindDesignGatesPublish}:                                                                     {"issue"},
	{Kind: OutboxKindRoleHoldersPublish}:                                                                     {"issue"},
	{Kind: OutboxKindStateChange}:                                                                            {"project", "issue", "run", "changes"},
	{Kind: OutboxKindStateAdmission}:                                                                         {"project", "run", "admission"},
	{Kind: OutboxKindStateBoot}:                                                                              {"project", "run", "settings"},
	{Kind: OutboxKindCheckWake}:                                                                              {"look", "reason"},
	{Kind: OutboxKindCheckLook}:                                                                              {"look"},
	{Kind: OutboxKindRetroBound}:                                                                             {"generation"},
	{Kind: OutboxKindPhaseEnded}:                                                                             {"role", "from", "to", "reason"},
	{Kind: OutboxKindHookPrompt}:                                                                             {"hook", "role", "from", "to", "count", "prompt"},
	{Kind: OutboxKindCapPrompt}:                                                                              {"role", "claim", "body"},
	{Kind: OutboxKindUpdateAsk}:                                                                              {"role", "round", "text"},
	{Kind: OutboxKindMergeQueueRead}:                                                                         {"number", "head"},
	{Kind: OutboxKindMergeQueueRemoval}:                                                                      {"number", "head"},
	{Kind: OutboxKindConflictConfirm}:                                                                        {"number", "head", "firstReadAt"},
	{Kind: OutboxKindForwardMergeRead}:                                                                       {"id", "generation", "number", "head"},
	{Kind: OutboxKindMergeForward}:                                                                           {"step", "role", "head", "base", "phase", "pullRequest"},
	{Kind: OutboxKindMergeForward, Discriminator: "step", Value: string(MergeForwardAsk)}:                    {"step", "why"},
	{Kind: OutboxKindStepRecord}:                                                                             {"id", "task", "kind", "role"},
	{Kind: OutboxKindPlanRecord}:                                                                             {"id"},
	{Kind: OutboxKindAttestationRecord}:                                                                      {"generation", "task", "attester", "place", "source_head", "read_head", "verdict"},
	{Kind: OutboxKindPullRequestLinkRead}:                                                                    {"repo", "number"},
	{Kind: OutboxKindPullRequestBranchRead}:                                                                  {"repo", "number", "generation", "branches"},
	{Kind: OutboxKindMergeRead}:                                                                              {"issue", "generation", "requester", "request"},
	{Kind: OutboxKindAgentMessage}:                                                                           {"role", "session", "text"},
	{Kind: OutboxKindCorePoint}:                                                                              {"core", "project", "id", "obligation", "point"},
	{Kind: OutboxKindCoreOutage}:                                                                             {"project", "action", "item", "effect"},
	{Kind: OutboxKindCoreOutage, Discriminator: "action", Value: "join"}:                                     {"action", "obligation"},
}

// sqlCannotCheck names value checks that need a grammar, another field, or the row's issue.
var sqlCannotCheck = []string{
	"cap_prompt:$.claim", "controller_notice:$.actor", "hook_prompt:$.from", "hook_prompt:$.to", "notice:$.claim",
	"merge_forward:$.role", "merge_read:$.issue", "phase_ended:$.to", "plan_record:$.id",
	"state_admission:$.project", "state_boot:$.project", "state_change:$.issue", "state_change:$.project",
	"step_record:$.id", "step_record:$.kind", "supervise:$.role",
	// The failed-worker branch requires a named claim of this issue and a positive
	// entry and generation. Other recovery cases do not all name those fields.
	"supervise:$.claim", "supervise:$.entry", "supervise:$.generation",
	"issue_bundle:$.role", "step_record:$.step", "task_copy_remove:$.branch", "task_branch:$.heads.*",
	"attestation_record:$.step", "gateway_class:$.issue", "gateway_class:$.sandbox", "gateway_class:$.sandboxUid",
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
// hold a value other than JSON null wherever its discriminator holds its value as a JSON string.
// encoding/json leaves a field a JSON null names as it leaves one the payload omits, and gives a
// plain string, number or boolean field the same value for its zero ("", 0, false) as for its
// absence, so the decoder refuses all of them, and requiredKeyPath refuses them too. A key the
// decode reads through an UnmarshalJSON of its own (keyDecodedOnItsOwn), which tells a JSON null
// or an empty value from an absent key, need only be present.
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
	fields := fieldsOf(payloadTypeOf(kind))
	var conditions []string
	for _, scope := range scopes {
		var keys []string
		for _, key := range requiredKeys[scope] {
			keys = append(keys, requiredKeyPath(kind, key, fields.byName[key], fields.quoted[key]))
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

// requiredKeyPath is the condition that the payload holds key, whose field is of Go type field
// (nil for a key the payload type does not declare), quoted where it carries the `string` option:
// present for a key the decode reads on its own, else neither JSON null nor, for a plain string,
// number or boolean field, its zero value.
func requiredKeyPath(kind OutboxKind, key string, field reflect.Type, quoted bool) string {
	at := "$." + jsonPathString(key)
	if slices.Contains(keyDecodedOnItsOwn[kind], key) {
		return "exists(" + at + ")"
	}
	condition := at + `.type() != "null"`
	if field == nil || quoted {
		return condition
	}
	if typ, zero := zeroLiteral(field); zero != "" {
		condition += ` && !(` + at + `.type() == "` + typ + `" && ` + at + " == " + zero + ")"
	}
	return condition
}

// zeroLiteral is the JSON type and the jsonpath literal of the zero value of a plain string,
// number or boolean Go type, and "" for any other: a pointer, or a type that decodes on its own.
func zeroLiteral(t reflect.Type) (string, string) {
	if t.Kind() == reflect.Pointer || jsonType(t) == "" || reflect.PointerTo(t).Implements(textUnmarshaler) {
		return "", ""
	}
	switch jsonType(t) {
	case "string":
		return "string", `""`
	case "number":
		return "number", "0"
	case "boolean":
		return "boolean", "false"
	}
	return "", ""
}

// payloadTypeOf is the Go type a row of kind decodes into. The probe decodes only the JSON shape,
// not its semantic validation, and holds only the key the shape decode itself requires of kind: a
// dispatch_message's body and a wait_due's id. A key a kind does not require stays out of its
// probe, since another kind may declare the same name with another type (core_point's numeric id).
func payloadTypeOf(kind OutboxKind) reflect.Type {
	probe := `{}`
	switch kind {
	case OutboxKindDispatchMessage:
		probe = `{"body":""}`
	case OutboxKindWaitDue:
		probe = `{"id":"probe"}`
	}
	payload, _, unreadable := decodeOutboxJSON(OutboxRow{Kind: kind, Payload: []byte(probe)})
	if unreadable != nil {
		panic(fmt.Sprintf("cannot derive outbox payload type for %s: %s", kind, unreadable))
	}
	return reflect.TypeOf(payload)
}

// keyDecodedOnItsOwn is each required key the decode of its kind reads through an UnmarshalJSON of
// its own (decodeOutboxJSON): what that method takes is the decode's to judge.
var keyDecodedOnItsOwn = map[OutboxKind][]string{
	OutboxKindDispatchMessage: {"body"},
}

// jsonPathString is value as a jsonpath string literal.
func jsonPathString(value string) string {
	quoted, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(quoted)
}

// jsonType is the JSON type encoding/json decodes into a value of type t, and "" where it takes
// more than one: a type that reads its own JSON, or an interface. A time is its own reader, and
// takes a JSON string alone (time.Time.UnmarshalJSON), so it is typed as one.
func jsonType(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == reflect.TypeFor[time.Time]() {
		return "string"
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

// readableRows is the predicate of readable rows: a row stored on no lane or on one this build runs
// (readableLanes), that meets readableShape and is of a kind this build runs, whose readablePath it
// matches; a row of any other kind is not readable.
//
// Every kind's conditions are one jsonpath constant, which reads the row's kind as the variable
// $row_kind and takes the branch of that kind; a row of a kind no branch names answers false. A
// statement's plan holds the text of each constant it carries several times over, so one constant
// of this text costs about half of what the same text split over one constant per kind cost.
// jsonb_path_match reads the variable, which the @@ operator cannot take, and silent passes over
// the errors @@ passes over; coalesce keeps the answer true or false. The variable is not named
// kind, so a condition that drops the dot of $."kind" raises an error rather than reads it.
func readableRows() builtSQL {
	var branches []string
	for _, lane := range OutboxLanes() {
		for _, kind := range LaneKinds(lane) {
			branches = append(branches, "($row_kind == "+jsonPathString(string(kind))+" && ("+readablePath(kind)+"))")
		}
	}
	path := "(" + readableShape + ") && (" + strings.Join(branches, " || ") + ")"
	return builtSQL("(" + readableLanes() + " and coalesce(jsonb_path_match(outbox.payload, " + sqlText(path) +
		"::jsonpath, jsonb_build_object('row_kind', outbox.kind), true), false))")
}

// readableLanes is the condition that a row's stored lane, where its writer stored one, is a lane
// this build runs (OutboxLanes): a row a newer build stored on a lane this one does not run is in
// an order only that build knows. It is one array constant.
func readableLanes() string {
	lanes := stringValues(OutboxLanes())
	for _, lane := range lanes {
		if lane == "" || strings.Trim(lane, "abcdefghijklmnopqrstuvwxyz_") != "" {
			panic(fmt.Sprintf("outbox predicate: lane %q is not a word an array constant holds unquoted", lane))
		}
	}
	return "(outbox.lane is null or outbox.lane = any(" + sqlText("{"+strings.Join(lanes, ",")+"}") + "::text[]))"
}

// readablePath is the jsonpath condition a payload of kind, which meets readableShape, meets where
// the decoder can read it, as far as SQL can tell: its crit names are ones the kind declares, it
// holds each key the decoder requires (requiredKeysPath), each of its keys at every depth holds the
// JSON type its field decodes or null (objectTypesPaths), and each of its enumerated values is one
// the build declares. A JSON null payload holds no key, so a kind that requires one refuses it, as
// the decoder does.
//
// The path is in lax mode, where an array is unwrapped when an accessor or a filter reads it, but
// not by type(): so each type test reads type() and filters the type's name, never the value. A
// set of names is one regular expression (oneOf) rather than a comparison per name, which keeps
// the path, and so each plan of it, small.
func readablePath(kind OutboxKind) string {
	conditions := []string{critNamesPath(kind)}
	if kind == OutboxKindSupervise {
		conditions = append(conditions, `!exists($.releaseResume)`)
	}
	conditions = append(conditions, requiredKeysPath(kind)...)
	conditions = append(conditions, objectTypesPaths(payloadTypeOf(kind), "$", 0)...)
	conditions = append(conditions, enumeratedPaths(kind)...)
	return strings.Join(conditions, " && ")
}

// typedDepth bounds how deep the types of nested keys are read: the deepest a payload type
// reaches, which TestEveryPayloadTypeIsTypedToItsDeepestKey holds it to. The bound also ends the
// walk of a type that holds itself, which no payload type does today.
const typedDepth = 4

// typedWalk is what the walk of the payload types met while the predicate was built (readableRows,
// at init): the deepest level it read, and whether the bound stopped it short of a type's keys.
var typedWalk struct {
	deepest int
	cut     bool
}

// readTypedDepth records that the walk read level depth, and answers whether the bound stops it.
func readTypedDepth(depth int) bool {
	if depth > typedDepth {
		typedWalk.cut = true
		return true
	}
	typedWalk.deepest = max(typedWalk.deepest, depth)
	return false
}

// objectTypesPaths is the condition that each object path names, which encoding/json decodes into
// the struct type t, holds at each key a value of the JSON type its field decodes
// (readableFieldTypes) or null, with the same condition for each struct, slice, array and map
// value beneath it (valueTypesPaths): encoding/json refuses a value of any other type at any
// depth. A field it reads through an UnmarshalJSON of its own, or into an interface, is the
// decode's to judge, and nothing beneath it is typed. keyvalue() reads only an object, so a JSON
// null there, which holds no key, meets the condition before keyvalue() is read.
func objectTypesPaths(t reflect.Type, path string, depth int) []string {
	if readTypedDepth(depth) {
		return nil
	}
	types := readableFieldTypes(t)
	fields := fieldsOf(t)
	namesOf := map[string][]string{}
	var nested []string
	for _, name := range slices.Sorted(maps.Keys(types)) {
		typ := types[name]
		namesOf[typ] = append(namesOf[typ], name)
		if !fields.quoted[name] {
			nested = append(nested, valueTypesPaths(fields.byName[name], path+"."+jsonPathString(name), depth+1)...)
		}
	}
	if len(namesOf) == 0 {
		return nested
	}
	var wrong []string
	for _, typ := range slices.Sorted(maps.Keys(namesOf)) {
		wrong = append(wrong, "(@.key like_regex "+oneOf(namesOf[typ])+" && @.value.type() != "+jsonPathString(typ)+")")
	}
	own := `!exists(` + path + ` ? (@.type() == "object").keyvalue() ? (@.value.type() != "null" && (` + strings.Join(wrong, " || ") + `)))`
	return append([]string{own}, nested...)
}

// valueTypesPaths is the condition on what a value of type t at path holds beneath it: the keys of
// a struct (objectTypesPaths), and the elements of an array or slice and the values of a map, each
// of the JSON type its Go type decodes or null (elementTypesPaths).
func valueTypesPaths(t reflect.Type, path string, depth int) []string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch jsonType(t) {
	case "object":
		if t.Kind() == reflect.Struct {
			return objectTypesPaths(t, path, depth)
		}
		if t.Kind() == reflect.Map {
			return elementTypesPaths(t.Elem(), path+".*", depth)
		}
	case "array":
		return elementTypesPaths(t.Elem(), path+"[*]", depth)
	}
	return nil
}

// elementTypesPaths is the condition that each value path names, an element or a map value of Go
// type t, is of the JSON type t decodes or null, with the condition on what it holds beneath it.
// type() reads an element without unwrapping it, where a filter on it would unwrap an array.
func elementTypesPaths(t reflect.Type, path string, depth int) []string {
	typ := jsonType(t)
	if typ == "" || readTypedDepth(depth) {
		return nil
	}
	own := `!exists(` + path + `.type() ? (@ != "null" && @ != ` + jsonPathString(typ) + `))`
	return append([]string{own}, valueTypesPaths(t, path, depth+1)...)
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
// path to a JSON string among the values it may take, or JSON null where encoding/json reads a
// null there as something the decoder may take: no value for a pointer field (whose verdict stays
// the decode's), or the empty value where it is one of the values. Where it takes neither, each
// object the path reads must hold the key as well (enumeratedKeyPath), since encoding/json leaves
// an absent key at the empty string, which the build does not declare. A path that ends at the
// elements of an array names a null array's one wrapped null in lax mode, which encoding/json
// reads as no elements, so such a path is read only where its array is one.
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
		allowed := `(@.type() == "string" && @ like_regex ` + oneOf(values) + `)`
		takesNothing := entry.Empty || enumeratedFieldType(kind, entry.Path).Kind() == reflect.Pointer
		if takesNothing {
			allowed = `(@.type() == "null" || ` + allowed + `)`
		}
		condition := "!exists(" + entry.Path + " ? (!" + allowed + "))"
		if container, elements := strings.CutSuffix(entry.Path, "[*]"); elements {
			if strings.Contains(container, "[*]") {
				panic(fmt.Sprintf("outbox predicate: enumerated path %s ends at the elements of an array inside another", entry.Path))
			}
			condition = "(" + container + `.type() != "array" || ` + condition + ")"
		} else if !takesNothing {
			condition = "(" + enumeratedKeyPath(entry.Path) + " && " + condition + ")"
		}
		conditions = append(conditions, condition)
	}
	return conditions
}

// enumeratedKeyPath is the condition that each object an enumerated path reads holds its last key:
// $.gates[*].step is read for each element of gates, and each must hold step. A container that
// ends at the elements of an array is read only where that array is one, since lax mode wraps a
// null array as one null element, which holds no key and which encoding/json reads as no elements.
func enumeratedKeyPath(path string) string {
	at := strings.LastIndex(path, ".")
	container, key := path[:at], path[at+1:]
	if container == "$" {
		return "exists($." + jsonPathString(key) + ")"
	}
	held := "!exists(" + container + " ? (!exists(@." + jsonPathString(key) + ")))"
	if array, elements := strings.CutSuffix(container, "[*]"); elements {
		return "(" + array + `.type() != "array" || ` + held + ")"
	}
	return held
}

// enumeratedFieldType is the Go type of the values path names in a payload of kind: the field of
// each key, the element of each [*].
func enumeratedFieldType(kind OutboxKind, path string) reflect.Type {
	t := payloadTypeOf(kind)
	for _, part := range strings.Split(strings.TrimPrefix(path, "$."), ".") {
		name, elements := strings.CutSuffix(part, "[*]")
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		field, ok := fieldsOf(t).byName[name]
		if !ok {
			panic(fmt.Sprintf("outbox predicate: enumerated path %s of %s names %s, which %s does not declare", path, kind, name, t))
		}
		t = field
		if elements {
			for t.Kind() == reflect.Pointer {
				t = t.Elem()
			}
			t = t.Elem()
		}
	}
	return t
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
