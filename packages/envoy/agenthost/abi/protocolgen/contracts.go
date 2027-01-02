package main

import (
	"bytes"
	"fmt"
	"reflect"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/abi/engine"
	"github.com/sjawhar/envoy/agenthost/abi/mod"
)

type output struct {
	directory, name string
	render          func() []byte
}

func outputs() []output {
	return []output{{"engine", "engine-protocol.gen.ts", renderEngine}, {"../../../claude-envoy/hooks", "mod-protocol.gen.ts", renderMod}}
}

func renderEngine() []byte {
	m := newModule("", map[string]any{
		"ENGINE_PROTOCOL_MAJOR":                engine.ProtocolMajor,
		"ENGINE_MAX_GENERATION":                engine.MaxGeneration,
		"ENGINE_CAPABILITY_SESSION_GENERATION": engine.CapabilitySessionGeneration,
		"ENGINE_CAPABILITY_FRAME_COMMIT":       engine.CapabilityFrameCommit,
		"ENGINE_TOOL_SESSION_META":             engine.ToolSessionMeta,
	})
	define[engine.Generation](m, "Generation", atom("generation"))
	define[abi.Evidence](m, "Evidence", object(required("status", choices(abi.Applied, abi.AlreadyApplied, abi.Waiting))))
	var methods, notifications []field
	var methodNames, notificationNames []string
	for _, d := range engine.Declarations() {
		params := m.typeOf(d.Params)
		if d.Result == nil {
			notificationNames = append(notificationNames, d.Name)
			notifications = append(notifications, required(d.Name, params))
			continue
		}
		methodNames = append(methodNames, d.Name)
		methods = append(methods, required(d.Name, object(required("params", params), required("result", m.typeOf(d.Result)))))
	}
	m.constants["ENGINE_METHODS"], m.constants["ENGINE_NOTIFICATIONS"] = methodNames, notificationNames
	return m.render(func(out *bytes.Buffer) {
		fmt.Fprintf(out, "\nexport type EngineMethods = %s\n", object(methods...).typescript())
		fmt.Fprintf(out, "export type EngineNotifications = %s\n", object(notifications...).typescript())
	})
}

