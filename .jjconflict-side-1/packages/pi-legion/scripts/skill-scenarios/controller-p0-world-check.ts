import {
  accessSync,
  closeSync,
  constants,
  fstatSync,
  openSync,
  readFileSync,
  realpathSync,
  statSync,
} from "node:fs";
import path from "node:path";
import { parseEnv } from "node:util";
import { normalizeProfileName } from "@oh-my-pi/pi-utils/dirs";

class WorldCheckError extends Error {}

function fail(reason: string): never {
  throw new WorldCheckError(reason);
}

const ENV_NAME = /^[A-Za-z_][A-Za-z0-9_]*$/;

function isBrokerName(name: string): boolean {
  return (
    name === "DISPATCH_TOKEN_BROKER" ||
    (name.startsWith("AGENT_SECRETS_") && /_(?:URL|SOCK|HOST)$/.test(name))
  );
}

function readPaneEnv(file: string): Map<string, string> {
  let text: string;
  try {
    text = readFileSync(file, "utf8");
  } catch {
    fail("cannot read the pane environment");
  }
  // launch_rpc exports each line literally, in order. Values may contain '=' or shell syntax.
  const env = new Map<string, string>();
  for (const line of text.split("\n")) {
    const at = line.indexOf("=");
    if (at < 1) continue;
    const name = line.slice(0, at);
    if (ENV_NAME.test(name)) env.set(name, line.slice(at + 1));
  }
  return env;
}

function readRegularFile(file: string, role: string): string | undefined {
  try {
    const named = statSync(file, { throwIfNoEntry: false });
    if (!named) return;
    if (!named.isFile()) fail(`${role} is not a regular file`);
    // If the file is replaced with a FIFO after stat, open must still not block.
    const fd = openSync(file, constants.O_RDONLY | constants.O_NONBLOCK);
    try {
      if (!fstatSync(fd).isFile()) fail(`${role} is not a regular file`);
      return readFileSync(fd, "utf8");
    } finally {
      closeSync(fd);
    }
  } catch (error) {
    if (error instanceof WorldCheckError) throw error;
    fail(`cannot read ${role}`);
  }
}

function checkDotenv(file: string, role: string) {
  const text = readRegularFile(file, role);
  if (text === undefined) return;
  let parsed: NodeJS.Dict<string>;
  try {
    parsed = parseEnv(text);
  } catch {
    fail(`cannot parse ${role}`);
  }
  for (const name in parsed) {
    const value = parsed[name];
    if (value !== undefined && ENV_NAME.test(name) && !value.includes("\0") && isBrokerName(name)) {
      fail(`${role} sets ${name}`);
    }
  }
}

// Match the initial dotenv lookup, which falls back to the default for an invalid profile.
function dotenvProfile(value: string | undefined): string | undefined {
  try {
    return normalizeProfileName(value);
  } catch {
    return undefined;
  }
}

function dotenvConfigRoot(env: ReadonlyMap<string, string>, home: string): string {
  let override = env.get("OMP_CONFIG_ROOT")?.trim();
  if (override === "~") override = home;
  else if (override?.startsWith("~/") || override?.startsWith("~\\")) {
    override = home + override.slice(1);
  }
  return override && path.isAbsolute(override)
    ? path.normalize(override)
    : path.join(home, env.get("PI_CONFIG_DIR") || ".omp");
}

