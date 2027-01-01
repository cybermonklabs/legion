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
} from "../dispatch-launcher-cli";
import { checkCommitPushed, StreamingCommitMatcher } from "../dispatch-launcher-commit-check";
import { runTaskStartCommand } from "../dispatch-launcher-task-start-command";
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

const TASK_IDENTITY = {
  issue: STARTED_TASK.issue,
  task_key: STARTED_TASK.task_key,
  attempt: STARTED_TASK.attempt,
  launch: STARTED_TASK.launch,
  binding_id: STARTED_TASK.binding_id,
  team_run: STARTED_TASK.team_run,
};

describe("report resilience across failures", () => {
  test("report 5xx: single PUT, saved request preserves the original body for later delivery", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    let putCount = 0;
    const { io, stdout } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) => {
        putCount++;
        return echoKeyResponse(init, JSON.stringify({ code: "UNAVAILABLE" }), 503);
      },
      { preconnect(): void {} }
    );

    const reportBody = { outcome: "completed", summary: "run passed" };
    const code = await runReportCommand(
      ["--body", JSON.stringify(reportBody)],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(putCount).toBe(1);

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock" &&
        f !== "task.json"
    );
    expect(savedFiles.length).toBe(1);
    const saved = readSavedRequest(join(dir, savedFiles[0]));
    const recoveredBody = JSON.parse(saved.body);
    expect(recoveredBody.outcome).toBe("completed");
    expect(recoveredBody.summary).toBe("run passed");

    const rawBytes = readFileSync(join(dir, savedFiles[0]), "utf8");
    expect(rawBytes).not.toContain("tok");

    expect(stdout.join("")).toMatch(/saved/i);
  });

  test("shorter report succeeds after one exceeding the size limit", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const bigBody = JSON.stringify({ outcome: "completed", padding: "x".repeat(983000) });
    const { io: io1, stderr: stderr1 } = collectIo();
    io1.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );

    const code1 = await runReportCommand(
      ["--body", bigBody],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io1
    );
    expect(code1).toBe(1);
    expect(stderr1.join("")).toContain("983040");
    const savedAfterBig = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".answer.json") && f !== "task.json"
    );
    expect(savedAfterBig).toHaveLength(0);

    const { io: io2, stdout: stdout2 } = collectIo();
    io2.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200),
      { preconnect(): void {} }
    );

    const code2 = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io2
    );
    expect(code2).toBe(0);
    const savedAfterSmall = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".answer.json") && f !== "task.json"
    );
    expect(savedAfterSmall.length).toBeGreaterThan(0);
    expect(stdout2.join("")).not.toBe("");
  });
});

describe("--body-file for report and declare-wait", () => {
  test("report --body-file reads from readText", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const bodyContent = JSON.stringify({ outcome: "completed" });
    const { io, stdout } = collectIo();
    (io as Record<string, unknown>).readText = (_path: string) => bodyContent;
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200);

    const code = await runReportCommand(
      ["--body-file", "-"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const jsonLine = stdout.join("").trim().split("\n").pop()!;
    const parsed = JSON.parse(jsonLine);
    expect(parsed.saved).toBe(true);
    expect(parsed.sent).toBe(true);
  });

  test("report --body and --body-file together is refused", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body", "{}", "--body-file", "-"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(2);
    expect(stderr.join("")).toContain("--body and --body-file both set body");
  });

  test("report --body-file without readText is refused", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body-file", "-"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(2);
    expect(stderr.join("")).toContain("--body-file is not available");
  });

  test("declare-wait --body-file reads from readText", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const bodyContent = JSON.stringify({
      waiting_on: "test",
      wake_at: "2026-12-29T12:00:00Z",
      own_job: false,
    });
    const { io, stdout } = collectIo();
    (io as Record<string, unknown>).readText = (_path: string) => bodyContent;

    const code = await runDeclareWaitCommand(
      ["--body-file", "-"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const jsonLine = stdout.join("").trim().split("\n").pop()!;
    const parsed = JSON.parse(jsonLine);
    expect(parsed.saved).toBe(true);
  });

  test("declare-wait --body and --body-file together is refused", async () => {
    const { io, stderr } = collectIo();
    const code = await runDeclareWaitCommand(
      ["--body", "{}", "--body-file", "-"],
      { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" },
      io
    );

    expect(code).toBe(2);
    expect(stderr.join("")).toContain("--body and --body-file both set body");
  });

  test("declare-wait --body-file with --waiting-on is refused", async () => {
    const { io, stderr } = collectIo();
    (io as Record<string, unknown>).readText = () => "{}";
    const code = await runDeclareWaitCommand(
      ["--body-file", "-", "--waiting-on", "test"],
      { DISPATCH_URL: "http://localhost:9999", DISPATCH_TOKEN: "tok" },
      io
    );

    expect(code).toBe(2);
    expect(stderr.join("")).toContain("--body-file cannot be combined");
  });
});

