import { afterEach, describe, expect, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  runAgentCommand,
  runDeclareWaitCommand,
  runReportCommand,
  runStartTaskCommand,
} from "../dispatch-launcher-cli";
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

test("an implementer report is saved and sent without running Git or GitHub in the checkout", async () => {
  const dir = tempDir();
  const { socketPath } = mockLauncherSocket(dir);
  writeStartedTask(dir);
  const marker = join(dir, "invoked");
  for (const name of ["git", "gh"]) {
    const script = join(dir, name);
    writeFileSync(script, `#!/bin/sh\n: > "\${0%/*}/invoked"\nexit 1\n`, { mode: 0o755 });
  }
  const facts = {
    summary: "completed",
    commit: "e".repeat(40),
    pull_request: { repository: "test/repo", number: 7 },
  };
  const { io } = collectIo();
  const seen: { key: string | null; saved: string; body: unknown }[] = [];
  io.fetchImpl = async (_url, init) => {
    const key = new Headers(init?.headers).get("Idempotency-Key");
    seen.push({ key, saved: readFileSync(join(dir, `${key}.json`), "utf8"), body: init?.body });
    return echoKeyResponse(init, "{}", 200);
  };
  const path = process.env["PATH"];
  try {
    process.env["PATH"] = dir;
    const exit = await runReportCommand(
      ["--body", JSON.stringify(facts)],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:1",
        DISPATCH_TOKEN: "tok",
      },
      io
    );
    expect(exit).toBe(0);
    expect(seen).toHaveLength(1);
    const [first] = seen;
    if (first === undefined) throw new Error("missing request");
    const saved = JSON.parse(first.saved);
    expect(saved.key).toBe(first.key);
    expect(saved.body).toBe(first.body);
    expect(JSON.parse(saved.body)).toMatchObject({ ...facts, saved_at: saved.saved_at });
    expect(existsSync(marker)).toBe(false);
  } finally {
    if (path === undefined) delete process.env["PATH"];
    else process.env["PATH"] = path;
  }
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
      ["--body", JSON.stringify({ summary: "completed" }), "--dry-run=true"],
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
    const code = await runReportCommand(['--body={"summary":"completed"}'], {}, io);
    expect(code).not.toBe(0);
    const errText = stderr.join("");
    expect(errText).toContain("--body");
    expect(errText).not.toContain("summary");
  });

  test("--help=1 is USAGE, not help", async () => {
    const { io, stdout } = collectIo();
    const code = await runReportCommand(["--help=1"], {}, io);
    expect(code).not.toBe(0);
    expect(stdout.join("")).not.toContain("dispatch report");
  });

  test("stray positional after valid --body is USAGE", async () => {
    const { io, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body", JSON.stringify({ summary: "completed" }), "extra"],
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
      ["--body", "--dry-run=true", "--body", JSON.stringify({ summary: "completed" })],
      {},
      io
    );
    expect(code).not.toBe(0);
    expect(stderr.join("")).toContain("--body requires a value");
  });

  test("--body --dry-ruun --body <valid> is USAGE", async () => {
    const { io, stderr } = collectIo();
    const code = await runReportCommand(
      ["--body", "--dry-ruun", "--body", JSON.stringify({ summary: "completed" })],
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
    Object.assign(io, { readText: () => '{"summary":"completed"}' });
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
