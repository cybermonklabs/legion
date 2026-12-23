import { until } from "@legion/test-fixtures/wait"
import {
  MOD_ROUTE_EVENTS,
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  MOD_URL_BASE,
  type ModCallArguments,
  type ModCallName,
  type ModCallResults,
  type ModEvent,
  type ModRequest,
  type ModResultValue,
} from "../hooks/mod-protocol"

export interface ModCall {
  readonly call: ModCallName
  readonly args: ModCallArguments[ModCallName]
}

export type ModAnswers = {
  [N in ModCallName]?: (args: ModCallArguments[N]) => ModCallResults[N] | Promise<ModCallResults[N]>
}

export interface FakeMod {
  readonly calls: readonly ModCall[]
  madeOf<N extends ModCallName>(call: N): readonly ModCallArguments[N][]
  send(event: ModEvent): Promise<void>
  stop(): Promise<void>
}

let prompts = 0

function promptRow(
  args: ModCallArguments["session.message"],
): Extract<ModEvent, { kind: "append" }> {
  prompts += 1
  const asUser = args.message.kind === "person"
  const text = asUser
    ? args.message.text
    : `The claude-envoy plugin sent a message:\n${args.message.text}`
  return {
    door: "prompt",
    kind: "append",
    message: { content: [{ text, type: "text" }], role: "user", type: "user" },
    origin: { kind: "plugin", name: "claude-envoy", ...(asUser ? { asUser: true } : {}) },
    uuid: `prompt-row-${prompts}`,
    wrote: "message",
  }
}

export interface PendingAnswer {
  readonly answer: () => Promise<ModCallResults["session.message"]>
  readonly settle: (result: ModCallResults["session.message"]) => void
  readonly lose: () => void
}

export function pendingAnswer(): PendingAnswer {
  const answered = Promise.withResolvers<ModCallResults["session.message"]>()
  void answered.promise.catch(() => undefined)
  return {
    answer: () => answered.promise,
    settle: answered.resolve,
    lose: () => answered.reject(new Error("the mod's answer was lost")),
  }
}