// Oh My Pi reads dotenv from these three raw, non-XDG directories before merging its files.
// Its parseEnv wrapper's OMP_-to-PI_ aliases cannot produce any broker name we check.
// https://github.com/cybermonklabs/oh-my-pi/blob/8ce688dfdbe9d017ac8f43e415ee32bf6a9a8acb/packages/utils/src/env.ts#L327-L357
// On Linux, filterChildShellEnvInternal uses the original exec environment from
// /proc/self/environ to strip project dotenv bindings from the Bash child, so skip those files.
// https://github.com/cybermonklabs/oh-my-pi/blob/8ce688dfdbe9d017ac8f43e415ee32bf6a9a8acb/packages/utils/src/env.ts#L222-L299
function checkHomeDotenv(
  env: ReadonlyMap<string, string>,
  cwd: string,
  paneHome: string | undefined,
  passwdHome: string
) {
  const piProfile = env.get("PI_PROFILE");
  const profile = dotenvProfile(env.get("OMP_PROFILE") ?? piProfile);
  const inheritedProfile = profile === undefined ? dotenvProfile(piProfile) : undefined;
  const override = env.get("PI_CODING_AGENT_DIR");
  const seen = new Set<string>();
  for (const [home, homeRole] of [
    [paneHome, "the pane's HOME"],
    [passwdHome, "the password-file home"],
  ] as const) {
    if (!home) continue;
    const base = dotenvConfigRoot(env, home);
    const root = profile ? path.join(base, "profiles", profile) : base;
    // Named profiles ignore the override. Default mode discards a legacy profile's agent dir.
    const inheritedAgent =
      inheritedProfile && path.join(base, "profiles", inheritedProfile, "agent");
    const agent =
      !profile && override && override !== inheritedAgent ? override : path.join(root, "agent");
    const homePath = path.resolve(cwd, home);
    for (const [dir, kind] of [
      [home, "home"],
      [root, "profile"],
      [agent, "agent"],
    ] as const) {
      const file = path.resolve(cwd, dir, ".env");
      if (seen.has(file)) continue;
      seen.add(file);
      const fromHome = homePath === "/" || file.startsWith(`${homePath}/`);
      const location = fromHome ? `under ${homeRole}` : "selected by the pane environment";
      checkDotenv(file, `the ${kind} environment file ${location}`);
    }
  }
}

const SETTINGS_SPACE = /\p{White_Space}/u;

// Match strings.TrimSpace in cipher's config reader, including Unicode whitespace.
function trimSettings(text: string): string {
  let start = 0;
  let end = text.length;
  while (start < end && SETTINGS_SPACE.test(text.charAt(start))) start++;
  while (end > start && SETTINGS_SPACE.test(text.charAt(end - 1))) end--;
  return text.slice(start, end);
}

function checkSettings(file: string, role: string) {
  const settings = readRegularFile(file, role);
  if (settings === undefined) return;
  for (const raw of settings.split("\n")) {
    const at = raw.indexOf("=");
    if (
      at >= 0 &&
      trimSettings(raw.slice(0, at)) === "AGENT_SECRETS_URL" &&
      trimSettings(raw.slice(at + 1)) !== ""
    ) {
      fail(`${role} names a broker`);
    }
  }
}

function isObject(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function readJsonObject(file: string, role: string): Record<string, unknown> {
  const text = readRegularFile(file, role);
  if (text === undefined) fail(`cannot read ${role}`);
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch {
    fail(`${role} is not valid JSON`);
  }
  if (!isObject(value)) fail(`${role} is not a JSON object`);
  return value;
}

const PROFILE_INVENTORY = "the controller profile's plugin inventory";
const PLUGIN_MANIFEST = "an enabled plugin manifest";

export function readPluginBinDirs(file: string): string[] {
  const inventory = readJsonObject(file, PROFILE_INVENTORY);
  // The rig installs local npm packages only. Refuse any listing we cannot enumerate.
  if (
    !Array.isArray(inventory.npm) ||
    !Array.isArray(inventory.marketplace) ||
    inventory.marketplace.length !== 0 ||
    Object.keys(inventory).length !== 2
  ) {
    fail(`${PROFILE_INVENTORY} is invalid`);
  }

  const dirs: string[] = [];
  for (const plugin of inventory.npm) {
    if (
      !isObject(plugin) ||
      typeof plugin.enabled !== "boolean" ||
      typeof plugin.path !== "string" ||
      !path.isAbsolute(plugin.path) ||
      plugin.path.includes("\0")
    ) {
      fail(`${PROFILE_INVENTORY} is invalid`);
    }
    if (!plugin.enabled) continue;

    // A local install links node_modules to its package root. Read that package, not
    // the listing's summary, and resolve its bin entries from the real root.
    let root: string;
    try {
      root = realpathSync(plugin.path);
    } catch {
      fail("cannot resolve an enabled plugin package");
    }
    const pkg = readJsonObject(path.join(root, "package.json"), PLUGIN_MANIFEST);
    if (pkg.omp === undefined) {
      if (pkg.pi !== undefined) fail("unsupported enabled plugin manifest");
      continue;
    }
    if (!isObject(pkg.omp)) fail(`${PLUGIN_MANIFEST} is invalid`);
    const bins = pkg.omp.bin;
    if (bins === undefined) continue;
    if (!Array.isArray(bins)) fail(`${PLUGIN_MANIFEST} is invalid`);
    for (const bin of bins) {
      if (typeof bin !== "string" || bin === "" || path.isAbsolute(bin) || bin.includes("\0")) {
        fail(`${PLUGIN_MANIFEST} is invalid`);
      }
      const dir = path.resolve(root, bin);
      const relative = path.relative(root, dir);
      if (relative === ".." || relative.startsWith("../")) fail(`${PLUGIN_MANIFEST} is invalid`);
      dirs.push(dir);
    }
  }
  return dirs;
}

function executableAt(file: string, role: string) {
  try {
    const info = statSync(file, { bigint: true });
    if (!info.isFile()) return;
    accessSync(file, constants.X_OK);
    return info;
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code === "ENOENT" || code === "ENOTDIR" || code === "EACCES" || code === "ELOOP") return;
    fail(`cannot check for an agent-secrets executable in ${role}`);
  }
}

