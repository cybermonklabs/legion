import { afterEach, describe, expect, test } from "bun:test";
import { chmodSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { runDeclareWaitCommand, runReportCommand } from "../dispatch-launcher-cli";
import {
  cleanupAll,
  collectIo,
  echoKeyResponse,
  LAUNCHER_SOCKET_VARIABLE,
  mockLauncherSocket,
  tempDir,
  writeStartedTask,
} from "./launcher-test-support";

afterEach(() => cleanupAll());

const HELD_ELSEWHERE = "Dispatch holds another report of this launch";
const UNSEEN =
  "Dispatch holds another report of this launch, and this report was not taken. This command cannot see what that report says. Unless you know that it says what this one says, tell your architect now what is right, and end your turn.";

describe("report sends once, launcher files after", () => {
  test("report historical notice does not mention present launch", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ status: "historical" }), 200);

    await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    const errText = stderr.join("");
    expect(errText).toContain("the launch is over");
    expect(errText).toContain("the report is saved and the launcher will send it");
    expect(errText).toContain("end the turn without sending again");
    expect(errText).not.toContain("present launch");
    expect(errText).not.toContain("reassign");
  });

  test("report permanent refusal (403) shows reason safely with credential redacted", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const secretToken = "super-secret-credential-xyz";
    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_FORBIDDEN",
          error: `token ${secretToken} is not authorized`,
        }),
        403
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
    expect(errText).toContain("the report is saved");
    expect(errText).toContain("403");
    expect(errText).not.toContain(secretToken);
    expect(errText).toContain("[REDACTED]");
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report uses redirect: manual to prevent automatic redirect sends", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    let capturedRedirect: string | undefined;
    const { io } = collectIo();
    io.fetchImpl = async (_input, init) => {
      capturedRedirect = (init as Record<string, unknown>)?.["redirect"] as string | undefined;
      return echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200);
    };

    await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(capturedRedirect).toBe("manual");
  });

  test("report 503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE with key echo: explains missing event, no blanket advice, exit 0", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: "pull request 42 has no recorded event",
        }),
        503
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("HTTP 503");
    expect(errText).toContain("RUN_REPORT_PULL_IDENTITY_UNAVAILABLE");
    expect(errText).toContain("pull request 42 has no recorded event");
    expect(errText).toContain("RUN_REPORT_PULL_IDENTITY_UNAVAILABLE");
    expect(errText).toContain("The report is saved and the launcher will retry");
    expect(errText).toContain(
      "If that is a wrong number, run dispatch report with the correct one."
    );
    expect(errText).not.toContain("end the turn without sending again");
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(true);
    expect(json.status).toBeUndefined();
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE with key echo and no error detail: explains missing event and retry", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE" }), 503);

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("HTTP 503");
    expect(errText).toContain("RUN_REPORT_PULL_IDENTITY_UNAVAILABLE");
    expect(errText).toContain("RUN_REPORT_PULL_IDENTITY_UNAVAILABLE");
    expect(errText).toContain("The report is saved and the launcher will retry");
    expect(errText).toContain(
      "If that is a wrong number, run dispatch report with the correct one."
    );
    expect(errText).not.toContain("end the turn without sending again");
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(true);
    expect(json.status).toBeUndefined();
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 503 wrong code with key echo: generic retry, not PR advice", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({ code: "UNAVAILABLE", error: "database is down" }),
        503
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("HTTP 503");
    expect(errText).toContain("UNAVAILABLE");
    expect(errText).not.toContain("recorded pull request event");
    expect(errText).toContain("end the turn without sending again");
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(true);
  });

  test("report 503 PULL_IDENTITY_UNAVAILABLE without key echo: shows status, code and error detail", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: "pull request 99 has no recorded event",
        }),
        { status: 503 }
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("HTTP 503");
    expect(errText).toContain("RUN_REPORT_PULL_IDENTITY_UNAVAILABLE");
    expect(errText).toContain("pull request 99 has no recorded event");
    expect(errText).toContain("no key echo");
    expect(errText).toContain("The report is saved and the launcher will retry");
    expect(errText).toContain(
      "If that is a wrong number, run dispatch report with the correct one."
    );
    expect(errText).not.toContain("end the turn without sending again");
  });

  test("report 503 PULL_IDENTITY_UNAVAILABLE with key echo: credential in response triggers safe diagnostic", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const secretToken = "xdp_secret_cred_99";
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
          error: `token ${secretToken} has no recorded PR event`,
        }),
        503
      );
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
    expect(callCount).toBe(1);
    const errText = stderr.join("");
    expect(errText).toContain("response contained credential");
    expect(errText).toContain(
      "the report is saved and the launcher will send it; end the turn without sending again"
    );
    expect(errText).not.toContain(secretToken);
    const stdoutText = stdout.join("");
    expect(stdoutText).not.toContain(secretToken);

    const json = JSON.parse(stdoutText.trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(true);

    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "launcher.sock" &&
        f !== "task.json"
    );
    expect(savedFiles).toHaveLength(1);

    const [file] = savedFiles;
    if (file === undefined) throw new Error("missing saved request");
    const diskFilename = file.replace(/\.json$/, "");
    const savedEnvelope = JSON.parse(readFileSync(join(dir, file), "utf8"));
    expect(json.key).toBe(sentKey);
    expect(json.key).toBe(diskFilename);
    expect(json.key).toBe(savedEnvelope.key);

    expect(sentBody).toBe(savedEnvelope.body);
    expect(sentBody).toContain('"summary":"completed"');

    expect(JSON.stringify(savedEnvelope)).not.toContain(secretToken);
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(0);
  });

  test("report 409 RUN_REPORT_CONFLICT with exact error and no report of the launch on the disk: asks for the architect, exit nonzero, answer saved", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stdout, stderr } = collectIo();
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
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain(UNSEEN);
    expect(errText).not.toContain("No further report is needed");
    expect(errText).not.toContain("a report for this start of the task is already recorded");
    const json = JSON.parse(stdout.join("").trim());
    expect(json.saved).toBe(true);
    expect(json.sent).toBe(true);
    expect(json.status).toBe(409);
    const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
    expect(answerFiles).toHaveLength(1);
  });

  test("report 409 RUN_REPORT_CONFLICT with different error: no already-recorded message", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_CONFLICT",
          error: "some other conflict reason",
        }),
        409
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).not.toContain(HELD_ELSEWHERE);
    expect(errText).toContain("some other conflict reason");
    expect(errText).not.toContain("No further report is needed");
  });

  test("report 409 wrong code with conflict error: no already-recorded message", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(
        init,
        JSON.stringify({
          code: "RUN_REPORT_OTHER",
          error: "this submission already holds different report facts",
        }),
        409
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).not.toContain(HELD_ELSEWHERE);
    expect(errText).not.toContain("No further report is needed");
  });

  test("report 409 RUN_REPORT_CONFLICT exact error without key echo: shows status, code and error detail", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_CONFLICT",
          error: "this submission already holds different report facts",
        }),
        { status: 409 }
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).not.toContain(HELD_ELSEWHERE);
    expect(errText).not.toContain("No further report is needed");
    expect(errText).toContain("HTTP 409");
    expect(errText).toContain("RUN_REPORT_CONFLICT");
    expect(errText).toContain("this submission already holds different report facts");
    expect(errText).toContain("no key echo");
    expect(errText).toContain("the report is saved and the launcher will send it");
    expect(errText).toContain("end the turn without sending again");
  });

  test("report 409 RUN_REPORT_CONFLICT answer save failure: asks for the architect, exit nonzero", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = Object.assign(
      async (_input: RequestInfo | URL, init?: RequestInit) => {
        chmodSync(dir, 0o555);
        return echoKeyResponse(
          init,
          JSON.stringify({
            code: "RUN_REPORT_CONFLICT",
            error: "this submission already holds different report facts",
          }),
          409
        );
      },
      { preconnect(): void {} }
    );

    try {
      const code = await runReportCommand(
        ["--body", JSON.stringify({ summary: "completed" })],
        {
          [LAUNCHER_SOCKET_VARIABLE]: socketPath,
          DISPATCH_URL: "http://localhost:9999",
          DISPATCH_TOKEN: "tok",
        },
        io
      );

      expect(code).not.toBe(0);
      const errText = stderr.join("");
      expect(errText).toContain(UNSEEN);
      expect(errText).not.toContain("No further report is needed");
      expect(errText).not.toContain("a report for this start of the task is already recorded");
      expect(errText).toContain("refused");
      const json = JSON.parse(stdout.join("").trim());
      expect(json.status).toBe(409);
      expect(json.sent).toBe(true);
      const answerFiles = readdirSync(dir).filter((f) => f.endsWith(".answer.json"));
      expect(answerFiles).toHaveLength(0);
    } finally {
      chmodSync(dir, 0o755);
    }
  });

  test("report 503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE with wrong key: no PR advice", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
          error: "pull request 42 has no recorded event",
        }),
        {
          status: 503,
          headers: { "Idempotency-Key": "wrong-key-value" },
        }
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("the report is saved and the launcher will send it");
    expect(errText).toContain("end the turn without sending again");
    expect(errText).not.toContain("RUN_REPORT_PULL_IDENTITY_UNAVAILABLE");
    expect(errText).not.toContain("the recorded pull request event");
    expect(errText).not.toContain("run dispatch report again");
    expect(errText).toContain("response did not echo the request key");
  });

  test("report 409 RUN_REPORT_CONFLICT exact error with wrong key: no already-recorded message", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () =>
      new Response(
        JSON.stringify({
          code: "RUN_REPORT_CONFLICT",
          error: "this submission already holds different report facts",
        }),
        {
          status: 409,
          headers: { "Idempotency-Key": "wrong-key-value" },
        }
      );

    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const errText = stderr.join("");
    expect(errText).not.toContain(HELD_ELSEWHERE);
    expect(errText).not.toContain("No further report is needed");
    expect(errText).toContain("the report is saved and the launcher will send it");
    expect(errText).toContain("end the turn without sending again");
    expect(errText).toContain("response did not echo the request key");
  });
});

