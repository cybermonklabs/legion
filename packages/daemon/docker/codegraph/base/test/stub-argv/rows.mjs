// Shared steps of the rows that run intercept with ./codegraph, the argv stub, in place of CodeGraph's launcher.
import { execFileSync, spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { HERE, LISTED, run, TOOL, tmpdir, writeConfig } from "../helpers.mjs";

export const STUB = path.join(path.dirname(fileURLToPath(import.meta.url)), "codegraph");
export const AGENT_INFRA_ONLY = { revision: 0, sources: [LISTED.sources[1]] };
const CODEGRAPH_DIR = path.join(HERE, "..", "..");

// The image's codegraph as worker.Dockerfile lays it out: the launcher as bin/codegraph (a copy, since it finds
// libexec beside its own real path), the lock helper and CodeGraph's CLI (the argv stub) in libexec, and the
// codegraph-base and intercept of the tool at root (test/mutant.mjs's shape) in libexec/codegraph-base.
// { codegraph, lock }: the launcher, and a pod build lock path of the image's own.
export function launcherImage(root) {
  const image = tmpdir("cgb-image.");
  const bin = path.join(image, "bin");
  const libexec = path.join(image, "libexec");
  fs.mkdirSync(bin);
  fs.mkdirSync(path.join(libexec, "codegraph-base"), { recursive: true });
  fs.copyFileSync(path.join(CODEGRAPH_DIR, "codegraph-launcher.sh"), path.join(bin, "codegraph"));
  fs.chmodSync(path.join(bin, "codegraph"), 0o755);
  fs.copyFileSync(
    path.join(CODEGRAPH_DIR, "codegraph-build-lock.py"),
    path.join(libexec, "codegraph-build-lock.py")
  );
  fs.symlinkSync(STUB, path.join(libexec, "codegraph"));
  for (const name of ["codegraph-base", "intercept"])
    fs.symlinkSync(path.join(root, name), path.join(libexec, "codegraph-base", name));
  return {
    codegraph: path.join(bin, "codegraph"),
    lock: path.join(image, "codegraph-full-build.lock"),
  };
}

// e with the argv stub as CodeGraph's launcher. calls() is what the stub ran, in order: { pid, cwd, args }.
export function withStub(e) {
  const log = path.join(tmpdir("cgb-argv."), "argv.log");
  return {
    env: { ...e, CODEGRAPH_BASE_CLI: STUB, STUB_ARGV_LOG: log },
    calls: () =>
      fs.existsSync(log)
        ? fs.readFileSync(log, "utf8").split("\n").filter(Boolean).map(JSON.parse)
        : [],
    clear: () => fs.rmSync(log, { force: true }),
  };
}

// e whose baked list names agent-infra alone, at revision 0, so that only a bucket's or the held list names legion.
export function bakedWithoutLegion(e) {
  return { ...e, CODEGRAPH_BASE_CONFIG: writeConfig(tmpdir(), AGENT_INFRA_ONLY) };
}

// Runs intercept with args: { code, pid, stdout, stderr }; pid is the process the runner started.
export function intercept(args, env, { cwd } = {}) {
  const result = spawnSync(
    process.execPath,
    ["--disable-warning=ExperimentalWarning", TOOL, "intercept", ...args],
    { env, cwd, encoding: "utf8" }
  );
  return { code: result.status, pid: result.pid, stdout: result.stdout, stderr: result.stderr };
}

// count-full-builds' total over checkouts since the RFC 3339 time since: a number, or "UNKNOWN".
export function fullBuilds(env, since, ...checkouts) {
  return run(["count-full-builds", "--since", since, ...checkouts], env).json?.total;
}

// The commands among calls that CodeGraph 1.6.4 runs as a full build, read here from the argument lists alone: init
// and index, past the color flags and one -- before the command.
export function initOrIndex(calls) {
  return calls.filter(({ args }) => {
    const words = args.filter((a) => a !== "--color" && a !== "--no-color");
    const command = words[0] === "--" ? words[1] : words[0];
    return command === "init" || command === "index";
  });
}

// A clone of source at commit in dest (a path that may start with -), with source's origin URL as its own.
export function cloneAt(source, commit, dest) {
  const gitEnv = {
    ...process.env,
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: "/dev/null",
  };
  execFileSync("git", ["clone", "--quiet", "--no-checkout", "--", source, dest], {
    env: gitEnv,
    stdio: "ignore",
  });
  execFileSync("git", ["-C", dest, "checkout", "--quiet", "--detach", commit], {
    env: gitEnv,
    stdio: "ignore",
  });
  const origin = execFileSync("git", ["-C", source, "config", "--get", "remote.origin.url"], {
    env: gitEnv,
    encoding: "utf8",
  }).trim();
  execFileSync("git", ["-C", dest, "remote", "set-url", "origin", origin], { env: gitEnv });
  return dest;
}
