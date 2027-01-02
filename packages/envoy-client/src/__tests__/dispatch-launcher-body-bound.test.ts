import { afterAll, afterEach, describe, expect, spyOn, test } from "bun:test";
import * as fs from "node:fs";
import { closeSync, openSync, readFileSync, truncateSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { runDispatchCli } from "../dispatch-cli";
import { readFileText } from "../dispatch-file-text";
import {
  cleanupAll,
  LAUNCHER_SOCKET_VARIABLE,
  mockLauncherSocket,
  tempDir,
  writeStartedTask,
} from "./launcher-test-support";
import { settledFetchAttempts, trackFetch } from "./tracked-fetch";

trackFetch();

const BIN = join(import.meta.dir, "..", "..", "bin", "dispatch.ts");
const COMMANDS = ["report", "declare-wait"] as const;
const SHORT_BODIES: Record<(typeof COMMANDS)[number], string> = {
  report: JSON.stringify({ summary: "done" }),
  "declare-wait": JSON.stringify({
    waiting_on: "review",
    wake_at: "2027-01-02T12:00:00Z",
    own_job: false,
  }),
};
const requests: string[] = [];
const recorder = Bun.serve({
  port: 0,
  fetch(request) {
    requests.push(`${request.method} ${new URL(request.url).pathname}`);
    return Response.json({ status: "accepted" });
  },
});
afterAll(() => recorder.stop(true));
afterEach(() => cleanupAll());

function launcher() {
  const dir = tempDir();
  const { socketPath, server } = mockLauncherSocket(dir);
  const seen = { connections: 0 };
  server.on("connection", () => {
    seen.connections += 1;
  });
  writeStartedTask(dir);
  requests.length = 0;
  const env: Record<string, string> = {
    PATH: process.env["PATH"] ?? "",
    HOME: dir,
    [LAUNCHER_SOCKET_VARIABLE]: socketPath,
    DISPATCH_URL: recorder.url.href,
    DISPATCH_TOKEN: "tok",
    ...bunCacheOff,
  };
  return { dir, env, seen };
}

interface Ran {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
  readonly attempts: number;
}

async function inProcess(argv: readonly string[], env: Record<string, string>): Promise<Ran> {
  let stdout = "";
  let stderr = "";
  await settledFetchAttempts();
  const code = await runDispatchCli(argv, env, {
    stdout: (text) => {
      stdout += text;
    },
    stderr: (text) => {
      stderr += text;
    },
    readText: readFileText,
    cwd: env["HOME"] ?? "",
  });
  return { code, stdout, stderr, attempts: await settledFetchAttempts() };
}

async function fromStdin(argv: readonly string[], env: Record<string, string>, input: string) {
  const stdin = openSync(input, "r");
  try {
    const child = Bun.spawn([process.execPath, BIN, ...argv], {
      stdin,
      stdout: "pipe",
      stderr: "pipe",
      env,
      timeout: 30_000,
    });
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    const read = Number(
      /^pos:\s+(\d+)$/m.exec(readFileSync(`/proc/self/fdinfo/${stdin}`, "utf8"))?.[1]
    );
    return { code, stdout, stderr, read };
  } finally {
    closeSync(stdin);
  }
}

function sparse(dir: string): string {
  const file = join(dir, "body.json");
  writeFileSync(file, "");
  truncateSync(file, 2 << 20);
  return file;
}

describe("the launcher's --body-file reads one byte past the request bound", () => {
  test("a short body reaches the launcher socket and the recorder through the same counters", async () => {
    for (const command of COMMANDS) {
      const { dir, env, seen } = launcher();
      const file = join(dir, "short.json");
      writeFileSync(file, SHORT_BODIES[command]);
      const sent = await inProcess([command, "--body-file", file], env);
      expect(seen.connections, JSON.stringify({ command, sent })).toBeGreaterThan(0);
    }
  });

  for (const command of COMMANDS) {
    test(`${command} --body-file <named file> reads 1,048,577 bytes and refuses on stderr before the launcher or Dispatch`, async () => {
      const { dir, env, seen } = launcher();
      const file = sparse(dir);
      const read = fs.readSync;
      let counted = 0;
      const counter = spyOn(fs, "readSync").mockImplementation(((
        fd: number,
        buffer: Uint8Array,
        offset: number,
        length: number,
        position: number | null
      ) => {
        const got = read(fd, buffer, offset, length, position);
        if (fs.readlinkSync(`/proc/self/fd/${fd}`) === file) counted += got;
        return got;
      }) as typeof fs.readSync);
      let refused: Ran;
      try {
        refused = await inProcess([command, "--body-file", file], env);
      } finally {
        counter.mockRestore();
      }
      expect({
        code: refused.code,
        stdout: refused.stdout,
        named: refused.stderr.includes("--body-file") && refused.stderr.includes("1,048,576"),
        read: counted,
        connections: seen.connections,
        requests,
        attempts: refused.attempts,
      }).toEqual({
        code: 2,
        stdout: "",
        named: true,
        read: 1_048_577,
        connections: 0,
        requests: [],
        attempts: 0,
      });
    });

    test(`${command} --body-file - reads 1,048,577 bytes of stdin and refuses on stderr before the launcher or Dispatch`, async () => {
      const { dir, env, seen } = launcher();
      const refused = await fromStdin([command, "--body-file", "-"], env, sparse(dir));
      expect({
        code: refused.code,
        stdout: refused.stdout,
        named: refused.stderr.includes("--body-file") && refused.stderr.includes("1,048,576"),
        read: refused.read,
        connections: seen.connections,
        requests,
      }).toEqual({
        code: 2,
        stdout: "",
        named: true,
        read: 1_048_577,
        connections: 0,
        requests: [],
      });
    });
  }
});
