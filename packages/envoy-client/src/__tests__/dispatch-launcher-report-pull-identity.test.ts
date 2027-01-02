import { afterEach, describe, expect, test } from "bun:test";
import { mkdtempSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { createServer as createUnixServer, type Server as NetServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { runReportCommand } from "../dispatch-launcher-report";
import { writeTaskFile } from "../dispatch-saved-request";
import type { LauncherWireLine } from "../launcher-client";
import { LAUNCHER_SOCKET_VARIABLE } from "../launcher-client";

const dirs: string[] = [];
const servers: NetServer[] = [];

afterEach(() => {
  for (const dir of dirs.splice(0)) {
    rmSync(dir, { recursive: true, force: true });
  }
  for (const server of servers.splice(0)) {
    server.close();
  }
});

function tempDir(): string {
  const dir = mkdtempSync(join(tmpdir(), "report-pull-test-"));
  dirs.push(dir);
  return dir;
}

const IDENTITY = {
  issue: "INFRA-100",
  task_key: "do-the-thing",
  team_run: "run-uuid-1",
  role: "implementer",
  session: "test-session-1",
  attempt: "attempt-abc",
  launch: 1,
  binding_id: "bind-xyz",
  saved: "",
};

function mockLauncherSocket(savedDir: string): { socketPath: string; server: NetServer } {
  const socketPath = join(savedDir, "launcher.sock");
  const server = createUnixServer((conn) => {
    let buffer = "";
    conn.on("data", (chunk) => {
      buffer += chunk.toString();
      const lines = buffer.split("\n");
      buffer = lines.pop() ?? "";
      for (const line of lines) {
        if (line.trim() === "") continue;
        try {
          const request = JSON.parse(line);
          const answer: LauncherWireLine = {
            id: request.id,
            state: "ok",
            issue: IDENTITY.issue,
            role: IDENTITY.role,
            session: IDENTITY.session,
            saved: savedDir,
          };
          conn.write(`${JSON.stringify(answer)}\n`);
        } catch {}
      }
    });
  });
  server.listen(socketPath);
  servers.push(server);

  writeTaskFile(savedDir, {
    state: "started",
    issue: IDENTITY.issue,
    task_key: IDENTITY.task_key,
    attempt: IDENTITY.attempt,
    launch: IDENTITY.launch,
    binding_id: IDENTITY.binding_id,
    team_run: IDENTITY.team_run,
    session: IDENTITY.session,
    at: "2027-01-01T00:00:00.000Z",
  });

  return { socketPath, server };
}

type MutableIo = {
  stdout(text: string): void;
  stderr(text: string): void;
  fetchImpl: (...args: Parameters<typeof fetch>) => ReturnType<typeof fetch>;
};

function collectIo(): {
  io: MutableIo;
  stdout: string[];
  stderr: string[];
} {
  const stdout: string[] = [];
  const stderr: string[] = [];
  return {
    io: {
      stdout: (text) => stdout.push(text),
      stderr: (text) => stderr.push(text),
      fetchImpl: fetch,
    },
    stdout,
    stderr,
  };
}

function echoKeyResponse(init: RequestInit | undefined, body: string, status: number): Response {
  const headers: Record<string, string> = {
    "Content-Type": "application/json",
  };
  const reqHeaders = init?.headers;
  if (reqHeaders) {
    const h = new Headers(reqHeaders as HeadersInit);
    const key = h.get("Idempotency-Key");
    if (key) headers["Idempotency-Key"] = key;
  }
  return new Response(body, { status, headers });
}

const REASON_NO_OBSERVATION =
  "Dispatch has no recorded observation of this pull request with both IDs";

const REASON_DIFFERENT_REPO =
  "the recorded observation under this name is from a different repository. " +
  "Dispatch is waiting for the observation in the repository this report must match";

function renameReason(repository: string): string {
  return (
    `Dispatch needs a complete observation under ${repository}. ` +
    "A newer complete observation under that name from another repository keeps the report pending. " +
    "After a rename, confirm a new launch that names the current repository if " +
    "Dispatch cannot establish the old name's repository ID"
  );
}

function goServerError(repo: string, number: number, reason: string): string {
  return (
    `Dispatch cannot confirm the original identity of ${repo}#${number} yet. ` +
    `${reason}. ` +
    "Dispatch records pull request IDs from a GitHub pull_request webhook (/webhook/github). " +
    "Keep this report pending and retry the same submission once Dispatch has the required evidence."
  );
}

function savedRequestFiles(dir: string): string[] {
  return readdirSync(dir).filter(
    (f) =>
      f.endsWith(".json") &&
      !f.endsWith(".answer.json") &&
      !f.endsWith(".lock") &&
      f !== "launcher.sock" &&
      f !== "task.json"
  );
}

function defaultEnv(socketPath: string): Record<string, string> {
  return {
    [LAUNCHER_SOCKET_VARIABLE]: socketPath,
    DISPATCH_URL: "http://localhost:9999",
    DISPATCH_TOKEN: "tok",
  };
}

const CONTROLS_RE = /\p{Cc}/u;

function stderrLine(stderr: string[]): string {
  const raw = stderr.join("");
  return raw.endsWith("\n") ? raw.slice(0, -1) : raw;
}

describe("report 503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE: real message format", () => {
  test("reason 1 (no observation): shows repo, number, actual reason and launcher retry", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    let callCount = 0;
    let sentKey: string | undefined;
    let sentBody: string | undefined;

    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async (_input, init) => {
      callCount++;
      const h = new Headers(init?.headers as HeadersInit);
      sentKey = h.get("Idempotency-Key") ?? undefined;
      sentBody = typeof init?.body === "string" ? init.body : undefined;
      return echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: goServerError("cybermonklabs/legion", 42, REASON_NO_OBSERVATION),
        }),
        503
      );
    };

    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          summary: "completed",
          pull_request: { repository: "cybermonklabs/legion", number: 42 },
        }),
      ],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    expect(callCount).toBe(1);
    const errText = stderr.join("");
    expect(errText).toContain("cybermonklabs/legion#42");
    expect(errText).toContain("cannot confirm the original identity");
    expect(errText).toContain(REASON_NO_OBSERVATION);
    expect(errText).toContain("launcher will retry");
    expect(errText).toContain("wrong number");
    expect(errText).not.toContain("Keep this report pending");
    expect(errText).toContain("If the number is right, end the turn.");
    expect(errText).not.toContain("end the turn without sending again");
    expect(errText.endsWith("\n")).toBe(true);
    expect(CONTROLS_RE.test(errText.slice(0, -1))).toBe(false);

    const stdoutText = stdout.join("");
    const json = JSON.parse(stdoutText.trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(true);
    expect(typeof json.key).toBe("string");

    const savedFiles = savedRequestFiles(dir);
    expect(savedFiles).toHaveLength(1);
    const diskFilename = savedFiles[0]!.replace(/\.json$/, "");
    expect(json.key).toBe(sentKey);
    expect(json.key).toBe(diskFilename);

    const diskContent = JSON.parse(readFileSync(join(dir, savedFiles[0]!), "utf8"));
    expect(diskContent.body).toBe(sentBody);
    expect(diskContent.key).toBe(sentKey);

    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("reason 2 (different repository): shows actual reason with repository explanation", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: goServerError("cybermonklabs/legion", 42, REASON_DIFFERENT_REPO),
        }),
        503
      );

    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          summary: "completed",
          pull_request: { repository: "cybermonklabs/legion", number: 42 },
        }),
      ],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("cybermonklabs/legion#42");
    expect(errText).toContain("cannot confirm the original identity");
    expect(errText).toContain("different repository");
    expect(errText).toContain("Dispatch is waiting for the observation");
    expect(errText).toContain("launcher will retry");
    expect(errText).toContain("wrong number");
    expect(errText).not.toContain("Keep this report pending");
    expect(errText.endsWith("\n")).toBe(true);
    expect(CONTROLS_RE.test(errText.slice(0, -1))).toBe(false);
  });

  test("reason 2 with rename suffix: full reason including rename advice preserved", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const fullReason = REASON_DIFFERENT_REPO + ". " + renameReason("cybermonklabs/legion");

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: goServerError("cybermonklabs/legion", 42, fullReason),
        }),
        503
      );

    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          summary: "completed",
          pull_request: { repository: "cybermonklabs/legion", number: 42 },
        }),
      ],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("cybermonklabs/legion#42");
    expect(errText).toContain("different repository");
    expect(errText).toContain("Dispatch needs a complete observation under cybermonklabs/legion");
    expect(errText).toContain("After a rename");
    expect(errText).toContain("launcher will retry");
    expect(errText).toContain("wrong number");
    expect(errText).not.toContain("Keep this report pending");
  });

  test("a plain error explains the pending pull request and launcher retry", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: "pull request 99 has no recorded event",
        }),
        503
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("HTTP 503");
    expect(errText).toContain("RUN_REPORT_PULL_IDENTITY_UNAVAILABLE");
    expect(errText).toContain("pull request 99 has no recorded event");
    expect(errText).toContain("The report is saved and the launcher will retry");
    expect(errText).toContain(
      "If that is a wrong number, run dispatch report with the correct one."
    );
    expect(errText).toContain("If the number is right, end the turn.");
    expect(errText).not.toContain("end the turn without sending again");
  });

  test("credential in response triggers safe no-answer, not diagnostic", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    const secretToken = "xdp_secret_cred_99";

    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: `Dispatch cannot confirm the original identity of repo#1 yet. Token ${secretToken} invalid.`,
        }),
        503
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("response contained credential");
    expect(errText).not.toContain(secretToken);
    expect(stdout.join("")).not.toContain(secretToken);

    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("generic 503 code gets generic advice, not PR advice", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({ code: "UNAVAILABLE", error: "database is down" }),
        503
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("HTTP 503");
    expect(errText).toContain("UNAVAILABLE");
    expect(errText).toContain("end the turn without sending again");
    expect(errText).not.toContain("launcher will retry");
  });

  test("409 RUN_REPORT_CONFLICT handled separately from pull identity", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_CONFLICT",
          error: "this submission already holds different report facts",
        }),
        409
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      defaultEnv(socketPath),
      io
    );

    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain(
      "Dispatch holds another report of this launch, and this report was not taken."
    );
    expect(errText).not.toContain("No further report is needed");
    expect(errText).not.toContain("launcher will retry");
  });

  test("missing key echo with PULL_IDENTITY code falls to no-answer, not PR advice", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: "pull request 42 has no recorded event",
        }),
        {
          status: 503,
          headers: {
            "Content-Type": "application/json",
            "Idempotency-Key": "wrong-key-not-matching",
          },
        }
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("end the turn without sending again");
    expect(errText).not.toContain("launcher will retry");
  });

  test("corrected number: new report gets its own key, old saved bytes unchanged", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const firstSent: { key?: string; body?: string } = {};
    const { io: io1, stdout: stdout1 } = collectIo();
    io1.fetchImpl = async (_input, init) => {
      const h = new Headers(init?.headers as HeadersInit);
      firstSent.key = h.get("Idempotency-Key") ?? undefined;
      firstSent.body = typeof init?.body === "string" ? init.body : undefined;
      return echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: goServerError("cybermonklabs/legion", 42, REASON_NO_OBSERVATION),
        }),
        503
      );
    };

    const code1 = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          summary: "completed",
          pull_request: { repository: "cybermonklabs/legion", number: 42 },
        }),
      ],
      defaultEnv(socketPath),
      io1
    );
    expect(code1).toBe(0);

    const filesAfterFirst = savedRequestFiles(dir);
    expect(filesAfterFirst).toHaveLength(1);
    const firstFilePath = join(dir, filesAfterFirst[0]!);
    const firstDiskBytes = readFileSync(firstFilePath);
    const firstDisk = JSON.parse(firstDiskBytes.toString("utf8"));
    expect(firstDisk.key).toBe(firstSent.key);
    expect(firstDisk.body).toBe(firstSent.body);

    const secondSent: { key?: string; body?: string } = {};
    const { io: io2, stdout: stdout2 } = collectIo();
    io2.fetchImpl = async (_input, init) => {
      const h = new Headers(init?.headers as HeadersInit);
      secondSent.key = h.get("Idempotency-Key") ?? undefined;
      secondSent.body = typeof init?.body === "string" ? init.body : undefined;
      return echoKeyResponse(init, "{}", 200);
    };

    const code2 = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          summary: "completed",
          pull_request: { repository: "cybermonklabs/legion", number: 43 },
        }),
      ],
      defaultEnv(socketPath),
      io2
    );
    expect(code2).toBe(0);

    expect(secondSent.key).toBeDefined();
    expect(secondSent.key).not.toBe(firstSent.key);

    const filesAfterSecond = savedRequestFiles(dir);
    expect(filesAfterSecond).toHaveLength(2);

    const firstDiskAfter = readFileSync(firstFilePath);
    expect(firstDiskAfter.equals(firstDiskBytes)).toBe(true);

    const secondFileName = filesAfterSecond.find((f) => f !== filesAfterFirst[0]!)!;
    const secondDisk = JSON.parse(readFileSync(join(dir, secondFileName), "utf8"));
    expect(secondDisk.key).toBe(secondSent.key);
    expect(secondDisk.body).toBe(secondSent.body);

    expect(firstDisk.body).not.toBe(secondDisk.body);

    const firstJson1 = JSON.parse(stdout1.join("").trim());
    const secondJson2 = JSON.parse(stdout2.join("").trim());
    expect(firstJson1.key).toBe(firstSent.key);
    expect(secondJson2.key).toBe(secondSent.key);
  });
});

