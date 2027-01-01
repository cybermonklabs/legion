import { afterEach, describe, expect, test } from "bun:test";
import { execFileSync } from "node:child_process";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { createServer, type Server } from "node:http";
import { createServer as createUnixServer, type Server as NetServer } from "node:net";
import { join } from "node:path";
import { LauncherSavedReportSchema, LauncherSavedWaitSchema } from "@legion/contracts/launcher";
import { type DispatchCliIo, runDispatchCli } from "../dispatch-cli";
import {
  isAgentCommand,
  isDeclareWaitCommand,
  isReportCommand,
  isStartTaskCommand,
  launcherIdentity,
  type PullRequestMeta,
  type QueryPullRequest,
  runAgentCommand,
  runDeclareWaitCommand,
  runReportCommand,
  runStartTaskCommand,
} from "../dispatch-launcher-cli";
import { checkCommitPushed, StreamingCommitMatcher } from "../dispatch-launcher-commit-check";
import { readSavedRequest } from "../dispatch-saved-request";
import type { LauncherWireLine } from "../launcher-client";
import { brokerStandIns } from "./broker-stand-ins";
import {
  AGENT_IDENTITY,
  cleanupAll,
  collectIo,
  echoKeyResponse,
  LAUNCHER_SOCKET_VARIABLE,
  mockLauncherSocket,
  STARTED_TASK,
  tempDir,
  writeStartedTask,
} from "./launcher-test-support";

afterEach(() => cleanupAll());