describe("a report that Dispatch refuses because it holds another report of the launch", () => {
  const conflict = JSON.stringify({
    code: "RUN_REPORT_CONFLICT",
    error: "this submission already holds different report facts",
  });

  async function report(
    socketPath: string,
    facts: Record<string, unknown>,
    answer: (init: RequestInit | undefined) => Response
  ) {
    const { io, stdout, stderr } = collectIo();
    io.fetchImpl = async (_input, init) => answer(init);
    const code = await runReportCommand(
      ["--body", JSON.stringify(facts)],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    const printed = JSON.parse(stdout.join("").trim()) as Record<string, unknown>;
    return { code, printed, said: stderr.join("") };
  }
  const accepted =
    (facts: Record<string, unknown>, notice?: string) => (init: RequestInit | undefined) =>
      echoKeyResponse(
        init,
        JSON.stringify({ id: "receipt-1", status: "accepted", ...facts, notice }),
        200
      );
  const refused = (init: RequestInit | undefined) => echoKeyResponse(init, conflict, 409);

  test("a fail after a pass that counts hears that the pass counts and to tell the architect now", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const pass = { summary: "The checks pass.", verdict: "pass" };
    const first = await report(socketPath, pass, accepted(pass));
    expect(first.code).toBe(0);

    const fail = await report(
      socketPath,
      { summary: "The checks fail.", verdict: "fail" },
      refused
    );

    expect(fail.code).not.toBe(0);
    expect(fail.said).toContain(
      `${HELD_ELSEWHERE}, with the verdict pass, and that report counts; it is in the file \`${join(dir, `${first.printed["key"]}.json`)}\`.`
    );
    expect(fail.said).toContain(
      "This report, with the verdict fail, was not taken, and sending it again does not change that. Tell your architect now which verdict is right, and end your turn."
    );
    expect(fail.said).not.toContain("No further report is needed");
  });

  test("a second report with the verdict of the one that counts hears that no further report is needed", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const pass = { summary: "The checks pass.", verdict: "pass" };
    expect((await report(socketPath, pass, accepted(pass))).code).toBe(0);

    const again = await report(
      socketPath,
      { summary: "All checks pass.", verdict: "pass" },
      refused
    );

    expect(again.code).not.toBe(0);
    expect(again.said).toContain(
      `${HELD_ELSEWHERE}, with the same verdict, pass, and that report counts. This report was not taken. No further report is needed.`
    );
    expect(again.said).not.toContain("architect");
  });

  test("only an accepted report of the same launch counts: an unanswered, a refused, a historical one and one of another launch do not", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    const fail = { summary: "The checks fail.", verdict: "fail" };
    writeStartedTask(dir, { launch: 1, binding_id: "bind-one" });
    expect((await report(socketPath, fail, accepted(fail))).code).toBe(0);
    writeStartedTask(dir, { launch: 2, binding_id: "bind-two" });
    await report(socketPath, fail, () => {
      throw new Error("Dispatch is away");
    });
    const late = await report(socketPath, fail, () => {
      throw new Error("Dispatch is away");
    });
    writeFileSync(
      join(dir, `${late.printed["key"]}.answer.json`),
      `${JSON.stringify({ status: 200, body: JSON.stringify({ status: "historical" }), at: "2027-01-01T00:00:00.000Z" })}\n`
    );
    await report(socketPath, fail, (init) =>
      echoKeyResponse(init, JSON.stringify({ code: "RUN_REPORT_INPUT", error: "no" }), 400)
    );

    const last = await report(socketPath, fail, refused);

    expect(last.code).not.toBe(0);
    expect(last.said).toContain(
      `${HELD_ELSEWHERE}, and this report, with the verdict fail, was not taken. This command cannot see which verdict that report has. Unless you know that it is fail too, tell your architect now which verdict is right, and end your turn.`
    );
    expect(last.said).not.toContain("No further report is needed");
  });

  test.each([
    { name: "names the returned report", after: { after_receipt: "receipt-1" } },
    { name: "names no report", after: {} },
  ])(
    "after a correction that counts, a third report that $name is held against the correction",
    async ({ after }) => {
      const dir = tempDir();
      const { socketPath } = mockLauncherSocket(dir);
      writeStartedTask(dir);
      const pass = { summary: "The checks pass.", verdict: "pass" };
      expect((await report(socketPath, pass, accepted(pass))).code).toBe(0);
      const fail = { summary: "The checks fail.", verdict: "fail" };
      const correction = await report(
        socketPath,
        { ...fail, after_receipt: "receipt-1" },
        accepted({ ...fail, id: "receipt-2" })
      );
      expect(correction.code).toBe(0);

      const third = await report(
        socketPath,
        { summary: "All checks pass.", verdict: "pass", ...after },
        refused
      );

      expect(third.code).not.toBe(0);
      expect(third.said).toContain(
        `${HELD_ELSEWHERE}, with the verdict fail, and that report counts; it is in the file \`${join(dir, `${correction.printed["key"]}.json`)}\`.`
      );
      expect(third.said).toContain("Tell your architect now which verdict is right");
      expect(third.said).not.toContain("No further report is needed");
    }
  );

  test("a report of the same verdict after a returned one hears how to correct the returned one", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const pass = { summary: "The checks pass.", verdict: "pass" };
    expect((await report(socketPath, pass, accepted(pass))).code).toBe(0);

    const again = await report(
      socketPath,
      { summary: "The checks pass at the second commit.", verdict: "pass" },
      refused
    );

    expect(again.said).toContain(
      'No further report is needed. If Dispatch returned that report to you, report again with "after_receipt": "receipt-1" in the body.'
    );
  });

  test("a report with no verdict names the file of the report that counts", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const done = { summary: "Done at the first commit." };
    const first = await report(socketPath, done, accepted(done));

    const second = await report(socketPath, { summary: "Done at the second commit." }, refused);

    expect(second.code).not.toBe(0);
    expect(second.said).toContain(
      `${HELD_ELSEWHERE}, and that report counts; it is in the file \`${join(dir, `${first.printed["key"]}.json`)}\`. This report was not taken, and sending it again does not change that. If that report does not say what you meant, tell your architect now what is right, and end your turn.`
    );
    expect(second.said).not.toContain("No further report is needed");
  });

  test("the notice in Dispatch's answer is printed, and an answer without one prints none", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);
    const notice = "Dispatch did not use your verdict; the recorded checks decide.";
    const pass = { summary: "The checks pass.", verdict: "pass" };

    const told = await report(socketPath, pass, accepted(pass, notice));
    const plain = await report(socketPath, pass, accepted(pass));

    expect(told.code).toBe(0);
    expect(told.printed).toMatchObject({ saved: true, sent: true, status: 200, notice });
    expect(plain.code).toBe(0);
    expect(plain.printed).toEqual({
      key: plain.printed["key"],
      saved: true,
      sent: true,
      status: 200,
    });
  });
});

