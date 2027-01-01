import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { readFileSync, rmSync } from "node:fs"
import { executeShellCommand, stopAllCommands } from "@legion/envoy-client/shell-host"
import { darwinProcessEnv, hostProcessEnv, hostProcessId, parseProcArgs2 } from "./codex/codex-cli"
import { createCodexShellAdapter } from "./codex/codex-shell-adapter"
import { createClaudeShellAdapter } from "./shell-adapter"
import { scratch } from "./shell-entrypoint-helpers"

describe("environment source: hostProcessEnv and refusal when /proc unavailable", () => {
  let directory: string

  beforeEach(() => {
    directory = scratch()
  })

  afterEach(() => {
    stopAllCommands()
    rmSync(directory, { recursive: true, force: true })
  })

  test("hostProcessEnv returns environment from /proc when readable", () => {
    const env = hostProcessEnv(process.pid)
    expect(env).toBeDefined()
    expect(env?.["PATH"]).toBeDefined()
  })

  test("hostProcessEnv returns undefined when /proc is not readable", () => {
    const env = hostProcessEnv(-1)
    expect(env).toBeUndefined()
  })

  test("hostProcessEnv with mock reader: proc succeeds", () => {
    const env = hostProcessEnv(1, () => "SHELL=/bin/bash\0HOME=/home/test\0")
    expect(env).toBeDefined()
    expect(env?.["SHELL"]).toBe("/bin/bash")
    expect(env?.["HOME"]).toBe("/home/test")
  })

  test("hostProcessEnv with mock reader: proc fails", () => {
    const env = hostProcessEnv(1, () => {
      throw new Error("ENOENT")
    })
    expect(env).toBeUndefined()
  })

  test("Claude adapter: environment refusal when hostEnv returns undefined", async () => {
    const hostEnv = () => undefined
    const adapter = createClaudeShellAdapter(
      {
        sessionId: () => "ses_env_refuse_claude",
        isShuttingDown: () => false,
        isRelayOpen: () => true,
        isCurrent: () => true,
        workingDirectory: () => directory,
      },
      undefined,
      hostEnv,
    )

    const outcome = await executeShellCommand(
      adapter,
      "ses_env_refuse_claude",
      "echo never",
      "!echo never",
      { limitMs: 10_000 },
    )
    expect(outcome.started).toBe(false)
    expect(outcome.refusal).toBe("environment")
    expect(outcome.report).toContain("not available")
  })

  test("Codex adapter: environment refusal when hostEnv returns undefined", async () => {
    const hostEnv = () => undefined
    const adapter = createCodexShellAdapter(
      {
        threadId: () => "thread_env_refuse_codex",
        isShuttingDown: () => false,
        isThreadOpen: (id) => id === "thread_env_refuse_codex",
        isThreadCurrent: (id) => id === "thread_env_refuse_codex",
        workingDirectory: () => directory,
      },
      undefined,
      hostEnv,
    )

    const outcome = await executeShellCommand(
      adapter,
      "thread_env_refuse_codex",
      "echo never",
      "!echo never",
      { limitMs: 10_000 },
    )
    expect(outcome.started).toBe(false)
    expect(outcome.refusal).toBe("environment")
    expect(outcome.report).toContain("not available")
  })

  test("control: adapter with no hostEnv uses process.env and starts", async () => {
    const adapter = createClaudeShellAdapter({
      sessionId: () => "ses_env_fallback",
      isShuttingDown: () => false,
      isRelayOpen: () => true,
      isCurrent: () => true,
      workingDirectory: () => directory,
    })

    const outcome = await executeShellCommand(
      adapter,
      "ses_env_fallback",
      "printf ok",
      "!printf ok",
      { limitMs: 10_000 },
    )
    expect(outcome.started).toBe(true)
    expect(outcome.result?.output).toBe("ok")
  })

  test("Claude adapter: hostProcessEnv with live pid provides host env to command", async () => {
    const marker = `HOST_ENV_MARKER_${Date.now()}`
    const hostEnv = () =>
      hostProcessEnv(process.pid, (path) => {
        const real = readFileSync(path, "utf8")
        return `${real}${marker}=present\0`
      })
    const adapter = createClaudeShellAdapter(
      {
        sessionId: () => "ses_env_live_host",
        isShuttingDown: () => false,
        isRelayOpen: () => true,
        isCurrent: () => true,
        workingDirectory: () => directory,
      },
      undefined,
      hostEnv,
    )

    const outcome = await executeShellCommand(
      adapter,
      "ses_env_live_host",
      `printf "%s" "$${marker}"`,
      `!printf marker`,
      { limitMs: 10_000 },
    )
    expect(outcome.started).toBe(true)
    expect(outcome.result?.output).toBe("present")
  })
})

