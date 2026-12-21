import { readSecretFile } from "@legion/envoy-client/secret-file"
import { configuredValue, pluginDataDirectory } from "./claude-session"
import { readSessionHandoff, sessionHandoffFile } from "./session-identity"

/**
 * The variable `legion claude-bridge` exports to Claude Code, and so to this server, naming its
 * inbox socket (`packages/daemon/internal/claudebridge/inbox.go`): in a Legion pane each Envoy
 * delivery goes there and the bridge sends it to Claude Code as a user turn, which is what makes
 * a person's own message a turn of the pane's own conversation.
 */
export const INBOX_VARIABLE = "LEGION_CLAUDE_INBOX"

export interface LegionPane {
  readonly daemonUrl: string
  readonly bootToken: string
  readonly configDir: string
  readonly launcherSaves: boolean
}

export async function legionPane(env: NodeJS.ProcessEnv): Promise<LegionPane | undefined> {
  const pointer = env["LEGION_BOOT_TOKEN_FILE"]
  if (pointer === undefined && configuredValue(env["LEGION_BOOT_TOKEN"]) === undefined) {
    return undefined
  }
  const required = (key: string): string => {
    const value = configuredValue(env[key])
    if (value === undefined) {
      throw new Error(`${key} is required for Legion: the pane carries a boot token`)
    }
    return value
  }
  return {
    daemonUrl: required("LEGION_DAEMON_URL"),
    configDir: required("CLAUDE_CONFIG_DIR"),
    bootToken:
      pointer === undefined
        ? required("LEGION_BOOT_TOKEN")
        : await readSecretFile("LEGION_BOOT_TOKEN_FILE", pointer),
    launcherSaves: configuredValue(env["LEGION_CLAUDE_SESSION_ID"]) !== undefined,
  }
}

export async function launchedArchitectIssue(
  env: NodeJS.ProcessEnv,
  sessionId: string,
  pane?: LegionPane,
): Promise<string | undefined> {
  // SessionStart can precede daemon registration: the bridge and daemon launch supply its authority.
  if (env["LEGION_ROLE"] !== "architect" || configuredValue(env[INBOX_VARIABLE]) === undefined)
    return undefined
  const launchedSession = configuredValue(env["LEGION_CLAUDE_SESSION_ID"])
  if (launchedSession !== undefined && launchedSession !== sessionId) {
    const data = pluginDataDirectory(env, "claude")
    const handedOff =
      data === undefined
        ? undefined
        : await readSessionHandoff(sessionHandoffFile(data, process.ppid)).catch(() => undefined)
    if (handedOff !== sessionId && env["CLAUDE_CODE_SESSION_ID"] !== sessionId) return undefined
  }
  const issue = configuredValue(env["LEGION_ISSUE"])
  if (issue === undefined) return undefined
  return (pane ?? (await legionPane(env).catch(() => undefined))) === undefined ? undefined : issue
}
