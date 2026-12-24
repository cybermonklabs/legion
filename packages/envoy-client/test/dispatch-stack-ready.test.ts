import { describe, expect, test } from "bun:test";
import { chmodSync, mkdirSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  dispatchStackEnabled,
  startDispatchStack,
  useDispatchStackDirectory,
} from "./dispatch-stack";

const GUARD_MS = 3_000;
const BOOT_LINE = "stand-in Dispatch: booting, and never serving";
const REPORTER_GUARD_MS = 30_000;
const SECRET = fixtureSecret("childlog");

const stackDirectory = useDispatchStackDirectory();
const standInDirectory = temporaryDirectory("dispatch-stand-in");
const reporterDirectory = temporaryDirectory("ci-results-reporter");

describe.skipIf(!dispatchStackEnabled)("the Dispatch stack's start", () => {
  test(
    "waits for its server to answer until the row's guard, then fails naming it with its log's tail",
    async () => {
      useRowGuard(GUARD_MS);
      const server = path.join(standInDirectory, "dispatch");
      writeFileSync(
        server,
        `#!/bin/sh\necho '${BOOT_LINE}'\nexec '${process.execPath}' -e 'process.on("SIGINT", () => process.exit(0)); setInterval(() => {}, 1_000_000)'\n`
      );
      chmodSync(server, 0o755);
      const failure = await startDispatchStack({ work: stackDirectory, server }).then(
        async (stack) => {
          await stack.stop();
          return new Error("the stand-in answered GET /api/v1");
        },
        (error: unknown) => error
      );
      expect(failure).toBeInstanceOf(Error);
      expect((failure as Error).message).toMatch(/^Dispatch was not ready by the guard in force: /);
      expect((failure as Error).message.endsWith(`: ${BOOT_LINE}`)).toBe(true);
    },
    GUARD_MS
  );

  test(
    "the CI results stack's inner Dispatch start writes its failure through the caller's reporter",
    async () => {
      useRowGuard(REPORTER_GUARD_MS);
      const bin = path.join(reporterDirectory, "bin");
      mkdirSync(bin);
      const standIns: Record<string, string> = {
        "dev-oidc-issuer": "echo 'issuer listening url=http://127.0.0.1:9' >&2; exec sleep 3600",
        "dev-proxy-stands": `if [ "$1" = front ]; then echo '{"address":"127.0.0.1:9"}'; echo 'front listening addr=127.0.0.1:9' >&2; else echo '{"ca_cert_file":"ca.pem","ca_key_file":"ca.key"}'; echo 'stands listening records=0' >&2; fi; exec sleep 3600`,
        dispatch: `echo '${SECRET}' >&2; exit 1`,
        cipherd: "exit 1",
        "agent-secrets": "exit 1",
      };
      for (const [name, script] of Object.entries(standIns)) {
        writeFileSync(path.join(bin, name), `#!/bin/sh\n${script}\n`);
        chmodSync(path.join(bin, name), 0o755);
      }
      const driver = path.join(reporterDirectory, "start.ts");
      writeFileSync(
        driver,
        [
          `import { reportCandidateStartFailure } from ${JSON.stringify(path.join(import.meta.dir, "candidate-start.ts"))};`,
          `import { startCIResultsStack } from ${JSON.stringify(path.join(import.meta.dir, "ci-results-stack.ts"))};`,
          "try {",
          `  await startCIResultsStack({ work: ${JSON.stringify(path.join(reporterDirectory, "work"))}, reportStartFailure: reportCandidateStartFailure });`,
          '  console.log("started");',
          "} catch {",
          '  console.log("rejected");',
          "}",
        ].join("\n")
      );
      mkdirSync(path.join(reporterDirectory, "work"));
      const child = Bun.spawn([process.execPath, driver], {
        env: {
          ...process.env,
          LEGION_ENVOY_STACK_BIN: bin,
          LEGION_PROOF_DEADLINE_MS: String(Date.now() + REPORTER_GUARD_MS - 10_000),
        },
        stdout: "pipe",
        stderr: "pipe",
      });
      const [stdout, stderr, code] = await Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ]);
      expect({ code, stdout }).toEqual({ code: 0, stdout: "rejected\n" });
      expect(stderr).not.toContain(SECRET);
      expect(stderr.split("\n").filter((line) => line.startsWith("actions-result-proof:"))).toEqual(
        [
          "actions-result-proof: candidate startup: Dispatch exited (1)",
          "actions-result-proof: candidate startup: Dispatch exited (1)",
        ]
      );
    },
    REPORTER_GUARD_MS
  );
});