func renderMod() []byte {
	m := newModule("Mod", map[string]any{
		"MOD_HEALTH_MARKER":              mod.HealthMarker,
		"MOD_POLL_HOLD_MS":               mod.PollHoldMS,
		"MOD_MIN_CLAUDE_VERSION":         mod.MinClaudeVersion,
		"MOD_NOTED_ROW_CLAUDE_VERSION":   mod.NotedRowClaudeVersion,
		"MOD_TURN_PROMPT_CLAUDE_VERSION": mod.TurnPromptClaudeVersion,
		"MOD_URL_BASE":                   mod.URLBase,
		"MOD_ROUTE_HEALTH":               mod.RouteHealth,
		"MOD_ROUTE_EVENTS":               mod.RouteEvents,
		"MOD_ROUTE_RESULTS":              mod.RouteResults,
		"MOD_ROUTE_REQUESTS":             mod.RouteRequests,
		"MOD_ROUTE_ROW_ATTRIBUTION":      mod.RouteRowAttribution,
		"MOD_ROUTE_LEAVE":                mod.RouteLeave,
		"MOD_POST_CHARS_MAX":             mod.PostCharsMax,
		"MOD_SOCKET_PATH_MAX_BYTES":      mod.SocketPathMaxBytes,
		"MOD_STATUS_TAKEN":               mod.StatusTaken,
		"MOD_STATUS_UNNAMED":             mod.StatusUnnamed,
		"MOD_INSTANCE_HEADER":            mod.InstanceHeader,
		"MOD_NUMBER_HEADER":              mod.NumberHeader,
		"MOD_ANSWER_MS":                  mod.AnswerMS,
		"MOD_POLL_ANSWER_MS":             mod.PollAnswerMS,
		"MOD_EVENT_QUEUE_MAX":            mod.EventQueueMax,
		"MOD_EVENT_BUFFER":               mod.EventBuffer,
		"MOD_PLUGIN_NAME":                mod.PluginName,
		"MOD_APPEND_DOORS":               mod.AppendDoors(),
		"WITHDRAWABLE_MESSAGE_LIMIT":     mod.WithdrawableLimit,
		"HOST_STOPPED":                   mod.HostStopped,
		"RECOVERY_MARKER_PREFIX":         mod.RecoverMarkerPrefix,
	})
	m.bindings[reflect.TypeFor[mod.NoArgs]()] = atom("undefined")
	m.bindings[reflect.TypeFor[mod.True]()] = literal(true)
	doors := make([]any, 0, len(mod.AppendDoors()))
	for _, door := range mod.AppendDoors() {
		doors = append(doors, door)
	}
	define[mod.AppendDoor](m, "ModAppendDoor", choices(doors...))
	define[mod.Effort](m, "ModEffort", union(choices("low", "medium", "high", "xhigh", "max"), atom("number")))
	define[mod.StopReason](m, "ModStopReason", choices("end_turn", "max_tokens", "stop_sequence", "tool_use", "pause_turn", "compaction", "refusal", "model_context_window_exceeded", nil))
	define[mod.ConfigValue](m, "ModConfigValue", union(atom("boolean"), atom("string"), atom("number"), array(atom("string"))))
	block := object(required("type", atom("string")))
	block.open = true
	define[mod.ContentBlock](m, "ModContentBlock", block)
	m.bindings[reflect.TypeFor[mod.AppendMessage]()] = ref("ModAppendMessage")
	appendMessage := object(m.fields(reflect.TypeFor[mod.AppendMessage]())...)
	replaceField(&appendMessage, "type", choices("user", "assistant", "attachment", "system"))
	replaceField(&appendMessage, "role", choices("user", "assistant"))
	m.types["ModAppendMessage"] = appendMessage
	define[mod.StepPart](m, "ModStepPart", variants[mod.StepPart](m, "type", "text", "reasoning", "tool-call"))
	eventKinds := make([]any, 0, len(mod.EventKinds()))
	for _, kind := range mod.EventKinds() {
		eventKinds = append(eventKinds, kind)
	}
	events := m.variants(reflect.TypeFor[mod.Event](), "kind", eventKinds...)
	for index, kind := range mod.EventKinds() {
		switch kind {
		case mod.EventSessionEnd:
			replaceField(&events.choices[index], "reason", choices("clear", "resume", "logout", "prompt_input_exit", "other"))
		case mod.EventTurnComplete:
			replaceField(&events.choices[index], "stopReason", choices("answer", "aborted", "refusal", "error"))
		case mod.EventAppend:
			replaceField(&events.choices[index], "wrote", choices("message", "pointer"))
		}
	}
	define[mod.Event](m, "ModEvent", events)
	messages := variants[mod.Message](m, "kind", "person", "card", "status")
	define[mod.Message](m, "ModMessage", messages)
	m.types["ModUnreadMessage"] = union(messages.choices[:2]...)
	m.types["ModStatusMessage"] = messages.choices[2]
	rows := variants[mod.RowAttribution](m, "phase", "before-next", "before-write", "after-write")
	for index := 1; index < len(rows.choices); index++ {
		replaceField(&rows.choices[index], "door", literal(mod.DoorNote))
	}
	define[mod.RowAttribution](m, "ModRowAttribution", rows)
	define[mod.ComposerRecovery](m, "ComposerRecovery", variants[mod.ComposerRecovery](m, "kind", "prompt", "command"))
	define[mod.ComposerAdmission](m, "ComposerAdmissionResult", variants[mod.ComposerAdmission](m, "kind", "prompt", "command", "refused"))
	define[mod.ForkResult](m, "ModForkResult", variants[mod.ForkResult](m, "isAnswered", true, false))
	define[mod.TakeBackResult](m, "ModTakeBackResult", object(required("end", choices("withdrawn", "seen", "not-known"))))
	define[mod.EffortParams](m, "ModEffortParams", object(required("effort", union(ref("ModEffort"), literal(nil)))))
	define[mod.ConfigSetResult](m, "ModConfigSetResult", union(
		object(required("value", ref("ModConfigValue")), optional("deny", atom("undefined"))),
		object(required("deny", atom("string"))),
	))
	define[mod.SessionMessageResult](m, "ModSessionMessageResult", union(
		object(required("as", literal("row")), required("uuid", atom("string")), optional("waits", literal(true)), optional("deny", atom("undefined"))),
		object(required("as", literal("prompt")), optional("waits", literal(true)), optional("mayBeSeen", literal(true)), optional("uuid", atom("undefined")), optional("deny", atom("undefined"))),
		object(required("deny", atom("string")), required("as", choices("row", "prompt")), optional("uuid", atom("undefined")), optional("withdrawn", literal(true))),
	))
	commandInfo := object(m.fields(reflect.TypeFor[mod.CommandInfo]())...)
	replaceField(&commandInfo, "source", choices("builtin", "plugin", "user", "mcp"))
	define[mod.CommandInfo](m, "ModCommandInfo", commandInfo)
	configRow := object(m.fields(reflect.TypeFor[mod.ConfigRow]())...)
	replaceField(&configRow, "kind", choices("boolean", "choice", "text", "number"))
	define[mod.ConfigRow](m, "ModConfigRow", configRow)
	arguments, results := modCalls(m)
	for _, route := range []reflect.Type{
		reflect.TypeFor[mod.HealthBody](), reflect.TypeFor[mod.EventsBody](), reflect.TypeFor[mod.ResultsBody](),
		reflect.TypeFor[mod.RowAttributionAnswer](), reflect.TypeFor[mod.RequestsBody](), reflect.TypeFor[mod.LeaveBody](), reflect.TypeFor[mod.AckBody](),
	} {
		m.typeOf(route)
	}
	return m.render(func(out *bytes.Buffer) {
		fmt.Fprintf(out, "\nexport type ModCallArguments = %s\n", object(arguments...).typescript())
		fmt.Fprintf(out, "export type ModCallResults = %s\n", object(results...).typescript())
		fmt.Fprintln(out, "export type ModCallName = keyof ModCallArguments")
		fmt.Fprintln(out, "export type ComposerRecoveryResult = Exclude<ComposerAdmissionResult, { readonly kind: \"command\" }> | { readonly kind: \"command\"; readonly output: ModCommandResult }")
	})
}

