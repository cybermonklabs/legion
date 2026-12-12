import { beforeAll, describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { dispatchListenersFor, parseProcessBEnv } from "../harness-listeners";
import { rowLimit, runBounded } from "./bounded-subprocess";

const runServer = fileURLToPath(new URL("../run-server.sh", import.meta.url));
const directory = temporaryDirectory("harness-listeners-b-env");
const binary = join(directory, "envoy-dispatch");

beforeAll(() => {
  writeFileSync(
    binary,
    [
      "#!/usr/bin/env bash",
      'echo "DISPATCH_TEST_HOOKS=$(printenv DISPATCH_TEST_HOOKS || echo unset)"',
      'echo "DISPATCH_TEST_BACKLINK_WORKER=$(printenv DISPATCH_TEST_BACKLINK_WORKER || echo unset)"',
      'echo "DISPATCH_TEST_BACKLINK_HOLD_ISSUES=$(printenv DISPATCH_TEST_BACKLINK_HOLD_ISSUES || echo unset)"',
      'echo "DISPATCH_E2E_B_ENV=$(printenv DISPATCH_E2E_B_ENV || echo unset)"',
      'echo "DISPATCH_E2E_SERVER_TEST_ENV=$(printenv DISPATCH_E2E_SERVER_TEST_ENV || echo unset)"',
      "",
    ].join("\n"),
    { mode: 0o755 }
  );
});

function runStandIn(
  extraEnv: Record<string, string>
): Promise<{ code: number; stderr: string; stdout: string }> {
  return runBounded({
    argv: ["bash", runServer],
    bound: "short",
    env: {
      DATABASE_URL: "postgres://postgres@127.0.0.1:1/never-opened",
      DISPATCH_E2E_PORT: "8778",
      DISPATCH_E2E_PROCESSES: "2",
      DISPATCH_E2E_SERVER_BIN: binary,
      DISPATCH_E2E_SERVER_PORT: "8779",
      FAKE_BROKER_PORT: "9024",
      FAKE_ENVOY_PORT: "9021",
      FAKE_GITHUB_PORT: "9022",
      HOME: directory,
      PATH: process.env.PATH ?? "",
      TMPDIR: tmpdir(),
      ...extraEnv,
    },
    from: import.meta.url,
  });
}

describe("DISPATCH_E2E_B_ENV", () => {
  // Each row runs run-server.sh twice, one after the other, so its limit is read from two short
  // bounds.
  test(
    "passes DISPATCH_TEST_* settings to process B alone, after the sweep, under DISPATCH_TEST_HOOKS=1",
    async () => {
      const bEnv =
        "DISPATCH_TEST_BACKLINK_WORKER=0 DISPATCH_TEST_BACKLINK_HOLD_ISSUES=SHAPEA-1,SHAPEB-1";
      const listeners = dispatchListenersFor({ bEnv, processCount: 2 });
      const listenerA = listeners.find((l) => l.id === "dispatch-a");
      const listenerB = listeners.find((l) => l.id === "dispatch-b");
      expect(listenerA).toBeDefined();
      expect(listenerB).toBeDefined();

      // A's listener explicitly clears DISPATCH_E2E_SERVER_TEST_ENV; B's carries the parsed
      // entries.
      expect(listenerA?.env?.DISPATCH_E2E_SERVER_TEST_ENV).toBe("");
      expect(listenerB?.env?.DISPATCH_E2E_SERVER_TEST_ENV).toBe(
        "DISPATCH_TEST_BACKLINK_WORKER=0\nDISPATCH_TEST_BACKLINK_HOLD_ISSUES=SHAPEA-1,SHAPEB-1"
      );

      // Even when the parent shell carries DISPATCH_E2E_B_ENV and an ambient
      // DISPATCH_TEST_BACKLINK_WORKER=0, the sweep strips them and only process B receives B's
      // list.
      const ambient = {
        DISPATCH_E2E_B_ENV: bEnv,
        DISPATCH_TEST_BACKLINK_WORKER: "0",
      };

      const resultA = await runStandIn({ ...ambient, ...listenerA?.env });
      expect(resultA.code, resultA.stderr).toBe(0);
      expect(resultA.stdout).toBe(
        [
          "DISPATCH_TEST_HOOKS=1",
          "DISPATCH_TEST_BACKLINK_WORKER=unset",
          "DISPATCH_TEST_BACKLINK_HOLD_ISSUES=unset",
          "DISPATCH_E2E_B_ENV=unset",
          "DISPATCH_E2E_SERVER_TEST_ENV=unset",
          "",
        ].join("\n")
      );

      const resultB = await runStandIn({ ...ambient, ...listenerB?.env });
      expect(resultB.code, resultB.stderr).toBe(0);
      expect(resultB.stdout).toBe(
        [
          "DISPATCH_TEST_HOOKS=1",
          "DISPATCH_TEST_BACKLINK_WORKER=0",
          "DISPATCH_TEST_BACKLINK_HOLD_ISSUES=SHAPEA-1,SHAPEB-1",
          "DISPATCH_E2E_B_ENV=unset",
          "DISPATCH_E2E_SERVER_TEST_ENV=unset",
          "",
        ].join("\n")
      );
    },
    rowLimit("short", "short")
  );

  test(
    "refuses any setting outside DISPATCH_TEST_* or overriding DISPATCH_TEST_HOOKS",
    async () => {
      expect(() => parseProcessBEnv("DISPATCH_SPEC_ROOTS=ACME-1")).toThrow(/DISPATCH_TEST_\*/);
      expect(() => parseProcessBEnv("DATABASE_URL=postgres://127.0.0.1/x")).toThrow(
        /DISPATCH_TEST_\*/
      );
      expect(() =>
        parseProcessBEnv("DISPATCH_TEST_BACKLINK_WORKER=0,DISPATCH_SPEC_ROOTS=X")
      ).toThrow(/DISPATCH_TEST_\*/);
      expect(() => parseProcessBEnv("DISPATCH_TEST_HOOKS=0")).toThrow(/DISPATCH_TEST_HOOKS/);
      expect(() => parseProcessBEnv("DISPATCH_TEST_BACKLINK_WORKER")).toThrow(/DISPATCH_TEST_\*/);

      // run-server.sh enforces the same guard itself.
      const badSetting = await runStandIn({
        DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY: "test-shared-key",
        DISPATCH_E2E_SERVER_TEST_ENV: "DISPATCH_SPEC_ROOTS=ACME-1",
      });
      expect(badSetting.code).not.toBe(0);
      expect(badSetting.stderr).toContain("DISPATCH_TEST_*");

      const badHooks = await runStandIn({
        DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY: "test-shared-key",
        DISPATCH_E2E_SERVER_TEST_ENV: "DISPATCH_TEST_HOOKS=0",
      });
      expect(badHooks.code).not.toBe(0);
      expect(badHooks.stderr).toContain("DISPATCH_TEST_HOOKS");
    },
    rowLimit("short", "short")
  );
});
