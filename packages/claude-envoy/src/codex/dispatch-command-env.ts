import { existsSync } from "node:fs"
import { delimiter, isAbsolute, resolve } from "node:path"
import { SESSION_VARIABLES } from "@legion/envoy-client/dispatch-session-directory"
import { type SessionConfigFile, sessionDispatchUrl } from "@legion/envoy-client/session-settings"

const DISPATCH_TOOL_PATHS: Readonly<Record<string, boolean>> = {
  AGENT_SECRETS_DEVICE_LOGIN_FILE: true,
  AGENT_SECRETS_KEY_DIR: true,
  AGENT_SECRETS_MACHINE_TOKEN_FILE: true,
  AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE: true,
  AGENT_SECRETS_SIGNIN_DIR: false,
  CIPHER_TOKEN_FILE: true,
  DISPATCH_BROKER_DPOP_KEY_FILE: false,
  DISPATCH_BROKER_TOKEN_FILE: false,
  DISPATCH_STATE_DIR: false,
  DISPATCH_TOKEN_FILE: false,
  ENVOY_TOKEN_FILE: false,
  HOME: false,
  NODE_EXTRA_CA_CERTS: false,
  SSL_CERT_DIR: false,
  SSL_CERT_FILE: false,
  XDG_STATE_HOME: false,
}

const DISPATCH_CREDENTIAL_FILES = new Set([
  "DISPATCH_BROKER_DPOP_KEY_FILE",
  "DISPATCH_BROKER_TOKEN_FILE",
  "DISPATCH_TOKEN_FILE",
])

export function findsCredentialPaths(env: Readonly<Record<string, string | undefined>>): boolean {
  return Object.keys(DISPATCH_TOOL_PATHS).every((name) => {
    const path = env[name]?.trim() ?? ""
    return (
      path === "" ||
      (isAbsolute(path) && (!DISPATCH_CREDENTIAL_FILES.has(name) || existsSync(path)))
    )
  })
}

const DISPATCH_TOOL_DEFAULT_PATH = "/usr/local/bin:/usr/bin:/bin"

function absolutePathEntries(path: string | undefined): string {
  const entries = (path ?? "").split(delimiter).filter((entry) => isAbsolute(entry))
  return entries.length > 0 ? entries.join(delimiter) : DISPATCH_TOOL_DEFAULT_PATH
}

export function dispatchCommandEnv(
  baseEnv: Readonly<Record<string, string | undefined>>,
  options: {
    readonly home: string
    readonly sessionId: string
    readonly configFilePath: string | null
  },
): Record<string, string> {
  const env: Record<string, string> = {}
  for (const [name, value] of Object.entries(baseEnv)) {
    if (value === undefined) continue
    if (!Object.hasOwn(DISPATCH_TOOL_PATHS, name)) {
      env[name] = value
      continue
    }
    const path = DISPATCH_TOOL_PATHS[name] ? value.trim() : value
    env[name] = path === "" ? value : resolve(path)
  }
  for (const variable of SESSION_VARIABLES) delete env[variable]
  env["PATH"] = absolutePathEntries(baseEnv["PATH"])
  env["CODEX_HOME"] = options.home
  env["CODEX_THREAD_ID"] = options.sessionId
  env["DISPATCH_HOST"] = "codex"
  if (options.configFilePath !== null) env["ENVOY_CONFIG_FILE"] = options.configFilePath
  return env
}

export async function ownDispatchCommand(
  configFile: SessionConfigFile,
  options: {
    readonly home: string
    readonly sessionId: string
    readonly pluginDirectory: string
  },
): Promise<{ readonly env: Record<string, string>; readonly isPinned: boolean }> {
  const { home, sessionId, pluginDirectory } = options
  const env = dispatchCommandEnv(process.env, { configFilePath: configFile.path, home, sessionId })
  if ((env["DISPATCH_URL"] ?? "") !== "") return { env, isPinned: true }
  delete env["DISPATCH_URL"]
  const url = await sessionDispatchUrl(configFile, env, { cwd: pluginDirectory })
  if (url !== undefined) env["DISPATCH_URL"] = url
  return { env, isPinned: url !== undefined }
}
