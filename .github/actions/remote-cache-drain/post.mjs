import { spawnSync } from "node:child_process";
import { accessSync, closeSync, constants, mkdtempSync, openSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, isAbsolute, join } from "node:path";
import { fileURLToPath } from "node:url";

const post = fileURLToPath(import.meta.url);
const here = dirname(post);
const scripts = join(here, "..", "..", "scripts");
const helper = join(here, "..", "setup-bazel", "remote-cache.sh");

function diagnostic(error) {
  const detail = JSON.stringify(String(error.message ?? error)).replaceAll("[", "\\u005b");
  console.error(`remote cache drain did not start: ${detail}`);
  process.exitCode = 1;
}

function report(error) {
  const guarded = Boolean(process.env.CI_LOG_STEP_TOKEN_FILE);
  const writer = guarded ? process.env.CI_LOG_STEP_WRITER : join(scripts, "ci-log-command");
  try {
    if (!writer || !isAbsolute(writer)) {
      throw new Error("CI_LOG_STEP_WRITER must name an absolute executable");
    }
    accessSync(writer, guarded ? constants.X_OK : constants.R_OK);
    const command = guarded ? writer : "/bin/sh";
    const args = guarded ? ["error"] : [writer, "error"];
    const result = spawnSync(command, args, {
      input: `remote cache drain did not start: ${error.message ?? error}`,
      stdio: ["pipe", "inherit", "inherit"],
    });
    if (result.error) throw result.error;
    if (result.status !== 0) throw new Error(`ci-log-command failed with status ${result.status}`);
  } catch (failure) {
    diagnostic(failure);
  }
  process.exitCode = 1;
}

function liveGuard() {
  if (!process.env.CI_LOG_STEP_TOKEN_FILE || !process.env.CI_LOG_STEP_SINK) return false;
  try {
    const fd = openSync(process.env.CI_LOG_STEP_SINK, constants.O_WRONLY | constants.O_NONBLOCK);
    closeSync(fd);
    return true;
  } catch {
    return false;
  }
}

function argumentList(text) {
  // System.Diagnostics.Process.ParseArgumentsIntoList: only double quotes group arguments.
  const args = [];
  let i = 0;
  while (i < text.length) {
    while (text[i] === " " || text[i] === "\t") i++;
    if (i === text.length) break;
    let arg = "", quoted = false;
    while (i < text.length) {
      let slashes = 0;
      while (text[i] === "\\") { slashes++; i++; }
      if (slashes) {
        if (text[i] !== '"') arg += "\\".repeat(slashes);
        else {
          arg += "\\".repeat(Math.floor(slashes / 2));
          if (slashes % 2) { arg += '"'; i++; }
        }
        continue;
      }
      if (text[i] === '"') {
        if (quoted && text[i + 1] === '"') { arg += '"'; i++; }
        else quoted = !quoted;
        i++;
      } else if (!quoted && (text[i] === " " || text[i] === "\t")) {
        break;
      } else {
        arg += text[i++];
      }
    }
    args.push(arg);
  }
  return args;
}

function bootstrap() {
  let temp;
  try {
    const row = readFileSync(join(scripts, "ci-log-templates.txt"), "utf8")
      .split("\n").find(line => line.startsWith("t-bash "));
    if (!row) throw new Error("ci-log-templates.txt has no t-bash template");
    const template = row.slice("t-bash ".length);
    const split = template.indexOf(" ");
    if (split < 0 || !template.includes("{0}")) throw new Error("invalid t-bash template");
    temp = mkdtempSync(join(process.env.RUNNER_TEMP || tmpdir(), "remote-cache-drain-"));
    const script = join(temp, "post.sh");
    const quote = value => `'${value.replaceAll("'", "'\\''")}'`;
    writeFileSync(script, `#!/bin/bash\nexec ${[process.execPath, ...process.execArgv, post].map(quote).join(" ")}\n`,
      { mode: 0o600 });
    const args = argumentList(template.slice(split + 1).replaceAll("{0}", () => script));
    const env = { ...process.env };
    for (const key of ["CI_LOG_STEP_TOKEN_FILE", "CI_LOG_STEP_SINK", "CI_LOG_STEP_WRITER"]) delete env[key];
    const result = spawnSync(template.slice(0, split), args, { stdio: "inherit", env });
    if (result.error) diagnostic(result.error);
    else process.exitCode = result.status ?? 1;
  } catch (error) {
    diagnostic(error);
  } finally {
    if (temp) {
      try {
        rmSync(temp, { recursive: true, force: true });
      } catch (error) {
        if (process.env.CI_LOG_STEP_TOKEN_FILE) report(error);
        else diagnostic(error);
      }
    }
  }
}

const guarded = liveGuard();
if (process.env.GITHUB_ACTIONS === "true" && !guarded) {
  bootstrap();
} else {
  try {
    if (process.env.CI_LOG_STEP_TOKEN_FILE && !guarded) {
      throw new Error("CI_LOG_STEP_SINK does not name a live guard sink");
    }
    const drain = spawnSync("bash", [helper, "drain"], { stdio: "inherit" });
    if (drain.error) report(drain.error);
    else process.exitCode = drain.status ?? 1;
  } catch (error) {
    report(error);
  }
}