describe("hostProcessId: direct parent, intermediary, and missing host", () => {
  test("direct parent: returns startPid when its comm matches", () => {
    const pid = hostProcessId(
      "claude",
      (p) => (p === 100 ? "claude" : undefined),
      () => undefined,
      100,
    )
    expect(pid).toBe(100)
  })

  test("intermediary: walks past bun parent to find claude grandparent", () => {
    const comms = new Map([
      [200, "bun"],
      [300, "claude"],
    ])
    const parents = new Map([[200, 300]])
    const pid = hostProcessId(
      "claude",
      (p) => comms.get(p),
      (p) => parents.get(p),
      200,
    )
    expect(pid).toBe(300)
  })

  test("intermediary: walks past npx parent to find codex grandparent", () => {
    const comms = new Map([
      [400, "npx"],
      [500, "node"],
      [600, "codex"],
    ])
    const parents = new Map([
      [400, 500],
      [500, 600],
    ])
    const pid = hostProcessId(
      "codex",
      (p) => comms.get(p),
      (p) => parents.get(p),
      400,
    )
    expect(pid).toBe(600)
  })

  test("missing host: returns undefined when no ancestor matches", () => {
    const comms = new Map([
      [700, "bun"],
      [800, "bash"],
    ])
    const parents = new Map([[700, 800]])
    const pid = hostProcessId(
      "claude",
      (p) => comms.get(p),
      (p) => parents.get(p),
      700,
    )
    expect(pid).toBeUndefined()
  })

  test("missing host: returns undefined when readComm always fails", () => {
    const pid = hostProcessId(
      "codex",
      () => undefined,
      () => undefined,
      900,
    )
    expect(pid).toBeUndefined()
  })

  test("missing host with live pid: returns undefined for wrong comm name", () => {
    const pid = hostProcessId("claude", undefined, undefined, process.pid)
    expect(pid).toBeUndefined()
  })

  test("Claude adapter: environment refusal when hostProcessId returns undefined", async () => {
    const directory = scratch()
    const hostEnv = () => {
      const pid = hostProcessId(
        "claude",
        () => "bun",
        () => undefined,
        process.ppid,
      )
      return pid !== undefined ? hostProcessEnv(pid) : undefined
    }
    const adapter = createClaudeShellAdapter(
      {
        sessionId: () => "ses_host_missing_claude",
        isShuttingDown: () => false,
        isRelayOpen: () => true,
        isCurrent: () => true,
        workingDirectory: () => directory,
      },
      undefined,
      hostEnv,
    )
    const outcome = await executeShellCommand(
      adapter,
      "ses_host_missing_claude",
      "echo never",
      "!echo never",
      { limitMs: 10_000 },
    )
    expect(outcome.started).toBe(false)
    expect(outcome.refusal).toBe("environment")
    rmSync(directory, { recursive: true, force: true })
  })

  test("Codex adapter: environment refusal when hostProcessId returns undefined", async () => {
    const directory = scratch()
    const hostEnv = () => {
      const pid = hostProcessId(
        "codex",
        () => "npx",
        () => undefined,
        process.ppid,
      )
      return pid !== undefined ? hostProcessEnv(pid) : undefined
    }
    const adapter = createCodexShellAdapter(
      {
        threadId: () => "thread_host_missing_codex",
        isShuttingDown: () => false,
        isThreadOpen: (id) => id === "thread_host_missing_codex",
        isThreadCurrent: (id) => id === "thread_host_missing_codex",
        workingDirectory: () => directory,
      },
      undefined,
      hostEnv,
    )
    const outcome = await executeShellCommand(
      adapter,
      "thread_host_missing_codex",
      "echo never",
      "!echo never",
      { limitMs: 10_000 },
    )
    expect(outcome.started).toBe(false)
    expect(outcome.refusal).toBe("environment")
    rmSync(directory, { recursive: true, force: true })
  })
})

