import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

export const versionControlIdentity = {
  JJ_USER: "Legion Test",
  JJ_EMAIL: "legion-test@example.invalid",
} as const;

export const versionControlNames = [
  "HOME",
  "XDG_CONFIG_HOME",
  "JJ_CONFIG",
  "JJ_USER",
  "JJ_EMAIL",
  "GIT_CONFIG_GLOBAL",
  "GIT_CONFIG_NOSYSTEM",
  "GIT_TERMINAL_PROMPT",
] as const;

export function versionControlEnvironment(home: string): Record<string, string> {
  const configHome = join(home, ".config");
  mkdirSync(configHome, { recursive: true });
  const config = join(home, "jj-config.toml");
  writeFileSync(config, "# The test's own jj configuration: nothing of the developer's.\n");
  return {
    HOME: home,
    XDG_CONFIG_HOME: configHome,
    JJ_CONFIG: config,
    GIT_CONFIG_GLOBAL: "/dev/null",
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_TERMINAL_PROMPT: "0",
    ...versionControlIdentity,
  };
}
