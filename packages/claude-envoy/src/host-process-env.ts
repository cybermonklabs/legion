import { dlopen, FFIType, ptr } from "bun:ffi"
import { readFileSync } from "node:fs"
import type { ShellConfig } from "@legion/envoy-client/typed-shell"

type Environment = Readonly<Record<string, string | undefined>>
export type HostEnvironment = () => Environment | undefined

export function hostShellConfig(hostEnv: HostEnvironment): ShellConfig {
  const source = hostEnv()
  if (source === undefined) throw new Error("could not read the host process environment")
  return { shell: source["SHELL"] ?? "/bin/bash", env: { ...source } }
}

export function readProcEnvironment(
  pid: number,
  read: (path: string) => string = (path) => readFileSync(path, "utf8"),
): Environment | undefined {
  let raw: string
  try {
    raw = read(`/proc/${pid}/environ`)
  } catch {
    return undefined
  }
  const env: Record<string, string> = {}
  for (const entry of raw.split("\0")) {
    const equals = entry.indexOf("=")
    if (equals > 0) env[entry.slice(0, equals)] = entry.slice(equals + 1)
  }
  return Object.keys(env).length === 0 ? undefined : env
}

const CTL_KERN = 1
const KERN_PROCARGS2 = 49
const MAX_PROCARGS = 1024 * 1024

export function hostProcessEnv(
  pid: number,
  read?: (path: string) => string,
): Environment | undefined {
  if (!Number.isSafeInteger(pid) || pid <= 1) return undefined
  if (process.platform === "darwin" && read === undefined) return darwinProcessEnv(pid)
  return readProcEnvironment(pid, read)
}

export function parseProcArgs2(
  data: Uint8Array,
  length: number,
): Readonly<Record<string, string | undefined>> | undefined {
  if (!Number.isInteger(length) || length < 4 || length > data.length) return undefined
  const view = new DataView(data.buffer, data.byteOffset, length)
  const argc = view.getUint32(0, true)
  if (argc > 10_000) return undefined
  let pos = 4
  while (pos < length && data[pos] !== 0) pos++
  while (pos < length && data[pos] === 0) pos++
  for (let i = 0; i < argc && pos < length; i++) {
    while (pos < length && data[pos] !== 0) pos++
    pos++
  }
  const env: Record<string, string> = {}
  while (pos < length) {
    let end = pos
    while (end < length && data[end] !== 0) end++
    if (end >= length) return undefined
    if (end <= pos) break
    const entry = new TextDecoder().decode(data.subarray(pos, end))
    const eq = entry.indexOf("=")
    if (eq > 0) env[entry.slice(0, eq)] = entry.slice(eq + 1)
    pos = end + 1
  }
  return Object.keys(env).length === 0 ? undefined : env
}

export function darwinProcessEnv(
  pid: number,
  read?: (mib: readonly number[], maxSize: number) => Uint8Array | undefined,
): Readonly<Record<string, string | undefined>> | undefined {
  if (read === undefined && process.platform !== "darwin") return undefined
  const data = (read ?? readSysctl)([CTL_KERN, KERN_PROCARGS2, pid], MAX_PROCARGS)
  return data === undefined ? undefined : parseProcArgs2(data, data.length)
}

function readSysctl(mib: readonly number[], maxSize: number): Uint8Array | undefined {
  try {
    const lib = dlopen("/usr/lib/libSystem.B.dylib", {
      sysctl: {
        args: [FFIType.ptr, FFIType.u32, FFIType.ptr, FFIType.ptr, FFIType.ptr, FFIType.u64],
        returns: FFIType.i32,
      },
    })
    try {
      const keys = new Int32Array(mib)
      const length = new BigUint64Array(1)
      const { sysctl } = lib.symbols
      if (sysctl(ptr(keys), keys.length, null, ptr(length), null, 0) !== 0) return undefined
      const capacity = Number(length[0])
      if (capacity < 4 || capacity > maxSize) return undefined
      const bytes = new Uint8Array(capacity)
      if (sysctl(ptr(keys), keys.length, ptr(bytes), ptr(length), null, 0) !== 0) return undefined
      const size = Number(length[0])
      return size <= capacity ? bytes.subarray(0, size) : undefined
    } finally {
      lib.close()
    }
  } catch {
    return undefined
  }
}
