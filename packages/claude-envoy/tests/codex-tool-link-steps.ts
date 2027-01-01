import * as ffi from "bun:ffi"
import * as fsSync from "node:fs"
import * as fs from "node:fs/promises"
import { basename } from "node:path"

const [step, act] = (process.env["CODEX_TOOL_LINK_STEP"] ?? "").split(":")
const refusal = new Int32Array([Number(process.env["CODEX_TOOL_LINK_REFUSE"] || 0)])
let failOpen = process.env["CODEX_TOOL_LINK_OPEN_FAILS"] === "EMFILE"
let locks = 0
let done = false
let refused = false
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
    if (locks === 0) reached("locking", String(fd))
    refusing = refusal[0] !== 0 && !refused
    if (refusing) {
      refused = true
      return -1
    }
    const result = flock(fd, operation)
    if (result === 0) {
      locks += 1
      reached(locks === 1 ? "locked" : "sweeping", String(fd))
    }
    return result
  }
  const erred =
    errno === undefined || located === undefined
      ? {}
      : { [errno]: () => (refusing ? ffi.ptr(refusal) : (located as () => number)()) }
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
          const made = await fs.mkdtemp(prefix, options)
          if (basename(prefix).startsWith("codex-envoy")) reached("made", String(made))
          return made
        },
        async rename(from: string, to: string) {
          await fs.rename(from, to)
          if (to.endsWith(".socket")) reached("published", to)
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
          return fsSync.openSync(path, flags, mode)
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