export async function startFakeMod(
  socketPath: string,
  options: {
    readonly sessionId: string
    readonly answers?: ModAnswers
    readonly hello?: boolean
    readonly exited?: Promise<unknown>
    readonly wrote?: () => string
    readonly signal?: AbortSignal
  },
): Promise<FakeMod> {
  const calls: ModCall[] = []
  let stopped = false
  const pollEnded = (): boolean => stopped || options.signal?.aborted === true

  const post = async (route: string, body: unknown, signal?: AbortSignal): Promise<unknown> => {
    const answer = await fetch(`${MOD_URL_BASE}${route}`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify(body),
      unix: socketPath,
      ...(signal === undefined ? {} : { signal }),
    })
    return answer.json()
  }

  const answerOf = async (request: ModRequest): Promise<ModResultValue> => {
    const answers = options.answers ?? {}
    switch (request.call) {
      case "session.message": {
        const own = answers["session.message"]
        if (own !== undefined) return await own(request.args)
        await send(promptRow(request.args))
        return { as: "prompt" }
      }
      case "command.run": {
        const own = answers["command.run"]
        return own === undefined ? { text: "" } : await own(request.args)
      }
      case "model.fork": {
        const own = answers["model.fork"]
        return own === undefined ? { isAnswered: true, text: "" } : await own(request.args)
      }
      case "config.set": {
        const own = answers["config.set"]
        return own === undefined ? { value: request.args.value } : await own(request.args)
      }
      case "session.model": {
        const own = answers["session.model"]
        return own === undefined ? "claude-sonnet-4-5" : await own(request.args)
      }
      case "config.list": {
        const own = answers["config.list"]
        return own === undefined ? [] : await own(request.args)
      }
      case "command.list": {
        const own = answers["command.list"]
        return own === undefined ? [] : await own(request.args)
      }
      case "session.state":
        return (
          (await answers["session.state"]?.(request.args)) ?? {
            interactive: false,
            idle: true,
            unread: [],
          }
        )
      case "session.withdraw":
        return (await answers["session.withdraw"]?.(request.args)) ?? { armed: false }
      case "session.withdraw-cancel":
        return (await answers["session.withdraw-cancel"]?.(request.args)) ?? { cancelled: false }
      case "composer.prepare":
        return (await answers["composer.prepare"]?.(request.args)) ?? { deny: "not interactive" }
      case "composer.ready":
        return (await answers["composer.ready"]?.(request.args)) ?? { ready: false }
      case "composer.finish":
        return (
          (await answers["composer.finish"]?.(request.args)) ?? {
            kind: "refused",
            reason: "not interactive",
          }
        )
      case "composer.run": {
        const own = answers["composer.run"]
        if (own === undefined) throw new Error("not interactive")
        return await own(request.args)
      }
      case "set-effort": {
        const own = answers["set-effort"]
        return own === undefined ? { effort: request.args.effort } : await own(request.args)
      }
    }
  }

  const poll = async (): Promise<void> => {
    while (!pollEnded()) {
      let requests: readonly ModRequest[] = []
      try {
        const body = (await post(MOD_ROUTE_REQUESTS, {})) as { requests?: readonly ModRequest[] }
        requests = body.requests ?? []
      } catch {
        return
      }
      for (const request of requests) {
        if (pollEnded()) return
        calls.push({ call: request.call, args: request.args })
        try {
          const value = await answerOf(request)
          if (pollEnded()) return
          await post(MOD_ROUTE_RESULTS, { results: [{ id: request.id, ok: true, value }] })
        } catch (error) {
          if (pollEnded()) return
          await post(MOD_ROUTE_RESULTS, {
            results: [{ id: request.id, ok: false, error: String(error) }],
          }).catch(() => undefined)
        }
      }
    }
  }

  const send = async (event: ModEvent, signal?: AbortSignal): Promise<void> => {
    await post(MOD_ROUTE_EVENTS, { events: [event] }, signal)
  }

  const abortOnExit = (controller: AbortController, before: string, during: string): void => {
    void options.exited?.then(
      (code) => {
        const output = options.wrote === undefined ? "" : `; it wrote: ${options.wrote()}`
        controller.abort(new Error(`the server exited (${String(code)}) before ${before}${output}`))
      },
      (error: unknown) => {
        controller.abort(new Error(`could not read the server's exit ${during}`, { cause: error }))
      },
    )
  }

  const sendUntilExit = async (event: ModEvent): Promise<void> => {
    const exit = new AbortController()
    abortOnExit(
      exit,
      `it took the mod's ${event.kind} event`,
      `while the mod sent its ${event.kind} event`,
    )
    await send(event, exit.signal)
  }

  if (options.hello !== false) {
    const probe = new AbortController()
    const signal =
      options.signal === undefined ? probe.signal : AbortSignal.any([options.signal, probe.signal])
    abortOnExit(probe, "its mod socket answered", "while probing its mod socket")
    try {
      await until("the server's mod socket to answer the mod's hello", async () => {
        signal.throwIfAborted()
        try {
          await send(
            {
              kind: "hello",
              sessionId: options.sessionId,
              claudeVersion: "2.1.310",
              interactive: true,
            },
            signal,
          )
        } catch {
          signal.throwIfAborted()
          return false
        }
        signal.throwIfAborted()
        return true
      })
    } finally {
      probe.abort()
    }
  }
  void poll()

  return {
    calls,
    madeOf: <N extends ModCallName>(call: N): readonly ModCallArguments[N][] =>
      calls.filter((made) => made.call === call).map((made) => made.args as ModCallArguments[N]),
    send: sendUntilExit,
    async stop() {
      stopped = true
    },
  }
}
