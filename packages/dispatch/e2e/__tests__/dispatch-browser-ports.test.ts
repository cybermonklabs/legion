import { expect, test } from "bun:test";
import { createServer } from "node:net";
import { fileURLToPath } from "node:url";

import { rowLimit, runBounded } from "./bounded-subprocess";

test(
  "the browser target gets eight distinct ports and avoids an occupied listener",
  async () => {
    const occupied = createServer();
    const started = Promise.withResolvers<void>();
    occupied.once("error", started.reject);
    occupied.listen(0, "127.0.0.1", started.resolve);
    await started.promise;
    try {
      const address = occupied.address();
      if (address === null || typeof address === "string") throw new Error("no TCP address");
      const result = await runBounded({
        argv: ["python3", fileURLToPath(new URL("../dispatch-browser-ports.py", import.meta.url))],
        bound: "short",
        from: import.meta.url,
      });
      expect(result.code, result.stderr).toBe(0);
      const ports = result.stdout.trim().split(/\s+/).map(Number);
      expect(ports).toHaveLength(8);
      expect(new Set(ports).size).toBe(8);
      expect(ports).not.toContain(address.port);
      expect(ports.every((port) => Number.isInteger(port) && port > 0 && port <= 65535)).toBe(true);
    } finally {
      const stopped = Promise.withResolvers<void>();
      occupied.close((error) => {
        if (error) stopped.reject(error);
        else stopped.resolve();
      });
      await stopped.promise;
    }
  },
  rowLimit("short")
);
