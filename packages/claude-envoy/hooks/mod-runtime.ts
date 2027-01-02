const MOD_PLUGIN_NAME = "claude-envoy"

const MOD_SOCKET_PATH_MAX_BYTES = 100

const RECOVERY_MARKER_PREFIX = "claude-envoy-recovery-"

const MOD_SOCKET_RUNTIME_VARIABLE = "XDG_RUNTIME_DIR"
const MOD_SOCKET_CONFIG_VARIABLE = "CLAUDE_CONFIG_DIR"
const MOD_SOCKET_HOME_VARIABLE = "HOME"

const MOD_SOCKET_HOME_CONFIG = "/.claude"

const MOD_SOCKET_DIRECTORY = MOD_PLUGIN_NAME

const MOD_HASH_PRIME_HIGH = 0x0100
const MOD_HASH_PRIME_LOW = 0x0193

export type ModSocketResolution =
  | { readonly path: string; readonly passedOver: readonly string[]; readonly refusal?: undefined }
  | { readonly path?: undefined; readonly passedOver?: undefined; readonly refusal: string }

function utf8Length(value: string): number {
  let bytes = 0
  for (const character of value) {
    const code = character.codePointAt(0) ?? 0
    bytes += code < 0x80 ? 1 : code < 0x800 ? 2 : code < 0x10000 ? 3 : 4
  }
  return bytes
}

function fnv1a32(value: string, basis: number): number {
  let hash = basis
  for (let index = 0; index < value.length; index += 1) {
    hash = (hash ^ value.charCodeAt(index)) >>> 0
    const low = hash & 0xffff
    const high = hash >>> 16
    const carried = (high * MOD_HASH_PRIME_LOW + low * MOD_HASH_PRIME_HIGH) & 0xffff
    hash = (low * MOD_HASH_PRIME_LOW + (carried << 16)) >>> 0
  }
  return hash
}

function hashedSessionId(sessionId: string): string {
  const first = fnv1a32(sessionId, 0x811c9dc5)
  const second = fnv1a32(sessionId, 0xcbf29ce4)
  return `${first.toString(16).padStart(8, "0")}${second.toString(16).padStart(8, "0")}`
}

function isPathSegment(value: string): boolean {
  return (
    value.length > 0 &&
    value !== "." &&
    value !== ".." &&
    !value.includes("/") &&
    !value.includes("\\") &&
    !value.includes("\0")
  )
}

function withoutTrailingSlash(base: string): string {
  let end = base.length
  while (end > 1 && base[end - 1] === "/") end -= 1
  return end === 1 ? "" : base.slice(0, end)
}

function absoluteBase(value: string | undefined): string | undefined {
  if (value === undefined || value.length === 0 || !value.startsWith("/")) return undefined
  return withoutTrailingSlash(value)
}

function socketBases(env: Readonly<Record<string, string | undefined>>): readonly string[] {
  const bases: string[] = []
  const runtime = absoluteBase(env[MOD_SOCKET_RUNTIME_VARIABLE])
  if (runtime !== undefined) bases.push(runtime)
  const configured = absoluteBase(env[MOD_SOCKET_CONFIG_VARIABLE])
  if (configured !== undefined) bases.push(configured)
  const home = absoluteBase(env[MOD_SOCKET_HOME_VARIABLE])
  const homeConfig = home === undefined ? undefined : `${home}${MOD_SOCKET_HOME_CONFIG}`
  if (homeConfig !== undefined && !bases.includes(homeConfig)) bases.push(homeConfig)
  return bases
}

export function resolveModSocketPath(
  sessionId: string,
  env: Readonly<Record<string, string | undefined>>,
): ModSocketResolution {
  if (!isPathSegment(sessionId)) {
    return {
      refusal: `${JSON.stringify(sessionId)} is not a plain path segment, so it names no socket of its own`,
    }
  }
  const file = `/${MOD_SOCKET_DIRECTORY}/ce-${hashedSessionId(sessionId)}.sock`
  const passedOver: string[] = []
  for (const base of socketBases(env)) {
    const path = `${base}${file}`
    if (utf8Length(path) <= MOD_SOCKET_PATH_MAX_BYTES) return { path, passedOver }
    passedOver.push(path)
  }
  return {
    refusal:
      passedOver.length === 0
        ? `none of ${MOD_SOCKET_RUNTIME_VARIABLE}, ${MOD_SOCKET_CONFIG_VARIABLE} and ${MOD_SOCKET_HOME_VARIABLE} names an absolute directory only this user can create in, and a session's socket never goes in a base other users share`
        : `every private base makes a socket path longer than ${MOD_SOCKET_PATH_MAX_BYTES} bytes (${passedOver.join(", ")}); name a shorter directory only this user can write in ${MOD_SOCKET_RUNTIME_VARIABLE}`,
  }
}

export function modSocketPath(
  sessionId: string,
  env: Readonly<Record<string, string | undefined>>,
): string | undefined {
  return resolveModSocketPath(sessionId, env).path
}

function versionParts(version: string): readonly number[] {
  const parts: number[] = []
  for (const part of version.split(".")) {
    const digits = /^\d+/.exec(part)
    if (digits === null) break
    const [number] = digits
    parts.push(Number(number))
    if (number.length !== part.length) break
  }
  return parts
}

export function modVersionAtLeast(version: string, minimum: string): boolean {
  const left = versionParts(version)
  const right = versionParts(minimum)
  if (left.length === 0) return false
  for (let index = 0; index < Math.max(left.length, right.length); index += 1) {
    const mine = left[index] ?? 0
    const theirs = right[index] ?? 0
    if (mine !== theirs) return mine > theirs
  }
  return true
}

const RECOVERY_MARKER = new RegExp(
  `^${RECOVERY_MARKER_PREFIX}[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`,
)

export function isRecoveryMarker(text: string): boolean {
  return RECOVERY_MARKER.test(text)
}

export type ModTurnReason = "answer" | "aborted" | "refusal" | "error"

export type ModSessionEndReason = "clear" | "resume" | "logout" | "prompt_input_exit" | "other"
