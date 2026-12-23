import {
  AGENT_STREAM_LIMITS,
  type AgentStreamCommand,
  type AgentStreamDeliveredMessage,
  type AgentStreamToolResultView,
  agentStreamCardOrigin,
  capAgentStreamText,
  isTypableCommandName,
  PICTURE_PLACEHOLDER,
} from "@legion/contracts"
import {
  type AgentStreamEvent,
  type AgentStreamHostImage,
  type AgentStreamSettingsState,
  agentStreamCard,
  modelReference,
} from "@legion/pi-shared/agent-stream"
import {
  MOD_PLUGIN_NAME,
  MOD_PLUGIN_PROMPT_FRAME,
  type ModAppendMessage,
  type ModAppendOrigin,
  type ModCommandInfo,
  type ModConfigRow,
  type ModContentBlock,
  type ModEffort,
  type ModEvent,
} from "../hooks/mod-protocol"
import {
  claudeBashCommandLine,
  claudeBashOutput,
  claudeCommandOutput,
  claudeEchoedCommandLine,
  claudeMidTurnMessage,
  claudePictureNotes,
  claudeRowText,
  isCommandBookkeeping,
} from "./claude-rows"
import {
  type ClaudeNoticeChildren,
  deliveredTaskNotification,
  TASK_NOTIFICATION_ORIGIN,
  taskNotificationEvent,
} from "./claude-task-notifications"
import { claudeImages } from "./claude-tool-kinds"
import { isPrivateAttachment, isSupplementalAttachment } from "./claude-transcript-events"
import { isPaneInput, type PaneRowSender, paneCardText } from "./legion-inbox"

export const CLAUDE_PROVIDER = "anthropic"

export const CLAUDE_THINKING_HIDDEN =
  "Claude Code hides what the model thought here: it sends the thinking text only when the terminal session turns on the showThinkingSummaries setting."

export const CLAUDE_EFFORT_LEVELS = [
  "low",
  "medium",
  "high",
  "xhigh",
  "max",
] as const satisfies readonly ModEffort[]

export interface ClaudeStreamPart {
  readonly type: string
  readonly text?: string
  readonly thinking?: string
  readonly id?: string
  readonly name?: string
  readonly arguments?: unknown
  // Claude Code writes each block of a response as a row of its own and runs a call once its row
  // is written, so the calls of one response start at times of their own.
  readonly startedAt?: number
}

export interface ClaudeStreamMessage {
  readonly role: "assistant" | "user" | "toolResult"
  readonly timestamp: number | undefined
  readonly streamId?: string
  readonly content: string | readonly ClaudeStreamPart[]
  readonly provider?: string
  readonly model?: string
  readonly tag?: string
  readonly delivered?: AgentStreamDeliveredMessage
  readonly toolCallId?: string
  readonly toolName?: string
  readonly isError?: boolean
  readonly resultView?: AgentStreamToolResultView
  readonly images?: readonly AgentStreamHostImage[]
}

export type StreamInput = ClaudeStreamMessage | AgentStreamEvent

export function claudeStepStreamId(stepId: string): string {
  return `a:${stepId}`
}

export function claudeResponseStreamId(messageId: string): string {
  return `a:native:${messageId}`
}

export function claudeRowStreamId(role: "assistant" | "user", uuid: string): string {
  return `${role === "user" ? "u" : "a"}:${uuid}`
}

type AppendEvent = Extract<ModEvent, { kind: "append" }>

export type ClaudeRowSender =
  | { readonly role: "user" }
  | { readonly role: "event"; readonly origin: string }

export interface ClaudeRowIdentity {
  readonly uuid: string
  readonly at: number
  readonly stepId?: string
  readonly visible?: boolean
  readonly card?: true
  readonly dispatchMessageId?: string
  readonly place?: number
  readonly slot?: true
  readonly sender?: ClaudeRowSender
}

interface ObservedEffort {
  readonly model: string
  readonly effort: ModEffort | undefined
}

export interface ClaudeAgentStreamDeps {
  readonly now: () => number
  readonly record: (
    subject: string,
    message: StreamInput,
    streaming: boolean,
    dispatchMessageId: string | undefined,
    source: Extract<ModEvent, { kind: "append" | "step" }>,
  ) => boolean | undefined
  readonly noteRow?: (identity: ClaudeRowIdentity) => void
  readonly isPane: boolean
  readonly tagFor?: (row: string) => string | undefined
  readonly runsCommandRow?: (row: string) => boolean
  readonly runsUnreadPrompt?: (row: string) => boolean
  readonly appendedRow?: (row: string) => boolean
  readonly paneSender?: (row: string) => PaneRowSender
  readonly noticeChildren?: ClaudeNoticeChildren
}

