// Runs one CodeGraph read command on a ready tree: the validated argv plus --path <tree>, cwd <tree>, HOME and TMPDIR an
// empty private directory (removed after), a time limit that kills the CLI's whole process group, and caps on stdout
// and stderr (over either the answer is refused, never truncated: an answer carries both unchanged). While the CLI runs,
// the tree's database is read once from start to end (see readThrough).
import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";

export const QUERY_TIMEOUT_MS = 60_000;
export const STDOUT_CAP = 8 << 20;
export const STDERR_CAP = 1 << 20;

// The CLI reads its database in thousands of small random reads. On a cold page cache each one waits on the /data
// volume (pd-balanced), so in the production pod `explore expect --max-files 3` on a 4.7 GB legion database took 93.9 s,
// past the time limit (72k reads from disk, 405 MB), where a warm run takes 18.3 s. A sequential read of the whole file
// beside the CLI fills the page cache at the volume's streaming rate (4.7 GB in 13.7 s): a cold run then took 29.2 s.
// dd runs it in its own process; it stops with the CLI, and its failure (no database) changes nothing.
function readThrough(tree, env) {
  const db = path.join(tree, ".codegraph", "codegraph.db");
  const reader = spawn("dd", [`if=${db}`, "of=/dev/null", "bs=8M"], {
    stdio: "ignore",
    env: { PATH: env.PATH || "/usr/bin:/bin" },
  });
  reader.on("error", () => {});
  return () => {
    try {
      reader.kill("SIGKILL");
    } catch {}
  };
}

// The environment of every CodeGraph process of the service (read commands and the build Job's init): the variables the
// Legion worker image sets that CodeGraph or git read, set here explicitly, plus no system or global git configuration,
// exactly as the acceptance's reference runs have it. Nothing else of the service's own environment passes.
export function codegraphEnv(home, env = process.env) {
  return {
    PATH: env.PATH || "/usr/bin:/bin",
    HOME: home,
    TMPDIR: home,
    LANG: "C.UTF-8",
    LC_ALL: "C.UTF-8",
    CODEGRAPH_NO_WAL_DEFER: "1",
    DO_NOT_TRACK: "1",
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: "/dev/null",
  };
}

// { exitCode, stdout, stderr (Buffers, or null over a cap), timedOut, overCap, ms }.
export function runCodegraph({
  cli,
  argv,
  tree,
  tmpRoot,
  timeoutMs = QUERY_TIMEOUT_MS,
  stdoutCap = STDOUT_CAP,
  stderrCap = STDERR_CAP,
  env = process.env,
}) {
  const started = Date.now();
  const home = fs.mkdtempSync(path.join(tmpRoot, "home-"));
  return new Promise((resolve) => {
    const child = spawn(cli, [...argv, "--path", tree], {
      cwd: tree,
      env: codegraphEnv(home, env),
      stdio: ["ignore", "pipe", "pipe"],
      detached: true,
    });
    const stopReading = readThrough(tree, env);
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
    const overflow = () => {
      overCap = true;
      out.length = 0;
      err.length = 0;
      killGroup();
    };
    child.stdout.on("data", (chunk) => {
      if (overCap) return;
      outBytes += chunk.length;
      if (outBytes > stdoutCap) return overflow();
      out.push(chunk);
    });
    child.stderr.on("data", (chunk) => {
      if (overCap) return;
      errBytes += chunk.length;
      if (errBytes > stderrCap) return overflow();
      err.push(chunk);
    });
    const finish = (exitCode) => {
      clearTimeout(timer);
      killGroup();
      stopReading();
      fs.rm(home, { recursive: true, force: true }, () => {
        resolve({
          exitCode,
          stdout: overCap ? null : Buffer.concat(out),
          stderr: overCap ? null : Buffer.concat(err),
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