describe("report 503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE: safety regressions", () => {
  test("PR number 0 is not presented as a valid identity", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: goServerError("cybermonklabs/legion", 0, REASON_NO_OBSERVATION),
        }),
        503
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const line = stderrLine(stderr);
    expect(line).not.toContain("legion#0");
    expect(line).not.toContain("Keep this report pending");
    expect(line).toContain("launcher will retry");
    expect(line).toContain("If that is a wrong number, run dispatch report with the correct one.");
    expect(CONTROLS_RE.test(line)).toBe(false);
  });

  test("invalid owner/name with extra slashes is not presented as a valid identity", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: goServerError("bad/path/name", 9, REASON_NO_OBSERVATION),
        }),
        503
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const line = stderrLine(stderr);
    expect(line).not.toContain("bad/path/name#9");
    expect(line).not.toContain("Keep this report pending");
    expect(line).toContain("launcher will retry");
    expect(line).toContain("If that is a wrong number, run dispatch report with the correct one.");
    expect(CONTROLS_RE.test(line)).toBe(false);
  });

  test("dotted identity with extra path segment is not presented as valid", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: goServerError("bad.example/path/name", 9, REASON_NO_OBSERVATION),
        }),
        503
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const line = stderrLine(stderr);
    expect(line).not.toContain("bad.example/path/name#9");
    expect(line).not.toContain("Keep this report pending");
    expect(line).toContain("launcher will retry");
    expect(line).toContain("If that is a wrong number, run dispatch report with the correct one.");
    expect(CONTROLS_RE.test(line)).toBe(false);
  });

  test("360-digit number is not displayed as Infinity or echoed raw", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const largeError = goServerError("valid/repo", 1, REASON_NO_OBSERVATION).replace(
      "#1 yet.",
      "#" + "8".repeat(360) + " yet."
    );

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: largeError,
        }),
        503
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const line = stderrLine(stderr);
    expect(line).not.toContain("#Infinity");
    expect(/8{100}/.test(line)).toBe(false);
    expect(line).not.toContain("Keep this report pending");
    expect(line).toContain("launcher will retry");
    expect(line).toContain("If that is a wrong number, run dispatch report with the correct one.");
    expect(CONTROLS_RE.test(line)).toBe(false);
  });

  test("C0 control characters in error field are stripped from fallback output", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: "unconfirmed\u001b[2Jinjected\nline",
        }),
        503
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const line = stderrLine(stderr);
    expect(CONTROLS_RE.test(line)).toBe(false);
    expect(line).not.toContain("\u001b");
    expect(line).not.toContain("Keep this report pending");
  });

  test("C1 control character in reason field is stripped from parsed diagnostic", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: goServerError("cybermonklabs/legion", 9, "server\u009b2Jreason"),
        }),
        503
      );

    const code = await runReportCommand(
      [
        "--body",
        JSON.stringify({
          summary: "completed",
          pull_request: { repository: "cybermonklabs/legion", number: 9 },
        }),
      ],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const line = stderrLine(stderr);
    expect(CONTROLS_RE.test(line)).toBe(false);
    expect(line).not.toContain("\u009b");
    expect(line).toContain("launcher will retry");
  });

  test("incomplete Go message with conflicting retry is not echoed", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error:
            "Dispatch cannot confirm the original identity of test/repo#11 yet. " +
            "missing reason. Keep this report pending and retry the same submission",
        }),
        503
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const line = stderrLine(stderr);
    expect(line).not.toContain("Keep this report pending");
    expect(line).toContain("launcher will retry");
    expect(line).toContain("If that is a wrong number, run dispatch report with the correct one.");
    expect(CONTROLS_RE.test(line)).toBe(false);
  });

  test("missing error field gives safe fallback without controls", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE" }), 503);

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const line = stderrLine(stderr);
    expect(CONTROLS_RE.test(line)).toBe(false);
    expect(line).not.toContain("Keep this report pending");
  });

  test("escaped credential in JSON response triggers safe no-answer", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    const secretToken = "xprobe_long_synthetic_auth_837";

    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async (_input, init) => {
      let raw = JSON.stringify({
        code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
        error: goServerError("cybermonklabs/legion", 9, secretToken),
      });
      raw = raw.replace("xprobe", "\\u0078probe");
      return echoKeyResponse(init, raw, 503);
    };

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: secretToken,
      },
      io
    );

    expect(code).toBe(0);
    const allOutput = stderr.join("") + stdout.join("");
    expect(allOutput).not.toContain(secretToken);
    expect(allOutput).not.toContain("synthetic_auth_837");
  });

  test("stderr ends with exactly one LF on valid diagnostic", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: goServerError("cybermonklabs/legion", 42, REASON_NO_OBSERVATION),
        }),
        503
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const raw = stderr.join("");
    expect(raw.endsWith("\n")).toBe(true);
    expect(raw.endsWith("\n\n")).toBe(false);
    expect(CONTROLS_RE.test(raw.slice(0, -1))).toBe(false);
  });

  test("stderr ends with exactly one LF on safe identity fallback", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: goServerError("bad/path/name", 9, REASON_NO_OBSERVATION),
        }),
        503
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const raw = stderr.join("");
    expect(raw.endsWith("\n")).toBe(true);
    expect(raw.endsWith("\n\n")).toBe(false);
    expect(CONTROLS_RE.test(raw.slice(0, -1))).toBe(false);
  });

  test("stderr ends with exactly one LF on ordinary fallback", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: "pull request 99 has no recorded event",
        }),
        503
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      defaultEnv(socketPath),
      io
    );

    expect(code).toBe(0);
    const raw = stderr.join("");
    expect(raw.endsWith("\n")).toBe(true);
    expect(raw.endsWith("\n\n")).toBe(false);
    expect(CONTROLS_RE.test(raw.slice(0, -1))).toBe(false);
  });
});
