/**
 * Claude Code session utilities shared between the envoy and dispatch plugins.
 * These are the functions the dispatch hooks need from the session environment.
 *
 * Origin: packages/claude-envoy/src/claude-session.ts
 * TODO(INFRA-9958): move to packages/dispatch-session once that package exists.
 */

export function configuredValue(value: string | undefined): string | undefined {
  return value !== undefined && value.trim().length > 0 ? value : undefined
}

export function pluginDataDirectory(
  environment: Readonly<Record<string, string | undefined>>,
  host: "claude" | "codex",
): string | undefined {
  return host === "codex"
    ? (configuredValue(environment["PLUGIN_DATA"]) ??
        configuredValue(environment["CLAUDE_PLUGIN_DATA"]))
    : configuredValue(environment["CLAUDE_PLUGIN_DATA"])
}

export function claudeProjectDirectory(
  environment: { readonly CLAUDE_PROJECT_DIR?: string | undefined },
  fallback: string,
): string {
  return configuredValue(environment.CLAUDE_PROJECT_DIR) ?? fallback
}

export function pluginStateDirectory(): string {
  const dir = configuredValue(process.env["CLAUDE_PLUGIN_DATA"])
  if (dir === undefined) {
    throw new Error("CLAUDE_PLUGIN_DATA is unset; Claude Code sets it for every plugin")
  }
  return dir
}