export interface ClaudeAgentStream {
  readonly record: (subject: string, event: ModEvent, paneCard?: string) => void
  readonly appendMessages: (
    event: AppendEvent,
    at: number | undefined,
    mode?: "metadata",
    claimedCard?: string,
    dispatchMessageId?: string,
    sender?: ClaudeRowSender,
  ) => Iterable<StreamInput>
  readonly canShowNativeAppend: (
    uuid: string,
    door: AppendEvent["door"],
    visible: boolean | undefined,
  ) => boolean
  readonly settings: (
    model: string | undefined,
    rows: readonly ModConfigRow[] | undefined,
  ) => AgentStreamSettingsState
  readonly pickedEffort: (effort: ModEffort) => void
  readonly reset: () => void
}

export function partOf(block: ModContentBlock): ClaudeStreamPart {
  const text = block["text"]
  if (block.type === "text" && typeof text === "string") {
    return { type: "text", text: claudeMidTurnMessage(text) ?? text }
  }
  const thinking = block["thinking"]
  if (block.type === "thinking" && typeof thinking === "string") {
    return { type: "thinking", thinking }
  }
  const id = block["id"]
  if (block.type === "tool_use" && typeof id === "string") {
    const name = block["name"]
    return {
      arguments: block["input"],
      id,
      name: typeof name === "string" ? name : "tool",
      type: "toolCall",
    }
  }
  return { type: block.type }
}

export function claudeCallPart(
  block: ModContentBlock,
  startedAt: number | undefined,
): ClaudeStreamPart {
  return { ...partOf(block), ...(startedAt === undefined ? {} : { startedAt }) }
}

function shows(part: ClaudeStreamPart): boolean {
  if (part.type === "text") return part.text !== ""
  if (part.type === "thinking") return part.thinking !== ""
  return true
}

function roleOf(message: ModAppendMessage): "assistant" | "user" {
  if (message.role !== undefined) return message.role
  return message.type === "assistant" ? "assistant" : "user"
}

function isPersonOrigin(origin: ModAppendOrigin): boolean {
  return (
    origin.kind === "user" ||
    origin.kind === "composer" ||
    (origin.kind === "plugin" && origin.asUser === true)
  )
}

export function isEngineAttachment(event: AppendEvent): boolean {
  return event.origin.kind === "engine" && event.message.type === "attachment"
}

const CARD_HEAD = "envoy:\n"

export function writtenCardText(content: readonly ModContentBlock[]): string | undefined {
  const [block] = content
  const text = block?.["text"]
  if (content.length !== 1 || block?.type !== "text" || typeof text !== "string") return undefined
  const card = text.startsWith(MOD_PLUGIN_PROMPT_FRAME)
    ? text.slice(MOD_PLUGIN_PROMPT_FRAME.length)
    : text
  return card.startsWith(CARD_HEAD) ? card : undefined
}

function contextOrigin(origin: ModAppendOrigin): string | undefined {
  switch (origin.kind) {
    case "engine":
      return "Claude Code"
    case "plugin":
      return origin.name ? `Claude Code plugin ${origin.name}` : "Claude Code plugin"
    case "model":
      return origin.model ? `Claude Code model ${origin.model}` : "Claude Code model"
    case "peer":
      return "Claude Code peer session"
    case "tool":
      return origin.tool ? `Claude Code tool ${origin.tool}` : "Claude Code tool"
    case "hook":
      return origin.event ? `Claude Code ${origin.event} hook` : "Claude Code hook"
    case "channel":
      return origin.server ? `Claude Code channel ${origin.server}` : "Claude Code channel"
    default:
      return undefined
  }
}

function eventText(blocks: readonly ModContentBlock[], firstText?: string): string {
  let content = ""
  let replacement = firstText
  for (const block of blocks) {
    const text =
      block.type === "text"
        ? (replacement ?? block["text"])
        : block.type === "image"
          ? PICTURE_PLACEHOLDER
          : undefined
    if (block.type === "text") replacement = undefined
    if (typeof text !== "string" || text === "") continue
    if (content !== "") content += "\n"
    content += text
  }
  return content
}

