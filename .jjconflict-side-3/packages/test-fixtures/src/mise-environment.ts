import { cpSync, existsSync, mkdirSync, realpathSync } from "node:fs";
import { homedir } from "node:os";
import path from "node:path";

type CallerMiseEnvironment = {
  MISE_DATA_DIR: string;
  MISE_CONFIG_DIR: string;
  MISE_STATE_DIR: string;
  MISE_NO_ENV: "1";
  MISE_GLOBAL_CONFIG_FILE?: string;
  MISE_SYSTEM_CONFIG_DIR?: string;
  MISE_SYSTEM_CONFIG_FILE?: string;
  MISE_TRUSTED_CONFIG_PATHS?: string;
};

export function callerMiseEnvironment(stateDir: string): CallerMiseEnvironment {
  const env = process.env;
  const home = homedir();
  seedState(stateDir, env, home);
  const value = (name: string) => pathVariable(env, name, home);
  const dataHome = value("XDG_DATA_HOME") ?? under(under(home, ".local"), "share");
  const configHome = value("XDG_CONFIG_HOME") ?? under(home, ".config");
  const globalConfigFile = value("MISE_GLOBAL_CONFIG_FILE") ?? value("MISE_CONFIG_FILE");
  const systemConfigDir = value("MISE_SYSTEM_CONFIG_DIR") ?? value("MISE_SYSTEM_DIR");
  const systemConfigFile = value("MISE_SYSTEM_CONFIG_FILE");
  const trustedConfigPaths = env["MISE_TRUSTED_CONFIG_PATHS"]
    ?.split(path.delimiter)
    .filter((entry) => entry !== "")
    .map((entry) => expand(entry, home))
    .join(path.delimiter);
  return {
    MISE_DATA_DIR: value("MISE_DATA_DIR") ?? under(dataHome, "mise"),
    MISE_CONFIG_DIR: value("MISE_CONFIG_DIR") ?? under(configHome, "mise"),
    MISE_STATE_DIR: stateDir,
    MISE_NO_ENV: "1",
    ...(globalConfigFile === undefined ? {} : { MISE_GLOBAL_CONFIG_FILE: globalConfigFile }),
    ...(systemConfigDir === undefined ? {} : { MISE_SYSTEM_CONFIG_DIR: systemConfigDir }),
    ...(systemConfigFile === undefined ? {} : { MISE_SYSTEM_CONFIG_FILE: systemConfigFile }),
    ...(trustedConfigPaths === undefined ? {} : { MISE_TRUSTED_CONFIG_PATHS: trustedConfigPaths }),
  };
}

const trustRecords = ["trusted-configs", "ignored-configs"];

function seedState(stateDir: string, env: Record<string, string | undefined>, home: string): void {
  const callerState =
    pathVariable(env, "MISE_STATE_DIR", home) ??
    under(
      pathVariable(env, "XDG_STATE_HOME", home) ?? under(under(home, ".local"), "state"),
      "mise"
    );
  mkdirSync(stateDir);
  for (const records of trustRecords) {
    const from = under(callerState, records);
    if (!existsSync(from)) continue;
    cpSync(realpathSync(from), under(stateDir, records), {
      recursive: true,
      verbatimSymlinks: true,
      errorOnExist: true,
      force: false,
    });
  }
}

function pathVariable(
  env: Record<string, string | undefined>,
  name: string,
  home: string
): string | undefined {
  const set = env[name];
  return set === undefined || set === "" ? undefined : expand(set, home);
}

function expand(entry: string, home: string): string {
  if (entry !== "~" && !entry.startsWith("~/")) return entry;
  return entry
    .slice(1)
    .split("/")
    .filter((component) => component !== "" && component !== ".")
    .reduce(under, home);
}

function under(dir: string, name: string): string {
  return dir.endsWith("/") ? `${dir}${name}` : `${dir}/${name}`;
}
