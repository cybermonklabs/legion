// Every git call of codegraph-query: no system or global configuration (so no credential helper, URL rewrite or LFS
// filter applies), no prompt, a private HOME, and a caller's token only as an http.extraHeader in the environment
// (GIT_CONFIG_COUNT), never on a command line or in a file.
import { spawn } from "node:child_process";

export function basicHeader(token) {
  return `Authorization: Basic ${Buffer.from(`x-access-token:${token}`).toString("base64")}`;
}

export function gitEnv({ home, token, config = [], extra = {} } = {}) {
  const pairs = [
    ["credential.helper", ""],
    ["core.hooksPath", "/dev/null"],
    ["gc.auto", "0"],
    ...config,
  ];
  if (token) pairs.push(["http.extraHeader", basicHeader(token)]);
  const env = {
    PATH: process.env.PATH || "/usr/bin:/bin",
    HOME: home,
    LC_ALL: "C",
    GIT_TERMINAL_PROMPT: "0",
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: "/dev/null",
    GCM_INTERACTIVE: "never",
    GIT_CONFIG_COUNT: String(pairs.length),
    ...extra,
  };
  pairs.forEach(([key, value], i) => {
    env[`GIT_CONFIG_KEY_${i}`] = key;
    env[`GIT_CONFIG_VALUE_${i}`] = value;
  });
  return env;
}

// Runs git; resolves { code, stdout, stderr, timedOut } (Buffers), never rejects on a nonzero exit.
export function runGit(
  args,
  { gitBinary = "git", cwd, home, token, input, timeoutMs = 300_000, config, extra } = {}
) {
  return new Promise((resolve) => {
    const child = spawn(gitBinary, args, {
      cwd,
      env: gitEnv({ home, token, config, extra }),
      stdio: [input === undefined ? "ignore" : "pipe", "pipe", "pipe"],
    });
    const out = [];
    const err = [];
    let timedOut = false;
    const timer = setTimeout(() => {
      timedOut = true;
      child.kill("SIGKILL");
    }, timeoutMs);
    child.stdout.on("data", (c) => out.push(c));
    child.stderr.on("data", (c) => err.push(c));
    child.on("error", (error) => {
      clearTimeout(timer);
      resolve({
        code: -1,
        stdout: Buffer.alloc(0),
        stderr: Buffer.from(String(error.code || "spawn failed")),
        timedOut,
      });
    });
    child.on("close", (code, signal) => {
      clearTimeout(timer);
      resolve({
        code: code ?? (signal ? 128 : -1),
        stdout: Buffer.concat(out),
        stderr: Buffer.concat(err),
        timedOut,
      });
    });
    if (input !== undefined) {
      child.stdin.on("error", () => {});
      child.stdin.end(input);
    }
  });
}

// Whether git's stderr says the remote refused the credential or hid the repository (GitHub answers 401 to a bad
// token and 404 to a repository the token may not read).
export function refusedByRemote(stderr) {
  return /could not read (Username|Password)|Authentication failed|terminal prompts disabled|not found|returned error: 40[134]|access denied|permission to .* denied/i.test(
    String(stderr)
  );
}
