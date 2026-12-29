export function configuredValue(value: string | undefined): string | undefined {
  return value !== undefined && value.trim().length > 0 ? value : undefined;
}

export function pluginDataDirectory(
  environment: Readonly<Record<string, string | undefined>>,
  host: "claude" | "codex"
): string | undefined {
  return host === "codex"
    ? (configuredValue(environment.PLUGIN_DATA) ?? configuredValue(environment.CLAUDE_PLUGIN_DATA))
    : configuredValue(environment.CLAUDE_PLUGIN_DATA);
}

export function claudeProjectDirectory(
  environment: { readonly CLAUDE_PROJECT_DIR?: string | undefined },
  fallback: string
): string {
  return configuredValue(environment.CLAUDE_PROJECT_DIR) ?? fallback;
}

export function pluginStateDirectory(): string {
  const dir = configuredValue(process.env.CLAUDE_PLUGIN_DATA);
  if (dir === undefined) {
    throw new Error("CLAUDE_PLUGIN_DATA is unset; Claude Code sets it for every plugin");
  }
  return dir;
}