describe("push check PATH-stub integration (no injected lookups)", () => {
  function makeStubBin(opts: {
    gitStdout: string;
    gitExit: number;
    ghStdout: string;
    ghStderr: string;
    ghExit: number;
  }): { binDir: string; captureDir: string } {
    const captureDir = tempDir();
    const binDir = join(captureDir, "bin");
    mkdirSync(binDir, { recursive: true });

    const gitScript = join(binDir, "git");
    writeFileSync(
      gitScript,
      [
        "#!/bin/sh",
        `printf '%s\\n' "$@" > "${captureDir}/git-argv.txt"`,
        `env > "${captureDir}/git-env.txt"`,
        `printf '%s' '${opts.gitStdout.replace(/'/g, "'\\''")}'`,
        `exit ${opts.gitExit}`,
      ].join("\n") + "\n"
    );
    chmodSync(gitScript, 0o755);

    const ghScript = join(binDir, "gh");
    writeFileSync(
      ghScript,
      [
        "#!/bin/sh",
        `printf '%s\\n' "$@" > "${captureDir}/gh-argv.txt"`,
        `env > "${captureDir}/gh-env.txt"`,
        `printf '%s' '${opts.ghStdout.replace(/'/g, "'\\''")}'`,
        `printf '%s' '${opts.ghStderr.replace(/'/g, "'\\''")}'  >&2`,
        `exit ${opts.ghExit}`,
      ].join("\n") + "\n"
    );
    chmodSync(ghScript, 0o755);

    return { binDir, captureDir };
  }

  function readCapture(captureDir: string, name: string): string {
    const p = join(captureDir, name);
    return existsSync(p) ? readFileSync(p, "utf8") : "";
  }

  function envMap(raw: string): Map<string, string> {
    const m = new Map<string, string>();
    for (const line of raw.split("\n")) {
      const eq = line.indexOf("=");
      if (eq > 0) m.set(line.slice(0, eq), line.slice(eq + 1));
    }
    return m;
  }

  async function runWithStubs(
    body: Record<string, unknown>,
    binDir: string,
    extraEnv?: Record<string, string>
  ): Promise<{
    code: number;
    stderr: string[];
    savedDir: string;
  }> {
    const savedDir = tempDir();
    const { socketPath } = mockLauncherSocket(savedDir);
    writeStartedTask(savedDir);
    const { io, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );

    const origPath = process.env.PATH;
    const origGhToken = process.env.GH_TOKEN;
    const origGithubToken = process.env.GITHUB_TOKEN;
    const origGhConfigDir = process.env.GH_CONFIG_DIR;
    const origXdgConfigHome = process.env.XDG_CONFIG_HOME;
    const origLegionGhOwnersDir = process.env.LEGION_GH_OWNERS_DIR;
    const origLegionGhPath = process.env.LEGION_GH_PATH;
    try {
      process.env.PATH = `${binDir}:${origPath}`;
      if (extraEnv) {
        for (const [k, v] of Object.entries(extraEnv)) {
          process.env[k] = v;
        }
      }
      const code = await runReportCommand(
        ["--body", JSON.stringify(body)],
        {
          [LAUNCHER_SOCKET_VARIABLE]: socketPath,
          DISPATCH_URL: "http://localhost:9999",
          DISPATCH_TOKEN: "tok",
        },
        io
      );
      return { code, stderr, savedDir };
    } finally {
      process.env.PATH = origPath;
      if (origGhToken === undefined) delete process.env.GH_TOKEN;
      else process.env.GH_TOKEN = origGhToken;
      if (origGithubToken === undefined) delete process.env.GITHUB_TOKEN;
      else process.env.GITHUB_TOKEN = origGithubToken;
      if (origGhConfigDir === undefined) delete process.env.GH_CONFIG_DIR;
      else process.env.GH_CONFIG_DIR = origGhConfigDir;
      if (origXdgConfigHome === undefined) delete process.env.XDG_CONFIG_HOME;
      else process.env.XDG_CONFIG_HOME = origXdgConfigHome;
      if (origLegionGhOwnersDir === undefined) delete process.env.LEGION_GH_OWNERS_DIR;
      else process.env.LEGION_GH_OWNERS_DIR = origLegionGhOwnersDir;
      if (origLegionGhPath === undefined) delete process.env.LEGION_GH_PATH;
      else process.env.LEGION_GH_PATH = origLegionGhPath;
    }
  }

  const SYNTH_GH_TOKEN = "gho_synth_test_token_000";
  const SYNTH_GITHUB_TOKEN = "ghp_synth_github_token_111";
  const SYNTH_GH_CONFIG_DIR = "/tmp/synth-gh-config";
  const SYNTH_XDG_CONFIG_HOME = "/tmp/synth-xdg-config";
  const SYNTH_LEGION_GH_OWNERS_DIR = "/tmp/synth-gh-owners";
  const SYNTH_LEGION_GH_PATH = "/tmp/synth-gh-binary";
  const TEST_REPO = "acme/widgets";
  const TEST_PR = 42;
  const TEST_COMMIT = "a".repeat(40);

  test("git stub receives exact URL, --heads flag, noninteractive env, and forwarded auth", async () => {
    const { binDir, captureDir } = makeStubBin({
      gitStdout: `${TEST_COMMIT}\trefs/heads/main\n`,
      gitExit: 0,
      ghStdout: "",
      ghStderr: "",
      ghExit: 1,
    });

    await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir,
      {
        GH_TOKEN: SYNTH_GH_TOKEN,
        GITHUB_TOKEN: SYNTH_GITHUB_TOKEN,
        GH_CONFIG_DIR: SYNTH_GH_CONFIG_DIR,
        XDG_CONFIG_HOME: SYNTH_XDG_CONFIG_HOME,
        LEGION_GH_OWNERS_DIR: SYNTH_LEGION_GH_OWNERS_DIR,
        LEGION_GH_PATH: SYNTH_LEGION_GH_PATH,
      }
    );

    const gitArgv = readCapture(captureDir, "git-argv.txt").trim().split("\n");
    expect(gitArgv).toEqual(["ls-remote", "--heads", "--", `https://github.com/${TEST_REPO}.git`]);

    const gitEnv = envMap(readCapture(captureDir, "git-env.txt"));
    expect(gitEnv.get("GIT_TERMINAL_PROMPT")).toBe("0");
    expect(gitEnv.get("GIT_SSH_COMMAND")).toBe("ssh -o BatchMode=yes -o ConnectTimeout=10");
    expect(gitEnv.get("GH_TOKEN")).toBe(SYNTH_GH_TOKEN);
    expect(gitEnv.get("GITHUB_TOKEN")).toBe(SYNTH_GITHUB_TOKEN);
    expect(gitEnv.get("GH_CONFIG_DIR")).toBe(SYNTH_GH_CONFIG_DIR);
    expect(gitEnv.get("XDG_CONFIG_HOME")).toBe(SYNTH_XDG_CONFIG_HOME);
    expect(gitEnv.get("LEGION_GH_OWNERS_DIR")).toBe(SYNTH_LEGION_GH_OWNERS_DIR);
    expect(gitEnv.get("LEGION_GH_PATH")).toBe(SYNTH_LEGION_GH_PATH);
  });

  test("gh stub receives exact API path, fixed --jq, github.com host, and forwarded auth", async () => {
    const { binDir, captureDir } = makeStubBin({
      gitStdout: "deadbeef\trefs/heads/main\n",
      gitExit: 0,
      ghStdout: JSON.stringify({ merged: true, head_sha: TEST_COMMIT }),
      ghStderr: "",
      ghExit: 0,
    });

    await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir,
      {
        GH_TOKEN: SYNTH_GH_TOKEN,
        GITHUB_TOKEN: SYNTH_GITHUB_TOKEN,
        GH_CONFIG_DIR: SYNTH_GH_CONFIG_DIR,
        XDG_CONFIG_HOME: SYNTH_XDG_CONFIG_HOME,
        LEGION_GH_OWNERS_DIR: SYNTH_LEGION_GH_OWNERS_DIR,
        LEGION_GH_PATH: SYNTH_LEGION_GH_PATH,
      }
    );

    const ghArgv = readCapture(captureDir, "gh-argv.txt").trim().split("\n");
    expect(ghArgv).toEqual([
      "api",
      `repos/${TEST_REPO}/pulls/${TEST_PR}`,
      "--jq",
      "{merged: .merged, head_sha: .head.sha}",
    ]);

    const ghEnv = envMap(readCapture(captureDir, "gh-env.txt"));
    expect(ghEnv.get("GH_HOST")).toBe("github.com");
    expect(ghEnv.get("GH_NO_UPDATE_NOTIFIER")).toBe("1");
    expect(ghEnv.get("GH_PROMPT_DISABLED")).toBe("1");
    expect(ghEnv.get("GH_TOKEN")).toBe(SYNTH_GH_TOKEN);
    expect(ghEnv.get("GITHUB_TOKEN")).toBe(SYNTH_GITHUB_TOKEN);
    expect(ghEnv.get("GH_CONFIG_DIR")).toBe(SYNTH_GH_CONFIG_DIR);
    expect(ghEnv.get("XDG_CONFIG_HOME")).toBe(SYNTH_XDG_CONFIG_HOME);
    expect(ghEnv.get("LEGION_GH_OWNERS_DIR")).toBe(SYNTH_LEGION_GH_OWNERS_DIR);
    expect(ghEnv.get("LEGION_GH_PATH")).toBe(SYNTH_LEGION_GH_PATH);
  });

  test("synthetic secrets absent from stderr diagnostics", async () => {
    const { binDir, captureDir } = makeStubBin({
      gitStdout: "",
      gitExit: 0,
      ghStdout: "",
      ghStderr: "gh: Not Found (HTTP 404)\n",
      ghExit: 1,
    });

    const { stderr } = await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir,
      {
        GH_TOKEN: SYNTH_GH_TOKEN,
        GITHUB_TOKEN: SYNTH_GITHUB_TOKEN,
        GH_CONFIG_DIR: SYNTH_GH_CONFIG_DIR,
        XDG_CONFIG_HOME: SYNTH_XDG_CONFIG_HOME,
      }
    );

    const allStderr = stderr.join("");
    expect(allStderr).toContain("push first");
    expect(allStderr).not.toContain(SYNTH_GH_TOKEN);
    expect(allStderr).not.toContain(SYNTH_GITHUB_TOKEN);
    expect(allStderr).not.toContain(SYNTH_GH_CONFIG_DIR);
    expect(allStderr).not.toContain(SYNTH_XDG_CONFIG_HOME);

    expect(readCapture(captureDir, "gh-argv.txt")).not.toBe("");
  });

  test("synthetic secrets absent from saved request file", async () => {
    const { binDir } = makeStubBin({
      gitStdout: `${TEST_COMMIT}\trefs/heads/main\n`,
      gitExit: 0,
      ghStdout: "",
      ghStderr: "",
      ghExit: 1,
    });

    const { savedDir, code } = await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir,
      {
        GH_TOKEN: SYNTH_GH_TOKEN,
        GITHUB_TOKEN: SYNTH_GITHUB_TOKEN,
        GH_CONFIG_DIR: SYNTH_GH_CONFIG_DIR,
        XDG_CONFIG_HOME: SYNTH_XDG_CONFIG_HOME,
      }
    );

    expect(code).not.toBe(1);
    const savedFiles = readdirSync(savedDir).filter((f) => f.endsWith(".json"));
    expect(savedFiles.length).toBeGreaterThan(0);
    for (const f of savedFiles) {
      const content = readFileSync(join(savedDir, f), "utf8");
      expect(content).not.toContain(SYNTH_GH_TOKEN);
      expect(content).not.toContain(SYNTH_GITHUB_TOKEN);
      expect(content).not.toContain(SYNTH_GH_CONFIG_DIR);
      expect(content).not.toContain(SYNTH_XDG_CONFIG_HOME);
    }
  });

  test("gh 404 produces not_found through the real code path", async () => {
    const { binDir, captureDir } = makeStubBin({
      gitStdout: "deadbeef\trefs/heads/main\n",
      gitExit: 0,
      ghStdout: "",
      ghStderr: "gh: Not Found (HTTP 404)\n",
      ghExit: 1,
    });

    const { code, stderr } = await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir
    );

    expect(code).toBe(1);
    expect(stderr.join("")).toContain("push first");
    expect(readCapture(captureDir, "gh-argv.txt")).not.toBe("");
  });

  test("gh 5xx produces unreachable (report proceeds)", async () => {
    const { binDir, captureDir } = makeStubBin({
      gitStdout: "deadbeef\trefs/heads/main\n",
      gitExit: 0,
      ghStdout: "",
      ghStderr: "gh: Bad Gateway (HTTP 502)\n",
      ghExit: 1,
    });

    const { code, stderr } = await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir
    );

    expect(code).not.toBe(1);
    expect(stderr.join("")).not.toContain("push first");
    expect(readCapture(captureDir, "gh-argv.txt")).not.toBe("");
  });

  test("gh merged match returns merged_head (report proceeds)", async () => {
    const { binDir } = makeStubBin({
      gitStdout: "deadbeef\trefs/heads/main\n",
      gitExit: 0,
      ghStdout: JSON.stringify({ merged: true, head_sha: TEST_COMMIT }),
      ghStderr: "",
      ghExit: 0,
    });

    const { code, stderr } = await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir
    );

    expect(code).not.toBe(1);
    expect(stderr.join("")).not.toContain("push first");
  });

  test("gh bad JSON returns unreachable (report proceeds)", async () => {
    const { binDir } = makeStubBin({
      gitStdout: "deadbeef\trefs/heads/main\n",
      gitExit: 0,
      ghStdout: "not valid json{{{",
      ghStderr: "",
      ghExit: 0,
    });

    const { code, stderr } = await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: TEST_REPO, number: TEST_PR },
        commit: TEST_COMMIT,
      },
      binDir
    );

    expect(code).not.toBe(1);
    expect(stderr.join("")).not.toContain("push first");
  });

  test("tool-provided repository path does not alter the fixed github.com URL prefix", async () => {
    const { binDir, captureDir } = makeStubBin({
      gitStdout: `${TEST_COMMIT}\trefs/heads/main\n`,
      gitExit: 0,
      ghStdout: "",
      ghStderr: "",
      ghExit: 1,
    });

    await runWithStubs(
      {
        outcome: "completed",
        pull_request: { repository: "evil-org/evil-repo", number: 1 },
        commit: TEST_COMMIT,
      },
      binDir
    );

    const gitArgv = readCapture(captureDir, "git-argv.txt").trim().split("\n");
    expect(gitArgv[3]).toBe("https://github.com/evil-org/evil-repo.git");
    expect(gitArgv[0]).toBe("ls-remote");
    expect(gitArgv[1]).toBe("--heads");
    expect(gitArgv[2]).toBe("--");
  });
});