describe("saved request size limit (983040 bytes)", () => {
  function reportBodyForSize(targetSize: number): string {
    const baseFields = {
      v: 1,
      key: "00000000-0000-0000-0000-000000000000",
      kind: "report",
      method: "PUT",
      path: "/api/v2/issues/INFRA-100/runs/attempt-abc/reports",
      body: "",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      session: "test-session-1",
      saved_at: "2026-12-29T00:00:00.000Z",
      number: 1,
    };
    const bodyObj: Record<string, unknown> = {
      summary: "",
      launch: 1,
      binding_id: "bind-xyz",
      saved_at: "2026-12-29T00:00:00.000Z",
    };
    baseFields.body = JSON.stringify(bodyObj);
    const overhead = Buffer.byteLength(`${JSON.stringify(baseFields)}\n`, "utf8");
    const paddingNeeded = targetSize - overhead;
    if (paddingNeeded < 0)
      throw new Error(`target ${targetSize} too small, overhead is ${overhead}`);
    bodyObj["summary"] = "x".repeat(paddingNeeded);
    baseFields.body = JSON.stringify(bodyObj);
    const check = Buffer.byteLength(`${JSON.stringify(baseFields)}\n`, "utf8");
    if (check !== targetSize) {
      throw new Error(`size mismatch: got ${check}, wanted ${targetSize}`);
    }
    const { launch: _l, binding_id: _b, saved_at: _s, ...userBody } = bodyObj;
    return JSON.stringify(userBody);
  }

  function waitBodyForSize(targetSize: number): string {
    const key = "00000000-0000-0000-0000-000000000000";
    const baseFields = {
      v: 1,
      key,
      kind: "wait",
      method: "PUT",
      path: `/api/v2/issues/INFRA-100/workflow/waits/${key}`,
      body: "",
      issue: "INFRA-100",
      attempt: "attempt-abc",
      launch: 1,
      binding_id: "bind-xyz",
      session: "test-session-1",
      saved_at: "2026-12-29T00:00:00.000Z",
      own_job: true,
      number: 1,
    };
    const waitObj: Record<string, unknown> = {
      task_wait: {
        task_key: "do-the-thing",
        attempt: "attempt-abc",
        launch: 1,
        session: "test-session-1",
        team_run: "run-uuid-1",
        binding_id: "bind-xyz",
        waiting_on: "",
        wake_at: "2026-12-29T12:00:00Z",
        own_job: true,
      },
    };
    baseFields.body = JSON.stringify(waitObj);
    const overhead = Buffer.byteLength(`${JSON.stringify(baseFields)}\n`, "utf8");
    const paddingNeeded = targetSize - overhead;
    if (paddingNeeded < 0)
      throw new Error(`target ${targetSize} too small, overhead is ${overhead}`);
    (waitObj["task_wait"] as Record<string, unknown>)["waiting_on"] = "x".repeat(paddingNeeded);
    baseFields.body = JSON.stringify(waitObj);
    const check = Buffer.byteLength(JSON.stringify(baseFields) + "\n", "utf8");
    if (check !== targetSize) {
      throw new Error(`wait size mismatch: got ${check}, wanted ${targetSize}`);
    }
    return (waitObj["task_wait"] as Record<string, unknown>)["waiting_on"] as string;
  }

  test("report at exactly 983040 bytes is accepted", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const bodyStr = reportBodyForSize(983040);

    const { io } = collectIo();
    io.fetchImpl = async (_input, init) =>
      echoKeyResponse(init, JSON.stringify({ status: "accepted" }), 200);

    const code = await runReportCommand(
      ["--body", bodyStr],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "task.json"
    );
    expect(savedFiles).toHaveLength(1);
    const saved = readFileSync(join(dir, savedFiles[0]!));
    expect(saved.byteLength).toBe(983040);
    expect(saved.at(-1)).toBe(10);
    expect(JSON.parse(saved.toString("utf8")).number).toBe(1);
  });

  test("report at exactly 983041 bytes is rejected with size and limit, no save, no network", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const bodyStr = reportBodyForSize(983041);

    let fetchCalled = false;
    const { io, stderr } = collectIo();
    io.fetchImpl = async () => {
      fetchCalled = true;
      return new Response("{}", { status: 200 });
    };

    const code = await runReportCommand(
      ["--body", bodyStr],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    expect(fetchCalled).toBe(false);
    const errText = stderr.join("");
    expect(errText).toContain("983041");
    expect(errText).toContain("983040");
    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "task.json"
    );
    expect(savedFiles).toHaveLength(0);
  });

  test("wait at exactly 983040 bytes is accepted", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const waitingOn = waitBodyForSize(983040);
    const { io } = collectIo();
    io.fetchImpl = async (_input, init) => echoKeyResponse(init, "{}", 200);

    const code = await runDeclareWaitCommand(
      ["--waiting-on", waitingOn, "--wake-at", "2026-12-29T12:00:00Z", "--own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).toBe(0);
    const savedFiles = readdirSync(dir).filter(
      (f) =>
        f.endsWith(".json") &&
        !f.endsWith(".answer.json") &&
        !f.endsWith(".lock") &&
        f !== "task.json"
    );
    expect(savedFiles).toHaveLength(1);
    const saved = readFileSync(join(dir, savedFiles[0]!));
    expect(saved.byteLength).toBe(983040);
    expect(saved.at(-1)).toBe(10);
    expect(JSON.parse(saved.toString("utf8")).number).toBe(1);
  });

  test("wait at exactly 983041 bytes is rejected with size and limit, no save", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const waitingOn = waitBodyForSize(983041);
    const { io, stderr } = collectIo();
    let sent = false;
    io.fetchImpl = async () => {
      sent = true;
      return Response.json({});
    };

    const code = await runDeclareWaitCommand(
      ["--waiting-on", waitingOn, "--wake-at", "2026-12-29T12:00:00Z", "--own-job"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    expect(sent).toBe(false);
    const errText = stderr.join("");
    expect(errText).toContain("983041");
    expect(errText).toContain("983040");
    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "task.json"
    );
    expect(savedFiles).toHaveLength(0);
  });

  test("report with multibyte UTF-8 body measures bytes, not characters", async () => {
    const dir = tempDir();
    const { socketPath } = mockLauncherSocket(dir);
    writeStartedTask(dir);

    const { io, stderr } = collectIo();
    io.fetchImpl = async () => new Response("{}", { status: 200 });

    const multibyte = "\u2603".repeat(350000);
    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed", body: multibyte })],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("983040");
    const savedFiles = readdirSync(dir).filter(
      (f) => f.endsWith(".json") && !f.endsWith(".lock") && f !== "task.json"
    );
    expect(savedFiles).toHaveLength(0);
  });
});
