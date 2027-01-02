// Runs one CodeGraph read command on a ready tree: the validated argv plus --path <tree>, cwd <tree>, HOME and TMPDIR an
// empty private directory (removed after), a time limit that kills the CLI's whole process group, and a stdout cap (over
// it the answer is refused, never truncated).
import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";

export const QUERY_TIMEOUT_MS = 60_000;
export const STDOUT_CAP = 8 << 20;
const STDERR_CAP = 1 << 20;

// The environment of a read command: the image's locale and the settings that keep CodeGraph quiet and offline, nothing
// else of the service's own environment.
export function queryEnv(home, env = process.env) {
  const out = { PATH: env.PATH || "/usr/bin:/bin", HOME: home, TMPDIR: home, DO_NOT_TRACK: "1", CODEGRAPH_TELEMETRY: "0", NO_COLOR: "1" };
  for (const name of ["LANG", "LC_ALL", "LC_CTYPE", "TZ", "CODEGRAPH_NO_WAL_DEFER"]) if (env[name] !== undefined) out[name] = env[name];
  return out;
}

// { exitCode, stdout (Buffer, or null over the cap), stderr, timedOut, overCap, ms }.
export function runCodegraph({ cli, argv, tree, tmpRoot, timeoutMs = QUERY_TIMEOUT_MS, stdoutCap = STDOUT_CAP, env = process.env }) {
  const started = Date.now();
  const home = fs.mkdtempSync(path.join(tmpRoot, "home-"));
  return new Promise((resolve) => {
    const child = spawn(cli, [...argv, "--path", tree], {
      cwd: tree,
      env: queryEnv(home, env),
      stdio: ["ignore", "pipe", "pipe"],
      detached: true,
    });
    const out = [];
    const err = [];
    let outBytes = 0;
    let errBytes = 0;
    let timedOut = false;
    let overCap = false;
    const killGroup = () => {
      try {
        process.kill(-child.pid, "SIGKILL");
      } catch {}
    };
    const timer = setTimeout(() => {
      timedOut = true;
      killGroup();
    }, timeoutMs);
    child.stdout.on("data", (chunk) => {
      if (overCap) return;
      outBytes += chunk.length;
      if (outBytes > stdoutCap) {
        overCap = true;
        out.length = 0;
        killGroup();
        return;
      }
      out.push(chunk);
    });
    child.stderr.on("data", (chunk) => {
      if (errBytes >= STDERR_CAP) return;
      errBytes += chunk.length;
      err.push(chunk);
    });
    const finish = (exitCode) => {
      clearTimeout(timer);
      killGroup();
      fs.rm(home, { recursive: true, force: true }, () => {
        resolve({
          exitCode,
          stdout: overCap ? null : Buffer.concat(out),
          stderr: Buffer.concat(err).subarray(0, STDERR_CAP),
          timedOut,
          overCap,
          ms: Date.now() - started,
        });
      });
    };
    child.on("error", () => finish(null));
    child.on("close", (code) => finish(code));
  });
}