describe("repository normalization strips .git and spaces", () => {
  test("report normalizes repository.git to repository", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    let capturedRepo = "";
    const { io } = collectIo();
    Object.assign(io, {
      resolveGitRemote: (repo: string) => {
        capturedRepo = repo;
        return `https://github.com/${repo}.git`;
      },
    });
    const commit = "a".repeat(40);
    await runReportCommand(
      [
        "--body",
        JSON.stringify({
          outcome: "completed",
          pull_request: { repository: "owner/repo.git", number: 1 },
          commit,
        }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(capturedRepo).toBe("owner/repo");
  });

  test("report normalizes trimmed repository", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    let capturedRepo = "";
    const { io } = collectIo();
    Object.assign(io, {
      resolveGitRemote: (repo: string) => {
        capturedRepo = repo;
        return `https://github.com/${repo}.git`;
      },
    });
    const commit = "b".repeat(40);
    await runReportCommand(
      [
        "--body",
        JSON.stringify({
          outcome: "completed",
          pull_request: { repository: " owner/repo ", number: 1 },
          commit,
        }),
      ],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(capturedRepo).toBe("owner/repo");
  });
});

describe("report message says launcher will send it", () => {
  test("saved report on credential failure says launcher will send it", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stdout, stderr } = collectIo();

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
      },
      io
    );

    expect(code).toBe(0);
    const allStderr = stderr.join("");
    expect(allStderr).toContain("the report is saved and the launcher will send it");
    expect(allStderr).toContain("end the turn without sending again");
    expect(allStderr).not.toContain("delivery pending");
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
  });
});

