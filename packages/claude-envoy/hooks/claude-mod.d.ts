declare module "claude-code" {
  export type ApiContentBlock = {
    type: string
    [field: string]: unknown
  }

  export type SessionVersion = {
    version: string
    base?: string
    builtAt?: string
  }

  export type SessionStartInput = {
    readonly cwd: string
    readonly isInteractive: boolean
  }

  export type SessionStartResult = {
    cwd: string
  }

  export type SessionEndReason = "clear" | "resume" | "logout" | "prompt_input_exit" | "other"

  export type SessionEndInput = {
    readonly reason: SessionEndReason
    readonly sessionId: string
  }

  export type SessionEndResult = {
    sessionId: string
  }

  export type TurnStartInput = {
    readonly text: string
    readonly turnId: string
    readonly agentId?: string
  }

  export type TurnStartResult = {
    turnId: string
  }

  export type TurnCompleteReason = "answer" | "aborted" | "refusal" | "error"

  export type TurnCompleteInput = {
    readonly answer: string
    readonly durationMs: number
    readonly isAborted: boolean
    readonly turnId: string
    readonly reason: TurnCompleteReason
    readonly agentId?: string
  }

  export type TurnCompleteResult = {
    text: string
  }

  export type TurnEffort = "low" | "medium" | "high" | "xhigh" | "max" | number

  export type TurnStepInput = {
    readonly turnId: string
    readonly index: number
    readonly model: string
    readonly effort?: TurnEffort
    readonly messageCount: number
    readonly agentId?: string
  }

  export type ChunkRef = {
    readonly ref?: number
  }

  export type TurnStepTextChunk = ChunkRef & {
    readonly kind: "text"
    readonly index: number
    readonly text: string
  }

  export type TurnStepThinkingChunk = ChunkRef & {
    readonly kind: "thinking"
    readonly index: number
    readonly text: string
  }

  export type TurnStepToolChunk = ChunkRef & {
    readonly kind: "tool"
    readonly index: number
    readonly id: string
    readonly name: string
  }

  export type TurnStepInputChunk = ChunkRef & {
    readonly kind: "input"
    readonly index: number
    readonly json: string
  }

  export type TurnStopReason =
    | "end_turn"
    | "max_tokens"
    | "stop_sequence"
    | "tool_use"
    | "pause_turn"
    | "compaction"
    | "refusal"
    | "model_context_window_exceeded"
    | null

  export type TurnStepStopChunk = ChunkRef & {
    readonly kind: "stop"
    readonly stopReason: TurnStopReason
  }

  export type TurnStepEngineChunk = {
    readonly kind: "engine"
    readonly ref: number
  }

  export type TurnStepChunk =
    | TurnStepTextChunk
    | TurnStepThinkingChunk
    | TurnStepToolChunk
    | TurnStepInputChunk
    | TurnStepStopChunk
    | TurnStepEngineChunk

  export type TurnStepResult = {
    readonly turnId: string
    readonly index: number
    readonly stopReason: TurnStopReason
  }

  export type HookStream<C, R> = AsyncGenerator<C, R> & {
    readonly result: Promise<R>
  }

  export type SessionAppendDoor =
    | "prompt"
    | "command"
    | "response"
    | "tool-result"
    | "tool-message"
    | "delivery"
    | "attachment"
    | "hook-context"
    | "note"
    | "compaction"
    | "notice"
    | "queue"

  export type SessionAppendMessage = {
    readonly type: "user" | "assistant" | "attachment" | "system"
    readonly name?: string
    readonly role?: "user" | "assistant"
    readonly isMeta?: true
    readonly content: readonly ApiContentBlock[]
  }

  export type SessionAppendOrigin = {
    readonly kind: string
    readonly name?: string
    readonly model?: string
    readonly tool?: string
    readonly event?: string
    readonly server?: string
  }

  export type SessionAppendInput = {
    readonly message: SessionAppendMessage
    readonly door: SessionAppendDoor
    readonly origin: SessionAppendOrigin
    readonly uuid: string
    readonly agentId?: string
  }

  export type SessionAppendResult =
    | { readonly message: SessionAppendMessage; readonly uuid: string; readonly deny?: undefined }
    | { readonly deny: string; readonly message?: undefined; readonly uuid?: undefined }

  export type SessionAppendArgs = {
    readonly message: {
      readonly type: "user" | "system"
      readonly content: readonly ApiContentBlock[]
    }
    readonly agentId?: string
  }

  export type PromptSubmitArgs = {
    readonly text: string
    readonly asUser?: true
    readonly wait?: boolean
  }

  export type PromptSubmitResult =
    | { readonly text: string; readonly drop?: undefined }
    | { readonly drop: string; readonly text?: undefined }

  export type PromptBox = { readonly text: string; readonly cursor: number }
  export type PromptFilled = PromptBox & { readonly isFilled: boolean }
  export type PromptSubmitInput = {
    readonly text: string
    readonly origin: { readonly kind: string }
    readonly turnId?: string
    readonly command?: unknown
    readonly attachments?: readonly unknown[]
  }

  export type CommandRunArgs = {
    readonly command: string
    readonly args?: string
  }

  export type CommandRunResult = {
    readonly text?: string
    readonly context?: readonly string[]
  }

  export type CommandRunInput = {
    readonly command: string
    readonly args: string
    readonly origin: { readonly kind: string }
  }

  export type CommandSource = "builtin" | "plugin" | "user" | "mcp"

  export type CommandInfo = {
    readonly name: string
    readonly description: string
    readonly source: CommandSource
    readonly plugin?: string
  }

  export type ConfigValue = boolean | string | number | readonly string[]

  export type ConfigKind = "boolean" | "choice" | "text" | "number"

  export type Tier = "prepend" | "user" | "append" | "builtin" | "core"

  export type Origin = {
    readonly plugin: string
    readonly tier: Tier
  }

  export type ConfigRow = {
    readonly key: string
    readonly label: string
    readonly description?: string
    readonly kind: ConfigKind
    readonly value: ConfigValue
    readonly options?: readonly string[]
    readonly provider: Origin
    readonly isLocked: boolean
  }

  export type ConfigSetArgs = {
    readonly key: string
    readonly value: ConfigValue
  }

  export type ConfigSetResult =
    | { readonly value: ConfigValue; readonly deny?: undefined }
    | { readonly deny: string; readonly value?: undefined }

  export type ModelForkRequest = {
    readonly prompt: string
  }

  export type ModelForkResult =
    | { readonly isAnswered: true; readonly text: string }
    | { readonly isAnswered: false; readonly reason: string }

  export type HttpInit = {
    method?: string
    headers?: Record<string, string>
    body?: string
    socketPath?: string
  }

  export type HttpResponse = {
    readonly status: number
    readonly ok: boolean
    readonly headers: Record<string, string>
    readonly text: string
  }

  export type SleepOptions = {
    signal?: AbortSignal
  }

  export interface EngineInterface {
    readonly session: {
      id: () => Promise<string>
      version: () => Promise<SessionVersion>
      model: () => Promise<string>
      append: (args: SessionAppendArgs) => Promise<SessionAppendResult>
      messages: (args: {
        readonly after: string
      }) => Promise<readonly { readonly uuid?: string }[] | { readonly deny: string }>
    }
    readonly turn: {
      readonly abort: (input: { readonly turnId: string }) => Promise<void>
    }
    readonly prompt: {
      submit: (input: PromptSubmitArgs) => Promise<PromptSubmitResult>
      read: () => Promise<PromptBox>
      fill: (input: PromptBox) => Promise<PromptFilled>
    }
    readonly command: {
      list: () => Promise<CommandInfo[]>
      run: (input: CommandRunArgs) => Promise<CommandRunResult>
    }
    readonly config: {
      list: () => Promise<ConfigRow[]>
      set: (input: ConfigSetArgs) => Promise<ConfigSetResult>
    }
    readonly model: {
      fork: (request: ModelForkRequest) => Promise<ModelForkResult>
    }
    readonly http: {
      fetch: (url: string, init?: HttpInit) => Promise<HttpResponse>
    }
    readonly env: {
      get: (name: string) => Promise<string | undefined>
    }
    readonly clock: {
      sleep: (ms: number, options?: SleepOptions) => Promise<void>
    }
    readonly store: {
      get: (key: string) => Promise<unknown>
      set: (key: string, value: unknown) => Promise<void>
      delete: (key: string) => Promise<void>
      keys: () => Promise<string[]>
    }
  }

  export type On = {
    (
      pattern: "session.start",
      hook: (
        $: EngineInterface,
        e: SessionStartInput,
        next: (e: SessionStartInput) => Promise<SessionStartResult>,
      ) => Promise<SessionStartResult>,
    ): void
    (
      pattern: "session.end",
      hook: (
        $: EngineInterface,
        e: SessionEndInput,
        next: (e: SessionEndInput) => Promise<SessionEndResult>,
      ) => Promise<SessionEndResult>,
    ): void
    (
      pattern: "turn.start",
      hook: (
        $: EngineInterface,
        e: TurnStartInput,
        next: (e: TurnStartInput) => Promise<TurnStartResult>,
      ) => Promise<TurnStartResult>,
    ): void
    (
      pattern: "turn.complete",
      hook: (
        $: EngineInterface,
        e: TurnCompleteInput,
        next: (e: TurnCompleteInput) => Promise<TurnCompleteResult>,
      ) => Promise<TurnCompleteResult>,
    ): void
    (
      pattern: "turn.step",
      hook: (
        $: EngineInterface,
        e: TurnStepInput,
        next: (e: TurnStepInput) => HookStream<TurnStepChunk, TurnStepResult>,
      ) => AsyncGenerator<TurnStepChunk, TurnStepResult | undefined>,
    ): void
    (
      pattern: "prompt.submit",
      hook: (
        $: EngineInterface,
        e: PromptSubmitInput,
        next: (e: PromptSubmitInput) => Promise<PromptSubmitResult>,
      ) => Promise<PromptSubmitResult>,
    ): {
      catch: (
        hook: (
          $: EngineInterface,
          e: PromptSubmitInput,
          next: ((e: PromptSubmitInput) => Promise<PromptSubmitResult>) & {
            readonly called: boolean
          },
        ) => Promise<PromptSubmitResult> | PromptSubmitResult,
      ) => void
    }
    (
      pattern: "command.run",
      hook: (
        $: EngineInterface,
        e: CommandRunInput,
        next: (e: CommandRunInput) => Promise<CommandRunResult>,
      ) => Promise<CommandRunResult>,
    ): void
    (
      pattern: "session.append",
      matcher: { readonly door: SessionAppendDoor },
      hook: SessionAppendHook,
    ): void
  }

  export type SessionAppendHook = (
    $: EngineInterface,
    e: SessionAppendInput,
    next: (e: SessionAppendInput) => Promise<SessionAppendResult>,
  ) => Promise<SessionAppendResult>
}