func modCalls(m *module) (arguments, results []field) {
	var requests, resultValues []shape
	for _, call := range mod.Declarations() {
		params, result := m.typeOf(call.Params), m.typeOf(call.Result)
		arguments = append(arguments, required(call.Name, params))
		results = append(results, required(call.Name, result))
		resultValues = append(resultValues, result)
		args := field{"args", params, call.Params == reflect.TypeFor[mod.NoArgs]()}
		requests = append(requests, object(required("id", atom("string")), required("call", literal(call.Name)), args))
	}
	define[mod.Request](m, "ModRequest", union(requests...))
	m.types["ModResultValue"] = union(resultValues...)
	responses := variants[mod.Result](m, "ok", true, false)
	replaceField(&responses.choices[0], "value", ref("ModResultValue"))
	define[mod.Result](m, "ModResult", responses)
	return arguments, results
}

func variants[T any](m *module, discriminator string, values ...any) shape {
	return m.variants(reflect.TypeFor[T](), discriminator, values...)
}

func choices(values ...any) shape {
	members := make([]shape, 0, len(values))
	for _, value := range values {
		members = append(members, literal(value))
	}
	return union(members...)
}

func replaceField(object *shape, name string, value shape) {
	for i := range object.fields {
		if object.fields[i].name == name {
			object.fields[i].typeOf = value
			return
		}
	}
	panic("no Go field corresponding to " + name)
}
