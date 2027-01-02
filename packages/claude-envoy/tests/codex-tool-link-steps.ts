import * as ffi from "bun:ffi"
import * as fsSync from "node:fs"
import * as fs from "node:fs/promises"
import { basename, dirname, join } from "node:path"

const [step, act] = (process.env["CODEX_TOOL_LINK_STEP"] ?? "").split(":")
const every = process.env["CODEX_TOOL_LINK_REFUSE"] || ""
const first = process.env["CODEX_TOOL_LINK_REFUSE_FIRST"] || ""
const times = Number(process.env["CODEX_TOOL_LINK_REFUSE_TIMES"] || 1)
const exclusive = process.env["CODEX_TOOL_LINK_REFUSE_EXCLUSIVE"] || ""
const refusal = new Int32Array([Number(every || first || exclusive || 0)])
let failOpen = process.env["CODEX_TOOL_LINK_OPEN_FAILS"] === "EMFILE"
let failRemoval = process.env["CODEX_TOOL_LINK_REMOVE_FAILS"] === "1"
let forcedName = process.env["CODEX_TOOL_LINK_NAME"] || ""
const holdSweep = process.env["CODEX_TOOL_LINK_HOLD_SWEEP"] === "1"
let own = ""
const opened = new Map<number, string>()
let locks = 0
let done = false
let refusedTools = 0
let refusing = false

function reached(name: string, detail: string): void {
  if (name !== step || done) return
  done = true
  fsSync.writeSync(1, `${name} ${detail}\n`)
  if (act === "kill") process.kill(process.pid, "SIGKILL")
  fsSync.readSync(0, Buffer.alloc(1))
}

const serve = Bun.serve
Bun.serve = ((options: Parameters<typeof Bun.serve>[0]) => {
  const server = serve(options)
  reached("bound", String(server.url))
  return server
}) as typeof Bun.serve

function withSteps(path: string, symbols: ffi.Symbols) {
  const library = ffi.dlopen(path, symbols)
  const flock = library.symbols["flock"] as ((fd: number, operation: number) => number) | undefined
  if (flock === undefined) return library
  const errno = ["__errno_location", "__error"].find((name) => name in library.symbols)
  const located = errno === undefined ? undefined : library.symbols[errno]
  const stepped = (fd: number, operation: number): number => {
    const tools = basename(opened.get(fd) ?? "").startsWith("codex-envoy-tools-")
    if (tools && locks === 0) reached("locking", String(fd))
    refusing =
      every !== "" ||
      (exclusive !== "" && (operation & 2) !== 0) ||
      (first !== "" && tools && refusedTools < times)
    if (refusing) {
      if (tools) refusedTools += 1
      return -1
    }
    const result = flock(fd, operation)
    if (result === 0 && tools) {
      locks += 1
      reached(locks === 1 ? "locked" : "sweeping", String(fd))
    }
    return result
  }
  const erred =
    errno === undefined || located === undefined
      ? {}
      : { [errno]: () => (refusing ? ffi.ptr(refusal) : (located as () => unknown)()) }
  return { ...library, symbols: { ...library.symbols, flock: stepped, ...erred } }
}

Bun.plugin({
  name: "codex tool link steps",
  setup(build) {
    build.module("codex-tool-link-steps:fs", () => ({
      loader: "object",
      exports: {
        ...fs,
        async mkdtemp(prefix: string, options?: Parameters<typeof fs.mkdtemp>[1]) {
          let made: string
          if (forcedName !== "" && basename(prefix) === "codex-envoy-tools-") {
            made = join(dirname(prefix), forcedName)
            forcedName = ""
            await fs.mkdir(made, { mode: 0o700 })
          } else made = String(await fs.mkdtemp(prefix, options))
          if (basename(prefix).startsWith("codex-envoy")) reached("made", String(made))
          if (own === "" && basename(prefix) === "codex-envoy-tools-") own = made
          return made
        },
        async rename(from: string, to: string) {
          await fs.rename(from, to)
          if (to.endsWith(".socket")) reached("published", to)
        },
        rm(path: string, options?: Parameters<typeof fs.rm>[1]) {
          const other = basename(String(path)).startsWith("codex-envoy-tools-") && path !== own
          if (failRemoval && other) {
            failRemoval = false
            fsSync.writeSync(1, `sweep-refused ${path}\n`)
            throw Object.assign(new Error(`EACCES: could not remove ${path}`), { code: "EACCES" })
          }
          if (!holdSweep || !other) return fs.rm(path, options)
          fsSync.writeSync(1, `sweep-held ${path}\n`)
          const { promise, resolve } = Promise.withResolvers<void>()
          const alive = setInterval(() => undefined, 60_000)
          process.once("SIGUSR2", () => {
            clearInterval(alive)
            resolve()
          })
          return promise.then(() => fs.rm(path, options))
        },
      },
    }))
    build.module("codex-tool-link-steps:fs-sync", () => ({
      loader: "object",
      exports: {
        ...fsSync,
        openSync(path: fsSync.PathLike, flags: fsSync.OpenMode, mode?: fsSync.Mode) {
          if (failOpen && basename(String(path)).startsWith("codex-envoy-tools-")) {
            failOpen = false
            throw Object.assign(new Error(`EMFILE: too many open files, open '${path}'`), {
              code: "EMFILE",
              path: String(path),
              syscall: "open",
            })
          }
          const fd = fsSync.openSync(path, flags, mode)
          opened.set(fd, String(path))
          return fd
        },
      },
    }))
    build.module("codex-tool-link-steps:ffi", () => ({
      loader: "object",
      exports: { ...ffi, dlopen: withSteps },
    }))
    build.onLoad({ filter: /\/claude-envoy\/src\/.+\.ts$/ }, async ({ path }) => ({
      loader: "ts",
      contents: (await Bun.file(path).text())
        .replaceAll('from "node:fs/promises"', 'from "codex-tool-link-steps:fs"')
        .replaceAll('from "node:fs"', 'from "codex-tool-link-steps:fs-sync"')
        .replaceAll('from "bun:ffi"', 'from "codex-tool-link-steps:ffi"'),
    }))
  },
})