describe("parseProcArgs2 and darwinProcessEnv: blob parser and native boundary", () => {
  function blob(exec: string, argv: string[], env: string[], padNuls = 2): Uint8Array {
    const parts: number[] = []
    const argc = argv.length
    parts.push(argc & 0xff, (argc >> 8) & 0xff, (argc >> 16) & 0xff, (argc >> 24) & 0xff)
    for (const ch of exec) parts.push(ch.charCodeAt(0))
    parts.push(0)
    for (let i = 0; i < padNuls; i++) parts.push(0)
    for (const arg of argv) {
      for (const ch of arg) parts.push(ch.charCodeAt(0))
      parts.push(0)
    }
    for (const e of env) {
      for (const ch of e) parts.push(ch.charCodeAt(0))
      parts.push(0)
    }
    return new Uint8Array(parts)
  }

  test("darwinProcessEnv passes MIB [1, 49, pid] and 1 MiB bound to reader", () => {
    let receivedMib: readonly number[] | undefined
    let receivedMax: number | undefined
    darwinProcessEnv(7890, (mib, maxSize) => {
      receivedMib = mib
      receivedMax = maxSize
      return blob("/bin/fake", ["fake"], ["ONE=a=b", "TWO=234"])
    })
    expect(Array.from(receivedMib ?? [])).toEqual([1, 49, 7890])
    expect(receivedMax).toBe(1024 * 1024)
  })

  test("darwinProcessEnv decodes environment from reader response", () => {
    const env = darwinProcessEnv(1, () => blob("/bin/fake", ["fake"], ["ONE=a=b", "TWO=234"]))
    expect(env).toEqual({ ONE: "a=b", TWO: "234" })
  })

  test("darwinProcessEnv returns undefined when reader fails", () => {
    expect(darwinProcessEnv(1, () => undefined)).toBeUndefined()
  })

  test("valid blob: two argv, two env entries", () => {
    const data = blob("/usr/bin/codex", ["codex", "--host"], ["HOME=/Users/x", "PATH=/usr/bin"])
    expect(parseProcArgs2(data, data.length)).toEqual({ HOME: "/Users/x", PATH: "/usr/bin" })
  })

  test("valid blob: single argv, single env entry", () => {
    const data = blob("/bin/sh", ["sh"], ["SHELL=/bin/zsh"])
    expect(parseProcArgs2(data, data.length)).toEqual({ SHELL: "/bin/zsh" })
  })

  test("valid blob: env value contains equals sign", () => {
    const data = blob("/usr/bin/bun", ["bun"], ["OPTS=--flag=val"])
    expect(parseProcArgs2(data, data.length)).toEqual({ OPTS: "--flag=val" })
  })

  test("valid blob: extra padding NULs between exec_path and argv", () => {
    const data = blob("/usr/bin/codex", ["codex"], ["LANG=en_US.UTF-8"], 8)
    expect(parseProcArgs2(data, data.length)).toEqual({ LANG: "en_US.UTF-8" })
  })

  test("valid blob: zero argc, environment only", () => {
    const data = blob("/usr/bin/codex", [], ["HOME=/root"])
    expect(parseProcArgs2(data, data.length)).toEqual({ HOME: "/root" })
  })

  test("malformed: env entry without equals is skipped", () => {
    const data = blob("/usr/bin/bun", ["bun"], ["VALID=yes", "NOEQUALS", "ALSO=ok"])
    expect(parseProcArgs2(data, data.length)).toEqual({ VALID: "yes", ALSO: "ok" })
  })

  test("empty environment: returns undefined", () => {
    const data = blob("/usr/bin/codex", ["codex", "--host"], [])
    expect(parseProcArgs2(data, data.length)).toBeUndefined()
  })

  test("malformed: argc too large (> 10000)", () => {
    const data = new Uint8Array(8)
    new DataView(data.buffer).setUint32(0, 20_000, true)
    expect(parseProcArgs2(data, data.length)).toBeUndefined()
  })

  test("truncated: fewer than 4 bytes", () => {
    expect(parseProcArgs2(new Uint8Array([1, 0]), 2)).toBeUndefined()
    expect(parseProcArgs2(new Uint8Array([]), 0)).toBeUndefined()
  })

  test("truncated: length cuts in the middle of argv", () => {
    const data = blob("/usr/bin/codex", ["codex"], ["HOME=/x"])
    const cutLen = 4 + "/usr/bin/codex".length + 1 + 2 + 2
    expect(parseProcArgs2(data, cutLen)).toBeUndefined()
  })

  test("truncated: last NUL removed (length - 1) rejects incomplete entry", () => {
    const data = blob("/bin/fake", ["fake"], ["ONE=a=b", "TWO=234"])
    expect(parseProcArgs2(data, data.length - 1)).toBeUndefined()
  })

  test("truncated: length - 3 into final entry rejects entire blob", () => {
    const data = blob("/bin/fake", ["fake"], ["ONE=a=b", "TWO=234"])
    expect(parseProcArgs2(data, data.length - 3)).toBeUndefined()
  })

  test("length exceeds buffer: returns undefined, not RangeError", () => {
    const data = blob("/bin/fake", ["fake"], ["ONE=a=b", "TWO=234"])
    expect(parseProcArgs2(data, data.length + 1)).toBeUndefined()
    expect(parseProcArgs2(data, data.length + 100)).toBeUndefined()
  })

  test("non-integral length: returns undefined", () => {
    const data = blob("/bin/fake", ["fake"], ["ONE=x"])
    expect(parseProcArgs2(data, 4.5)).toBeUndefined()
    expect(parseProcArgs2(data, NaN)).toBeUndefined()
    expect(parseProcArgs2(data, Infinity)).toBeUndefined()
  })

  test("negative length: returns undefined", () => {
    const data = blob("/bin/fake", ["fake"], ["ONE=x"])
    expect(parseProcArgs2(data, -1)).toBeUndefined()
  })
})