function cardEvent(blocks: readonly ModContentBlock[], prompt: boolean, claimedCard?: string) {
  if (claimedCard?.startsWith("envoy:\n  notice: ")) {
    return { origin: agentStreamCardOrigin(undefined), content: claimedCard }
  }
  const text = claimedCard ?? blocks.find((block) => block.type === "text")?.["text"]
  const raw =
    typeof text === "string"
      ? prompt && text.startsWith(MOD_PLUGIN_PROMPT_FRAME)
        ? text.slice(MOD_PLUGIN_PROMPT_FRAME.length)
        : text
      : undefined
  const projected = raw === undefined ? undefined : agentStreamCard(raw)
  const shown = projected === undefined ? undefined : (projected.words ?? raw)
  return {
    origin: agentStreamCardOrigin(projected?.from),
    content: claimedCard === undefined ? eventText(blocks, shown) : (shown ?? claimedCard),
  }
}

function fromSender(message: StreamInput, sender: ClaudeRowSender, uuid: string): StreamInput {
  if (message.role === "event") {
    if (sender.role === "event") {
      return message.origin === sender.origin ? message : { ...message, origin: sender.origin }
    }
    return {
      content: typeof message.content === "string" ? message.content : "",
      role: "user",
      streamId: claudeRowStreamId("user", uuid),
      tag: uuid,
      timestamp: message.timestamp,
    }
  }
  if (message.role !== "user" || sender.role === "user") return message
  const { delivered } = message
  return {
    content:
      delivered === undefined
        ? message.content
        : [delivered.body, ...delivered.notes].map((text) => ({ text, type: "text" })),
    id: uuid,
    origin: sender.origin,
    role: "event",
    timestamp: message.timestamp,
  }
}

const TERMINAL_SEQUENCE =
  // biome-ignore lint/suspicious/noControlCharactersInRegex: ESC and BEL are bytes it matches.
  /(?:\u001b\[|\u009b)[0-?]*[ -/]*[@-~]|(?:\u001b[\]PX^_]|[\u0090\u0098\u009d-\u009f])[^\u0007\u001b\u0090\u0098\u009c-\u009f]*(?:\u0007|\u001b\\|\u009c)|\u001b[ -/]*[0-~]/g

// biome-ignore lint/suspicious/noControlCharactersInRegex: control bytes are what it matches.
const CONTROL_BYTE = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/g

const TERMINAL_PASSES_MAX = 8

function withoutTerminalCodes(text: string): string {
  let words = text
  for (let pass = 0; pass < TERMINAL_PASSES_MAX; pass += 1) {
    const next = words.replace(TERMINAL_SEQUENCE, "")
    if (next === words) break
    words = next
  }
  return words.replace(CONTROL_BYTE, "")
}

function commandPrinted(
  content: readonly ModContentBlock[],
): { readonly origin: string; readonly words: string } | undefined {
  const bash = claudeBashOutput(content)
  const printed = bash ?? claudeCommandOutput(content)
  if (printed === undefined) return undefined
  return {
    origin: bash === undefined ? "Claude Code command output" : "Claude Code bash output",
    words: withoutTerminalCodes(printed).trim(),
  }
}

const PANE_SEEDED_COMMAND = "/rename"

function isPaneSeededRename(line: string): boolean {
  return line === PANE_SEEDED_COMMAND || line.startsWith(`${PANE_SEEDED_COMMAND} `)
}

export const PANE_SENDER_NOT_RECORDED =
  "sender not recorded: Claude Code, Legion, a person, another session, Dispatch, a notice or a program the session runs"

export const PANE_SENDER_LEGION = "Legion"

function callArguments(args: string): unknown {
  if (args === "") return undefined
  try {
    return JSON.parse(args)
  } catch {
    return args
  }
}

export function listedModels(rows: readonly ModConfigRow[]): string[] {
  const row = rows.find((candidate) => candidate.key === "model")
  const options = row?.options ?? []
  return options.flatMap((option) => modelReference(CLAUDE_PROVIDER, option) ?? [])
}

export function claudeAgentStreamCommands(
  commands: readonly ModCommandInfo[],
): AgentStreamCommand[] {
  const listed: AgentStreamCommand[] = []
  for (const command of commands) {
    const name = command.name.startsWith("/") ? command.name.slice(1) : command.name
    if (!isTypableCommandName(name)) continue
    listed.push({
      name,
      source:
        command.source === "builtin"
          ? "builtin"
          : command.source === "plugin"
            ? "extension"
            : "prompt",
      ...(command.description === "" ? {} : { description: command.description }),
    })
  }
  return listed
}