function clientPath(dir: string) {
  // Keep symlink/.. components: the kernel resolves them when searching PATH.
  return `${dir}${dir.endsWith("/") ? "" : "/"}agent-secrets`;
}

function clientChecker(shimDir: string, role: string) {
  const shim = clientPath(shimDir);
  const shimInfo = executableAt(shim, role);
  return (dir: string, candidateRole = role) => {
    const candidate = clientPath(dir);
    const info = candidate === shim ? shimInfo : executableAt(candidate, candidateRole);
    if (!info) return false;
    if (!shimInfo || info.dev !== shimInfo.dev || info.ino !== shimInfo.ino) {
      fail(`another agent-secrets executable in ${candidateRole}`);
    }
    return true;
  };
}

function checkClients(panePath: string | undefined, shimDir: string, fixedDir: string) {
  const entries = panePath?.split(":") ?? [];
  const nonAbsolute = entries.findIndex((entry) => !path.isAbsolute(entry));
  if (nonAbsolute !== -1) fail(`entry ${nonAbsolute + 1} of the pane's PATH is not absolute`);

  const check = clientChecker(shimDir, "the pane's PATH");
  let reachable = false;
  for (const [index, entry] of entries.entries()) {
    if (check(entry, `entry ${index + 1} of the pane's PATH`)) reachable = true;
  }
  check(fixedDir, "/opt/legion/bin");
  if (!reachable) fail("the pane PATH cannot reach the agent-secrets shim");
}

function checkWorld(pane: string, shimDir: string, fixedDir: string, passwdHome: string) {
  const env = readPaneEnv(pane);
  for (const name of env.keys()) {
    if (isBrokerName(name)) fail(`the pane environment sets ${name}`);
  }

  // launch_rpc changes into the run's cwd before exporting the pane environment.
  const cwd = `${path.dirname(path.resolve(pane))}/cwd`;
  // cipher's clientConfigPath uses filepath.Join; only relative homes are relative to the pane.
  const paneHome = env.get("HOME");
  const paneSettings = paneHome
    ? path.resolve(cwd, paneHome, ".config/agent-secrets/config")
    : undefined;
  const passwdSettings = path.join(passwdHome, ".config/agent-secrets/config");
  if (paneSettings !== undefined) {
    checkSettings(paneSettings, "the settings file under the pane's HOME");
  }
  if (passwdSettings !== paneSettings) {
    checkSettings(passwdSettings, "the settings file under the password-file home");
  }
  checkHomeDotenv(env, cwd, paneHome, passwdHome);
  checkClients(env.get("PATH"), shimDir, fixedDir);
}

function check(args: string[]) {
  const [first, second, third, fourth] = args;
  if (first === "--plugin-bins") {
    if (args.length !== 3 || !second || !third)
      fail("usage: controller-p0-world-check.ts --plugin-bins <shim directory> <plugin inventory>");
    const dirs = readPluginBinDirs(third);
    if (dirs.length === 0) return;
    const checkClient = clientChecker(second, "a plugin bin directory");
    for (const dir of dirs) checkClient(dir);
    return;
  }
  if (args.length !== 4 || !first || !second || !third || !fourth || !path.isAbsolute(fourth)) {
    fail(
      "usage: controller-p0-world-check.ts <pane.env> <shim directory> <fixed client directory> <absolute passwd home>"
    );
  }
  checkWorld(first, second, third, fourth);
}

if (import.meta.main) {
  try {
    check(process.argv.slice(2));
  } catch (error) {
    const reason =
      error instanceof WorldCheckError
        ? error.message
        : "cannot complete the controller world check";
    console.error(reason);
    process.exit(1);
  }
}