describe("--help, --dry-run and unknown flags before side effects", () => {
  test("dispatch agent --help exits OK without a socket", async () => {
    const { io, stdout, stderr } = collectIo();
    const code = await runAgentCommand(["--help"], {}, io);
    expect(code).toBe(0);
    expect(stdout.join("")).toContain("dispatch agent");
    expect(stderr.join("")).toBe("");
  });

  test("dispatch agent --dry-run exits OK without a socket", async () => {
    const { io, stdout } = collectIo();
    const code = await runAgentCommand(["--dry-run"], {}, io);
    expect(code).toBe(0);
    expect(stdout.join("")).toContain("dry run");
  });

  test("dispatch agent refuses unknown flags", async () => {
    const { io, stderr } = collectIo();
    const code = await runAgentCommand(["--verbose"], {}, io);
    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("unknown flag");
    expect(stderr.join("")).toContain("--verbose");
  });

  test("dispatch start-task --help exits USAGE with replacement guidance", async () => {
    const { io, stdout, stderr } = collectIo();
    const code = await runStartTaskCommand(["--help"], {}, io);
    expect(code).toBe(2);
    expect(stderr.join("")).toContain("dispatch task start");
    expect(stdout.join("")).toBe("");
  });

  test("dispatch start-task --dry-run exits USAGE with replacement guidance", async () => {
    const { io, stderr } = collectIo();
    const code = await runStartTaskCommand(["--dry-run"], {}, io);
    expect(code).toBe(2);
    expect(stderr.join("")).toContain("dispatch task start");
  });

  test("dispatch start-task always exits USAGE with replacement guidance", async () => {
    const { io, stderr } = collectIo();
    const code = await runStartTaskCommand(["--unknown-flag"], {}, io);
    expect(code).toBe(2);
    expect(stderr.join("")).toContain("dispatch task start");
  });

  test("dispatch report --dry-run exits OK without a socket", async () => {
    const { io, stdout } = collectIo();
    const code = await runReportCommand(["--dry-run"], {}, io);
    expect(code).toBe(0);
    expect(stdout.join("")).toContain("dry run");
  });

  test("dispatch report refuses unknown flags", async () => {
    const { io, stderr } = collectIo();
    const code = await runReportCommand(["--body", "{}", "--verbose"], {}, io);
    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("unknown flag");
    expect(stderr.join("")).toContain("--verbose");
  });

  test("dispatch report --help after --body exits OK without side effects", async () => {
    const { io, stdout } = collectIo();
    const code = await runReportCommand(["--body", "{}", "--help"], {}, io);
    expect(code).toBe(0);
    expect(stdout.join("")).toContain("dispatch report");
  });

  test("dispatch declare-wait --dry-run exits OK without a socket", async () => {
    const { io, stdout } = collectIo();
    const code = await runDeclareWaitCommand(
      [
        "--body",
        '{"waiting_on":"x","wake_at":"2026-01-01T00:00:00Z","own_job":false}',
        "--dry-run",
      ],
      {},
      io
    );
    expect(code).toBe(0);
    expect(stdout.join("")).toContain("dry run");
  });

  test("dispatch declare-wait refuses unknown flags", async () => {
    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(["--body", "{}", "--verbose"], {}, io);
    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("unknown flag");
  });

  test("dispatch declare-wait --help after --body exits OK", async () => {
    const { io, stdout } = collectIo();
    const code = await runDeclareWaitCommand(["--body", "{}", "--help"], {}, io);
    expect(code).toBe(0);
    expect(stdout.join("")).toContain("declare-wait");
  });

  test("misspelled option on report is refused", async () => {
    const { io, stderr } = collectIo();
    const code = await runReportCommand(["--boddy", "{}"], {}, io);
    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("unknown flag");
  });

  test("mistyped flag value is not leaked to stderr", async () => {
    const { io, stderr } = collectIo();
    const secretBody = '{"secret":"do-not-print-this-token-12345"}';
    const code = await runReportCommand(["--boddy", secretBody], {}, io);
    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("--boddy");
    expect(errText).not.toContain("do-not-print-this-token-12345");
    expect(errText).not.toContain(secretBody);
  });

  test("--name=value form shows only the flag name, not the value", async () => {
    const { io, stderr } = collectIo();
    const code = await runReportCommand(["--boddy=secret-credential-value"], {}, io);
    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("--boddy");
    expect(errText).not.toContain("secret-credential-value");
  });

  test("--dry-run=true after valid --body is USAGE, not sent", async () => {
    const { io, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" }), "--dry-run=true"],
      {},
      io
    );
    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("--dry-run");
    expect(errText).not.toContain("true");
  });

  test("--body=value is USAGE even with valid JSON", async () => {
    const { io, stderr } = collectIo();
    const code = await runReportCommand(['--body={"outcome":"completed"}'], {}, io);
    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("--body");
    expect(errText).not.toContain("outcome");
  });

  test("--help=1 is USAGE, not help", async () => {
    const { io, stdout, stderr } = collectIo();
    const code = await runReportCommand(["--help=1"], {}, io);
    expect(code).not.toBe(0);
    expect(stdout.join("")).not.toContain("dispatch report");
  });

  test("stray positional after valid --body is USAGE", async () => {
    const { io, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" }), "extra"],
      {},
      io
    );
    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("unexpected argument");
    expect(stderr.join("")).not.toContain("extra");
  });

  test("--body --dry-run=true --body <valid> is USAGE, not sent", async () => {
    const { io, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body", "--dry-run=true", "--body", JSON.stringify({ outcome: "completed" })],
      {},
      io
    );
    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("--body requires a value");
  });

  test("--body --dry-ruun --body <valid> is USAGE", async () => {
    const { io, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body", "--dry-ruun", "--body", JSON.stringify({ outcome: "completed" })],
      {},
      io
    );
    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("--body requires a value");
    expect(errText).toContain("unknown flag: --dry-ruun");
  });

  test("declare-wait --waiting-on --typo --wake-at --bogus is USAGE", async () => {
    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--body", "{}", "--waiting-on", "--typo", "--wake-at", "--bogus"],
      {},
      io
    );
    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("--waiting-on requires a value");
    expect(errText).toContain("--wake-at requires a value");
  });

  test("--body-file - still accepted as stdin sentinel", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stderr } = collectIo();
    Object.assign(io, { readText: () => '{"outcome":"completed"}' });
    const commit = "c".repeat(40);
    const code = await runReportCommand(
      ["--body-file", "-"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(stderr.join("")).not.toContain("requires a value");
    expect(code).toBe(0);
  });
});
