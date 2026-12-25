import { readFileSync, writeFileSync } from "node:fs"
import type { Subprocess, SyncSubprocess } from "bun"

export interface TimedWait {
  readonly kind: string
  readonly ms: number
  readonly command?: string
  readonly armedAt: number
  outcome: "armed" | "fired" | "cleared" | "ended" | "repeating"
  endedAt?: number
  readonly at: string
}

export interface Census {
  readonly waits: TimedWait[]
  readonly zeroLengthTimers: number
  readonly clockReads: number
  readonly exitedAt: number
  readonly cpuMs: number
}

const record = process.env["HOOK_TIMED_WAITS"]
if (record !== undefined && record !== "") {
  const entered = Symbol.for("hook-timed-waits.entered")
  const entry = Bun.main
  Bun.plugin({
    name: "hook-timed-waits",
    setup(build) {
      build.onLoad(
        { filter: new RegExp(`^${entry.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$`) },
        (args) => {
          const text = readFileSync(args.path, "utf8")
          const at = text.startsWith("#!") ? text.indexOf("\n") + 1 : 0
          return {
            contents: `${text.slice(0, at)}globalThis[Symbol.for("hook-timed-waits.entered")] = process.cpuUsage(); ${text.slice(at)}`,
            loader: args.path.endsWith(".ts") ? "ts" : "js",
          }
        },
      )
    },
  })
  const waits: TimedWait[] = []
  const counts = { zeroLengthTimers: 0, clockReads: 0 }
  const now = performance.now.bind(performance)
  const realDateNow = Date.now
  const here = import.meta.path
  const caller = (): string => {
    const frames = (new Error().stack ?? "").split("\n").slice(1)
    const own = frames.find(
      (frame) => !frame.includes(here) && /\(?\/[^():]+:\d+:\d+\)?$/.test(frame.trim()),
    )
    return own?.trim() ?? "unknown"
  }
  const ended = (wait: TimedWait, outcome: TimedWait["outcome"]): void => {
    wait.outcome = outcome
    wait.endedAt ??= now()
  }
  const made = (kind: string, ms: number, command?: string): TimedWait => {
    const wait: TimedWait = {
      kind,
      ms,
      ...(command === undefined ? {} : { command }),
      armedAt: now(),
      outcome: "armed",
      at: caller(),
    }
    waits.push(wait)
    return wait
  }
  const startOf = (args: unknown[]): { command: string; timeout: number } => {
    const [first, second] = args
    const isObject = (value: unknown): value is object =>
      typeof value === "object" && value !== null
    const argv = Array.isArray(first)
      ? first
      : isObject(first) && "cmd" in first
        ? first.cmd
        : undefined
    const options = Array.isArray(first) ? second : first
    const command = Array.isArray(argv) && typeof argv[0] === "string" ? argv[0] : "unknown"
    const declared = isObject(options) && "timeout" in options ? options.timeout : undefined
    return { command, timeout: typeof declared === "number" && declared > 0 ? declared : -1 }
  }

  const realSetTimeout = globalThis.setTimeout
  const realClearTimeout = globalThis.clearTimeout
  const realSetInterval = globalThis.setInterval
  const byTimer = new Map<unknown, TimedWait>()
  globalThis.setTimeout = ((
    handler: (...args: unknown[]) => void,
    ms?: number,
    ...rest: unknown[]
  ) => {
    const delay = Number(ms ?? 0)
    if (!(delay > 0)) {
      counts.zeroLengthTimers++
      return realSetTimeout(handler, ms, ...rest)
    }
    const wait = made("setTimeout", delay)
    const timer = realSetTimeout(() => {
      ended(wait, "fired")
      handler(...rest)
    }, ms)
    byTimer.set(timer, wait)
    return timer
  }) as unknown as typeof setTimeout
  globalThis.clearTimeout = ((timer: Parameters<typeof clearTimeout>[0]) => {
    const wait = byTimer.get(timer)
    if (wait !== undefined && (wait.outcome === "armed" || wait.outcome === "repeating")) {
      wait.outcome = "cleared"
      wait.endedAt = now()
    }
    realClearTimeout(timer)
  }) as typeof clearTimeout
  globalThis.setInterval = ((
    handler: (...args: unknown[]) => void,
    ms?: number,
    ...rest: unknown[]
  ) => {
    const delay = Number(ms ?? 0)
    if (!(delay > 0)) counts.zeroLengthTimers++
    const wait = made("setInterval", delay)
    const interval = realSetInterval(() => {
      if (wait.outcome === "armed") wait.outcome = "repeating"
      handler(...rest)
    }, ms)
    byTimer.set(interval, wait)
    return interval
  }) as unknown as typeof setInterval
  const realClearInterval = globalThis.clearInterval
  globalThis.clearInterval = ((timer: Parameters<typeof clearInterval>[0]) => {
    const wait = byTimer.get(timer)
    if (wait !== undefined && (wait.outcome === "armed" || wait.outcome === "repeating")) {
      wait.outcome = "cleared"
      wait.endedAt = now()
    }
    realClearInterval(timer)
  }) as typeof clearInterval
  const realSetImmediate = globalThis.setImmediate
  globalThis.setImmediate = ((...args: Parameters<typeof setImmediate>) => {
    counts.zeroLengthTimers++
    return realSetImmediate(...args)
  }) as unknown as typeof setImmediate

  const RealDate = Date
  const countedNow = (): number => {
    counts.clockReads++
    return realDateNow()
  }
  globalThis.Date = new Proxy(RealDate, {
    construct(target, args, newTarget) {
      if (args.length === 0) counts.clockReads++
      return Reflect.construct(target, args, newTarget)
    },
    apply(target, thisArg, args) {
      counts.clockReads++
      return Reflect.apply(target, thisArg, args)
    },
    get(target, property, receiver) {
      return property === "now" ? countedNow : Reflect.get(target, property, receiver)
    },
  })
  performance.now = () => {
    counts.clockReads++
    return now()
  }
  const realMark = performance.mark.bind(performance)
  performance.mark = ((...args: Parameters<typeof performance.mark>) => {
    counts.clockReads++
    return realMark(...args)
  }) as typeof performance.mark
  const realMeasure = performance.measure.bind(performance)
  performance.measure = ((...args: Parameters<typeof performance.measure>) => {
    counts.clockReads++
    return realMeasure(...args)
  }) as typeof performance.measure
  const realUptime = process.uptime.bind(process)
  process.uptime = () => {
    counts.clockReads++
    return realUptime()
  }
  const realHrtime = process.hrtime
  process.hrtime = Object.assign(
    (time?: [number, number]) => {
      counts.clockReads++
      return realHrtime(time)
    },
    {
      bigint: () => {
        counts.clockReads++
        return realHrtime.bigint()
      },
    },
  )
  const temporalNow = (globalThis as { Temporal?: { Now?: Record<string, unknown> } }).Temporal?.Now
  for (const name of temporalNow === undefined ? [] : Object.getOwnPropertyNames(temporalNow)) {
    const read = temporalNow?.[name]
    if (typeof read !== "function" || temporalNow === undefined) continue
    temporalNow[name] = (...args: unknown[]) => {
      counts.clockReads++
      return Reflect.apply(read, temporalNow, args)
    }
  }
  const realNanoseconds = Bun.nanoseconds
  Bun.nanoseconds = () => {
    counts.clockReads++
    return realNanoseconds()
  }

  const realSleep = Bun.sleep
  Bun.sleep = ((ms: number | Date) => {
    const wait = made("Bun.sleep", typeof ms === "number" ? ms : ms.getTime() - realDateNow())
    return realSleep(ms).then(() => {
      ended(wait, "fired")
    })
  }) as typeof Bun.sleep
  const realSleepSync = Bun.sleepSync
  Bun.sleepSync = ((ms: number) => {
    const wait = made("Bun.sleepSync", ms)
    realSleepSync(ms)
    ended(wait, "fired")
  }) as typeof Bun.sleepSync

  const realAbortTimeout = AbortSignal.timeout
  AbortSignal.timeout = (ms: number) => {
    const wait = made("AbortSignal.timeout", ms)
    const signal = realAbortTimeout.call(AbortSignal, ms)
    signal.addEventListener("abort", () => {
      ended(wait, "fired")
    })
    return signal
  }

  const realAtomicsWait = Atomics.wait
  Atomics.wait = ((...args: unknown[]) => {
    const timeout = args[3]
    const bounded = typeof timeout === "number" && Number.isFinite(timeout) && timeout > 0
    const wait = made("Atomics.wait", bounded ? timeout : -1)
    const answer: string = Reflect.apply(realAtomicsWait, Atomics, args)
    ended(wait, answer === "timed-out" ? "fired" : "ended")
    return answer
  }) as typeof Atomics.wait

  const realAtomicsWaitAsync = Atomics.waitAsync
  Atomics.waitAsync = ((...args: unknown[]) => {
    const timeout = args[3]
    const bounded = typeof timeout === "number" && Number.isFinite(timeout) && timeout > 0
    const wait = made("Atomics.waitAsync", bounded ? timeout : -1)
    const answer: { async: boolean; value: Promise<string> | string } = Reflect.apply(
      realAtomicsWaitAsync,
      Atomics,
      args,
    )
    void Promise.resolve(answer.value).then((settled) => {
      ended(wait, settled === "timed-out" ? "fired" : "ended")
    })
    return answer
  }) as typeof Atomics.waitAsync

  const realSpawn = Bun.spawn
  Bun.spawn = ((...args: unknown[]) => {
    const { command, timeout } = startOf(args)
    const wait = made("Bun.spawn", timeout, command)
    const child: Subprocess = Reflect.apply(realSpawn, Bun, args)
    void child.exited.then(() => {
      ended(wait, timeout > 0 && child.signalCode !== null ? "fired" : "ended")
    })
    return child
  }) as typeof Bun.spawn
  const realSpawnSync = Bun.spawnSync
  Bun.spawnSync = ((...args: unknown[]) => {
    const { command, timeout } = startOf(args)
    const wait = made("Bun.spawnSync", timeout, command)
    const result: SyncSubprocess = Reflect.apply(realSpawnSync, Bun, args)
    ended(wait, result.exitedDueToTimeout === true ? "fired" : "ended")
    return result
  }) as typeof Bun.spawnSync
  Bun.$ = new Proxy(Bun.$, {
    apply(target, thisArg, args: unknown[]) {
      const strings = args[0]
      const text =
        typeof strings === "string"
          ? strings
          : Array.isArray(strings) && typeof strings[0] === "string"
            ? strings[0]
            : ""
      ended(made("Bun.$", -1, text.trim().split(/\s+/)[0] ?? "unknown"), "ended")
      return Reflect.apply(target, thisArg, args)
    },
  })

  process.on("exit", () => {
    const cpu = process.cpuUsage()
    const marks = globalThis as unknown as Record<symbol, NodeJS.CpuUsage | undefined>
    const from = marks[entered] ?? { user: 0, system: 0 }
    const census: Census = {
      waits,
      ...counts,
      exitedAt: now(),
      cpuMs: Math.round((cpu.user - from.user + cpu.system - from.system) / 1000),
    }
    writeFileSync(record, JSON.stringify(census))
  })
}