describe("saveAnswer failure surfaces permanent refusal", () => {
  test("positive control: answer file written when directory is writable", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(init, JSON.stringify({ ok: true }), 200),
      { preconnect(): void {} }
    );

    await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles.length).toBe(1);
  });

  test("403 refusal is not hidden when answer save fails", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) => {
        chmodSync(dir, 0o555);
        return echoKeyResponse(init, JSON.stringify({ error: "forbidden" }), 403);
      },
      { preconnect(): void {} }
    );

    try {
      const code = await runReportCommand(
        ["--body", JSON.stringify({ outcome: "completed" })],
        {
          [LAUNCHER_SOCKET_VARIABLE]: socketPath,
          DISPATCH_URL: "http://localhost:9999",
          DISPATCH_TOKEN: "tok",
        },
        io
      );
      expect(code).not.toBe(0);
      expect(stderr.join("")).toContain("403");

      const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
      expect(answerFiles.length).toBe(0);
    } finally {
      chmodSync(dir, 0o755);
    }
  });

  test("422 refusal is not hidden when answer save fails", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) => {
        chmodSync(dir, 0o555);
        return echoKeyResponse(
          init,
          JSON.stringify({ code: "VALIDATION_ERROR", error: "body is not valid" }),
          422
        );
      },
      { preconnect(): void {} }
    );

    try {
      const code = await runReportCommand(
        ["--body", JSON.stringify({ outcome: "completed" })],
        {
          [LAUNCHER_SOCKET_VARIABLE]: socketPath,
          DISPATCH_URL: "http://localhost:9999",
          DISPATCH_TOKEN: "tok",
        },
        io
      );
      expect(code).not.toBe(0);
      const errText = stderr.join("");
      expect(errText).toContain("422");
      expect(errText).toContain("body is not valid");
      expect(errText).not.toContain("delivery pending");
      expect(errText).not.toContain("the report is saved");
      const json = JSON.parse(stdout.join("").trim());
      expect(json.status).toBe(422);
      expect(json.sent).toBe(true);
      const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
      expect(answerFiles.length).toBe(0);
    } finally {
      chmodSync(dir, 0o755);
    }
  });

  test("2xx save failure keeps pending advice and exits OK", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) => {
        chmodSync(dir, 0o555);
        return echoKeyResponse(init, JSON.stringify({ ok: true }), 200);
      },
      { preconnect(): void {} }
    );

    try {
      const code = await runReportCommand(
        ["--body", JSON.stringify({ outcome: "completed" })],
        {
          [LAUNCHER_SOCKET_VARIABLE]: socketPath,
          DISPATCH_URL: "http://localhost:9999",
          DISPATCH_TOKEN: "tok",
        },
        io
      );
      expect(code).toBe(0);
      const errText = stderr.join("");
      expect(errText).toContain("answer save failed");
      expect(errText).toContain("the report is saved and the launcher will send it");
      expect(errText).toContain("end the turn without sending again");
      const json = JSON.parse(stdout.join("").trim());
      expect(json.saved).toBe(true);
      expect(json.sent).toBe(true);
    } finally {
      chmodSync(dir, 0o755);
    }
  });

  test("401 with error detail shows HTTP 401 and sanitized reason", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const secretToken = "super-secret-credential-xyz";
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) =>
        echoKeyResponse(
          init,
          JSON.stringify({
            code: "UNAUTHORIZED",
            error: `token ${secretToken} is expired`,
          }),
          401
        ),
      { preconnect(): void {} }
    );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ outcome: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("HTTP 401");
    expect(errText).toContain("UNAUTHORIZED");
    expect(errText).toContain("[REDACTED]");
    expect(errText).not.toContain(secretToken);
    expect(errText).toContain("the report is saved and the launcher will send it");
    expect(errText).toContain("end the turn without sending again");
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(false);
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });
});

describe("injectable retry delay for task start", () => {
  function mayStartSocket(dir: string) {
    return mockLauncherSocket(dir, (kind) => {
      return {
        id: "",
        state: "ok",
        role: AGENT_IDENTITY.role,
        session: AGENT_IDENTITY.session,
        saved: dir,
      };
    });
  }

  test("sleepImpl receives exponential backoff delays and fresh credentials per retry", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const delays: number[] = [];
    const receivedAuths: string[] = [];
    let callCount = 0;

    const { io, stdout } = collectIo();
    io.fetchImpl = async (_url: string | URL | Request, init?: RequestInit) => {
      callCount++;
      const auth = (init?.headers as Record<string, string> | undefined)?.Authorization ?? "";
      receivedAuths.push(auth);
      if (callCount <= 3) {
        return new Response("retry", { status: 503 });
      }
      return new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "done", read_at: "2026-12-29T10:00:00Z" }),
        {
          status: 200,
        }
      );
    };
    Object.assign(io, {
      sleepImpl: async (ms: number) => {
        delays.push(ms);
      },
    });

    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(stdout.join("")).toBe("done");
    expect(callCount).toBe(4);
    expect(delays).toEqual([1000, 2000, 4000]);
    expect(receivedAuths.length).toBe(4);
  });

  test("without sleepImpl production sleep is used (default path compiles)", async () => {
    const dir = tempDir();
    const { socketPath } = mayStartSocket(dir);

    const { io, stdout } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({ ...TASK_IDENTITY, text: "immediate", read_at: "2026-12-29T10:00:00Z" }),
        {
          status: 200,
        }
      );

    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    expect(stdout.join("")).toBe("immediate");
  });
});
