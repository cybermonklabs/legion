import { mkdtempSync, rmSync } from "node:fs";
import { createServer, type Socket } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { until } from "@legion/test-fixtures/wait";
import fixtureData from "../../contracts/fixtures/launcher/lines.json";
import type { LauncherSocket } from "./launcher-client";

export { until };

export function setup() {
  const dir = mkdtempSync(join(tmpdir(), "lc-test-"));
  const socketPath = join(dir, "test.sock");
  const connections: Socket[] = [];
  const lines: { text: string; socket: Socket }[] = [];
  const waiters: Array<(v: { text: string; socket: Socket }) => void> = [];
  const server = createServer((conn) => {
    connections.push(conn);
    let buf = "";
    conn.setEncoding("utf8");
    conn.on("data", (chunk: string) => {
      buf += chunk;
      for (let end = buf.indexOf("\n"); end >= 0; end = buf.indexOf("\n")) {
        const entry = { text: buf.slice(0, end), socket: conn };
        buf = buf.slice(end + 1);
        const w = waiters.shift();
        if (w) w(entry);
        else lines.push(entry);
      }
    });
    conn.on("close", () => {
      const idx = connections.indexOf(conn);
      if (idx >= 0) connections.splice(idx, 1);
    });
  });
  server.listen(socketPath);
  return {
    dir,
    socketPath,
    connections,
    server,
    received(): Promise<Record<string, unknown>> {
      const e = lines.shift();
      if (e) return Promise.resolve(JSON.parse(e.text) as Record<string, unknown>);
      const { promise, resolve } = Promise.withResolvers<Record<string, unknown>>();
      waiters.push(({ text }) => resolve(JSON.parse(text) as Record<string, unknown>));
      return promise;
    },
    answerTo(id: string, data: Record<string, unknown>): void {
      const c = connections[connections.length - 1];
      if (!c) throw new Error("no connection");
      c.write(`${JSON.stringify({ id, ...data })}\n`);
    },
    rawWrite(bytes: string): void {
      const c = connections[connections.length - 1];
      if (!c) throw new Error("no connection");
      c.write(bytes);
    },
    async waitForReconnect(socket: LauncherSocket): Promise<void> {
      await until("socket reconnects", () => socket.connected);
    },
    cleanup(): void {
      for (const c of connections) c.destroy();
      connections.length = 0;
      lines.length = 0;
      waiters.length = 0;
      server.close();
      rmSync(dir, { recursive: true, force: true });
    },
  };
}

export const fixture = fixtureData as {
  lines: Array<{
    name: string;
    reader: string;
    is: string;
    line: Record<string, unknown>;
    reads?: Record<string, unknown>;
  }>;
  refused: Array<{ name: string; reader: string; line: Record<string, unknown>; version?: number }>;
};

export function fixturesByReader(reader: string) {
  return fixture.lines.filter((e) => e.reader === reader);
}
