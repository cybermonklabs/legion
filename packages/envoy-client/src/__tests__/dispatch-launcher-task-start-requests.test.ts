import { afterEach, describe, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import type { Server as NetServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { runTaskStartCommand } from "../dispatch-launcher-task-start-command";
import { LAUNCHER_SOCKET_VARIABLE } from "../launcher-client";
import { collectIo, IDENTITY, mockLauncherSocket, VALID_200_BODY } from "./task-start-test-support";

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

describe("dispatch task start: launcher requests", () => {
  test("the command asks the launcher only who the agent is, and asks it for no permission", async () => {
    const dir = mkdtempSync(join(tmpdir(), "task-start-requests-"));
    dirs.push(dir);
    const kinds: string[] = [];
    const { socketPath } = mockLauncherSocket(dir, servers, (kind) => {
      kinds.push(kind);
      return kind === "agent"
        ? { id: "", state: "ok", ...IDENTITY, saved: dir }
        : { id: "", state: "ok" };
    });
    const { io, stdout } = collectIo();
    io.fetchImpl = async () => new Response(JSON.stringify(VALID_200_BODY), { status: 200 });

    const code = await runTaskStartCommand(
      ["task", "start"],
      {
        [LAUNCHER_SOCKET_VARIABLE]: socketPath,
        DISPATCH_URL: "http://localhost:9999",
        DISPATCH_TOKEN: "tok",
      },
      io
    );

    expect(kinds).toEqual(["agent"]);
    expect(code).toBe(0);
    expect(stdout.join("")).toContain(VALID_200_BODY.text);
  });
});