export function createClaudeAgentStream(deps: ClaudeAgentStreamDeps): ClaudeAgentStream {
  const { isPane, record, now } = deps
  const steps = new Map<string, { readonly timestamp: number; readonly streamId: string }>()
  let allocated = 0
  let activeStep: { readonly at: number; readonly id: string; readonly turnId: string } | undefined
  let observed: ObservedEffort | undefined
  let picked: ModEffort | undefined

  const positionFor = (event: Extract<ModEvent, { kind: "step" }>) => {
    const key = `${event.turnId}:${event.index}`
    const kept = steps.get(key)
    if (kept !== undefined) return kept
    const sourceTime = event.at !== undefined && Number.isFinite(event.at)
    if (!sourceTime) allocated = Math.max(now(), allocated + 1)
    const position = {
      streamId: claudeStepStreamId(key),
      timestamp: sourceTime ? event.at : allocated,
    }
    steps.set(key, position)
    return position
  }

  const recordStep = (subject: string, event: Extract<ModEvent, { kind: "step" }>): void => {
    if (event.effort !== picked) picked = undefined
    observed = { model: event.model, effort: event.effort }
    const content: ClaudeStreamPart[] = []
    let hiddenThinkingShown = false
    for (const part of event.parts) {
      if (part.type === "text") {
        content.push({ text: part.text, type: "text" })
      } else if (part.type === "reasoning") {
        if (part.text !== "") {
          content.push({ thinking: part.text, type: "thinking" })
        } else if (!hiddenThinkingShown) {
          hiddenThinkingShown = true
          content.push({ thinking: CLAUDE_THINKING_HIDDEN, type: "thinking" })
        }
      } else {
        content.push({
          arguments: callArguments(part.args),
          id: part.id,
          name: part.name,
          type: "toolCall",
        })
      }
    }
    const position = positionFor(event)
    const id = `${event.turnId}:${event.index}`
    const at = position.timestamp
    const accepted = record(
      subject,
      {
        content,
        model: event.model,
        provider: CLAUDE_PROVIDER,
        role: "assistant",
        ...position,
      },
      !event.done,
      undefined,
      event,
    )
    if (event.done) {
      if (activeStep?.id === id) activeStep = undefined
    } else if (accepted !== false) {
      activeStep = { at, id, turnId: event.turnId }
    }
  }

  const appendVisibility = (
    uuid: string,
    door: AppendEvent["door"],
    visible?: boolean,
  ): "claimed" | "visible" | undefined => {
    if (
      (door === "prompt" && deps.runsUnreadPrompt?.(uuid) === true) ||
      (door === "command" && deps.runsCommandRow?.(uuid) === true)
    ) {
      return "claimed"
    }
    return visible === false ? undefined : "visible"
  }

  function* appendMessages(
    event: AppendEvent,
    at: number | undefined,
    mode?: "metadata",
    claimedCard?: string,
    dispatchMessageId?: string,
    sender?: ClaudeRowSender,
  ): Iterable<StreamInput> {
    for (const message of projectAppend(
      event,
      at,
      mode,
      claimedCard,
      dispatchMessageId,
      sender !== undefined,
    )) {
      yield sender === undefined ? message : fromSender(message, sender, event.uuid)
    }
  }

  function* projectAppend(
    event: AppendEvent,
    at: number | undefined,
    mode: "metadata" | undefined,
    claimedCard: string | undefined,
    dispatchMessageId: string | undefined,
    recorded: boolean,
  ): Iterable<StreamInput> {
    const { door, message, origin, uuid } = event
    if (door === "response") return
    const timestamp = at
    const row = (
      role: "assistant" | "user",
      content: readonly ClaudeStreamPart[],
    ): ClaudeStreamMessage => {
      const images =
        role === "user" ? claudeImages({ uuid }, undefined, message.content) : undefined
      return {
        content,
        role,
        tag: uuid,
        timestamp,
        streamId: claudeRowStreamId(role, uuid),
        ...(images === undefined ? {} : { images }),
      }
    }
    if (
      message.name === "prompt_snapshot" ||
      message.name === "command_permissions" ||
      message.name === "system_prompt" ||
      message.name === "task_notification" ||
      message.name === "turn_duration" ||
      message.name === "stop_hook_summary" ||
      message.name === "hook_success" ||
      message.name === "hook_non_blocking_error" ||
      message.name === "deferred_tools_record" ||
      message.name === "compact_boundary" ||
      message.name === "microcompact_boundary" ||
      (message.type === "attachment" && isPrivateAttachment(message.name)) ||
      isSupplementalAttachment(message.name)
    ) {
      return
    }
    const dispatchId = dispatchMessageId ?? deps.tagFor?.(uuid)
    const pictureSizes =
      message.isMeta === true && dispatchId === undefined
        ? claudePictureNotes(message.content)
        : undefined
    if (pictureSizes !== undefined) {
      if (pictureSizes === "") return
      yield {
        content:
          mode === "metadata"
            ? ""
            : capAgentStreamText(pictureSizes, AGENT_STREAM_LIMITS.partChars),
        id: uuid,
        origin: "Claude Code",
        role: "event",
        timestamp,
      }
      return
    }
    const claimed = deps.appendedRow?.(uuid) === true
    const foreignMeta = message.isMeta === true && !claimed && !recorded
    const personOrigin = isPersonOrigin(origin)
    if (door === "prompt" && isPane && isPaneSeededRename(claudeRowText(message.content))) return
    if (door === "tool-result") {
      if (foreignMeta) return
      for (const block of message.content) {
        const toolCallId = block["tool_use_id"]
        if (typeof toolCallId !== "string") continue
        const images = claudeImages({ uuid }, toolCallId, block["content"])
        yield {
          content: mode === "metadata" ? "" : claudeRowText(block["content"]),
          isError: block["is_error"] === true,
          role: "toolResult",
          timestamp: at,
          toolCallId,
          ...(origin.tool === undefined ? {} : { toolName: origin.tool }),
          ...(images === undefined ? {} : { images }),
        }
      }
      return
    }
    if (dispatchId === undefined) {
      if (origin.kind === TASK_NOTIFICATION_ORIGIN) return
      const notification = deliveredTaskNotification(
        door,
        isPersonOrigin(origin) || (origin.kind !== "engine" && contextOrigin(origin) !== undefined),
        message.content,
      )
      if (notification?.bare === true && door === "delivery" && origin.kind === "engine") return
      if (notification !== undefined) {
        const projected = taskNotificationEvent(
          uuid,
          timestamp,
          notification.text,
          deps.noticeChildren,
        )
        yield mode === "metadata" && projected.content !== undefined
          ? { ...projected, content: "" }
          : projected
        return
      }
      if (isEngineAttachment(event)) {
        if (isCommandBookkeeping(message.content) || eventText(message.content) === "") return
        yield { id: uuid, origin: "Claude Code", role: "event", timestamp }
        return
      }
    }
    if (door === "command") {
      if (foreignMeta) return
      if (dispatchId !== undefined) {
        const content = message.content.map(partOf)
        if (content.some(shows)) yield row("user", content)
        return
      }
      if (!personOrigin && event.submitted !== true) {
        const typed = claudeBashCommandLine(message.content)
        if (typed !== undefined) {
          const content = message.content.map(
            (block, index): ClaudeStreamPart =>
              index === typed.at ? { text: typed.line, type: "text" } : partOf(block),
          )
          yield row("user", content)
          return
        }
        const printed = commandPrinted(message.content)
        if (printed !== undefined) {
          if (printed.words === "") return
          yield {
            content:
              mode === "metadata"
                ? ""
                : capAgentStreamText(printed.words, AGENT_STREAM_LIMITS.partChars),
            id: uuid,
            origin: printed.origin,
            role: "event",
            timestamp,
          }
          return
        }
        const line = claudeEchoedCommandLine(message.content)
        if (line !== undefined) {
          if (isPane && isPaneSeededRename(line)) return
          yield row("user", [{ text: line, type: "text" }])
          return
        }
        if (isCommandBookkeeping(message.content)) return
      }
    }
    const delivered =
      claimedCard !== undefined && dispatchId !== undefined && !personOrigin
        ? agentStreamCard(claimedCard)?.message
        : undefined
    if (delivered !== undefined) {
      yield { ...row("user", []), delivered }
      return
    }
    const person =
      personOrigin ||
      event.person === true ||
      (claimed && claimedCard === undefined && dispatchId !== undefined)
    if (!person) {
      const contextDoor =
        door === "note" || door === "tool-message" || door === "delivery" || door === "notice"
      const paneSender =
        isPane &&
        !claimed &&
        claimedCard === undefined &&
        dispatchId === undefined &&
        isPaneInput(event)
          ? (deps.paneSender?.(uuid) ?? { kind: "unrecorded" })
          : undefined
      const recordedCard =
        paneSender?.kind === "card"
          ? (paneCardText(message.content) ?? eventText(message.content))
          : claimedCard
      const card =
        claimed ||
        recordedCard !== undefined ||
        (door === "prompt" && origin.kind === "plugin" && origin.name === MOD_PLUGIN_NAME)
      const paneOrigin =
        paneSender?.kind === "unrecorded"
          ? PANE_SENDER_NOT_RECORDED
          : paneSender?.kind === "bridge" || paneSender?.kind === "reminder"
            ? PANE_SENDER_LEGION
            : undefined
      const source = paneOrigin ?? contextOrigin(origin)
      if (card || contextDoor || source !== undefined) {
        if (!card && paneOrigin === undefined && isCommandBookkeeping(message.content)) return
        const projectedCard = card
          ? cardEvent(message.content, door === "prompt", recordedCard)
          : undefined
        const content = projectedCard?.content ?? eventText(message.content)
        if (content === "") return
        const projected: AgentStreamEvent = {
          content,
          id: uuid,
          origin: projectedCard?.origin ?? source ?? "Claude Code",
          role: "event",
          timestamp,
        }
        yield projected
        return
      }
      if (foreignMeta) return
    }
    const content = message.content.map(partOf)
    if (!content.some(shows)) return
    yield row(roleOf(message), content)
  }

  const recordAppend = (subject: string, event: AppendEvent, paneCard?: string): void => {
    const { uuid } = event
    if (event.door === "response") {
      if (activeStep !== undefined && event.origin.kind === "model") {
        deps.noteRow?.({ at: activeStep.at, stepId: activeStep.id, uuid })
      }
      return
    }
    const sourceTime = event.at !== undefined && Number.isFinite(event.at)
    const at = sourceTime ? event.at : Math.max(now(), allocated + 1)
    if (appendVisibility(uuid, event.door) === "claimed") {
      deps.noteRow?.({ at, uuid, visible: false })
      return
    }
    const claimedCard =
      paneCard ??
      (event.dispatchMessageId !== undefined &&
      event.person !== true &&
      deps.appendedRow?.(uuid) === true &&
      !isPersonOrigin(event.origin)
        ? writtenCardText(event.message.content)
        : undefined)
    const tag = deps.tagFor?.(uuid)
    let visible = false
    let drawnAs: string | undefined
    let sender: ClaudeRowSender | undefined
    for (const message of appendMessages(event, at, undefined, claimedCard, tag)) {
      visible = true
      if (!sourceTime) allocated = at
      const dispatchMessageId = message.role === "user" ? tag : undefined
      drawnAs ??= dispatchMessageId
      sender ??=
        message.role === "user"
          ? { role: "user" }
          : message.role === "event"
            ? { origin: message.origin, role: "event" }
            : undefined
      record(subject, message, false, dispatchMessageId, event)
    }
    if (visible) {
      deps.noteRow?.({
        at,
        uuid,
        visible,
        ...(claimedCard !== undefined && { card: true }),
        ...(drawnAs !== undefined && { dispatchMessageId: drawnAs }),
        ...(sender !== undefined && { sender }),
      })
    }
  }

  return {
    appendMessages,
    canShowNativeAppend: (uuid, door, visible) =>
      appendVisibility(uuid, door, visible) === "visible",
    record(subject, event, paneCard): void {
      if (event.kind === "step") recordStep(subject, event)
      else if (event.kind === "append") recordAppend(subject, event, paneCard)
      else if (
        event.kind === "turn-start" ||
        (event.kind === "turn-complete" && activeStep?.turnId === event.turnId)
      ) {
        activeStep = undefined
      }
    },
    pickedEffort(effort: ModEffort): void {
      picked = effort
    },
    settings(
      model: string | undefined,
      rows: readonly ModConfigRow[] | undefined,
    ): AgentStreamSettingsState {
      if (rows === undefined) return { reported: false }
      const reference = modelReference(CLAUDE_PROVIDER, model)
      return {
        models: listedModels(rows),
        reported: true,
        thinking:
          picked !== undefined
            ? { level: String(picked), levels: CLAUDE_EFFORT_LEVELS }
            : observed !== undefined && observed.model === model
              ? observed.effort === undefined
                ? null
                : { level: String(observed.effort), levels: CLAUDE_EFFORT_LEVELS }
              : { level: null, levels: CLAUDE_EFFORT_LEVELS },
        ...(reference === undefined ? {} : { model: reference }),
      }
    },
    reset(): void {
      steps.clear()
      allocated = 0
      activeStep = undefined
      observed = undefined
      picked = undefined
    },
  }
}
