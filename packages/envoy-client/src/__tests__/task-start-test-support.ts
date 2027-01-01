import { mkdtempSync, rmSync } from "node:fs";
import { createServer as createUnixServer, type Server as NetServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { LauncherWireLine } from "../launcher-client";

export const SESSION_ID = "test-session-abc";

export const IDENTITY = {
  issue: "INFRA-100",
  task_issue: "INFRA-100",
  task_key: "do-the-thing",
  team_run: "run-uuid-1",
  role: "implementer",
  session: SESSION_ID,
  attempt: "attempt-abc",
  launch: 1,
  binding_id: "bind-xyz",
  saved: "",
};

export const VALID_200_BODY = {
  issue: "INFRA-100",
  task_key: "do-the-thing",
  attempt: "attempt-abc",
  launch: 1,
  binding_id: "bind-xyz",
  team_run: "run-uuid-1",
  text: "Implement the feature.\n\nRequirements:\n- Do X\n- Do Y",
  read_at: "2027-01-01T00:00:00.000Z",
};

export type MutableIo = {
  stdout(text: string): void;
  stderr(text: string): void;
  fetchImpl: (...args: Parameters<typeof fetch>) => ReturnType<typeof fetch>;
  sleepImpl?: (ms: number) => Promise<void>;
};

export function mockLauncherSocket(
  savedDir: string,
  servers: NetServer[],
  respond?: (kind: string, fields: Record<string, unknown>) => LauncherWireLine
): { socketPath: string; server: NetServer } {
  const socketPath = join(savedDir, "launcher.sock");
  const defaultRespond = (kind: string): LauncherWireLine => {
    switch (kind) {
      case "agent":
        return {
          id: "",
          state: "ok",
          ...IDENTITY,
          saved: savedDir,
        };
      default:
        return { id: "", state: "refused", code: "unknown" };
    }
  };

  const handler = respond ?? defaultRespond;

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
          const answer = handler(request.kind, request);
          conn.write(`${JSON.stringify({ ...answer, id: request.id })}\n`);
        } catch {}
      }
    });
  });
  server.listen(socketPath);
  servers.push(server);
  return { socketPath, server };
}

export function collectIo(): {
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
      sleepImpl: () => Promise.resolve(),
    },
    stdout,
    stderr,
  };
}

export function parsedQuery(url: string): URLSearchParams {
  const idx = url.indexOf("?");
  if (idx < 0) return new URLSearchParams();
  return new URLSearchParams(url.slice(idx + 1));
}
