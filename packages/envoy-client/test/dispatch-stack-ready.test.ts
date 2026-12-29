import { beforeAll, describe, expect, test } from "bun:test";
import { chmodSync, mkdirSync, symlinkSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { dispatchStackEnabled } from "./dispatch-stack";
import { checkoutBinaries } from "./envoy-stack";

const REPORTER_GUARD_MS = 30_000;
const SECRET = fixtureSecret("childlog");
const ENVOY_PACKAGES = [
  "./internal/testnats/cmd/natsd",
  "./internal/testnats/cmd/fixturebuckets",
  "./cmd/listener",
];

const reporterDirectory = temporaryDirectory("ci-results-reporter");

describe.skipIf(!dispatchStackEnabled)("the Dispatch stack's start", () => {
  let envoyBin = "";
  beforeAll(async () => {
    envoyBin = await checkoutBinaries({
      bin: path.join(reporterDirectory, "envoy-bin"),
      packages: ENVOY_PACKAGES,
      stack: "Envoy",
      binaries: "natsd, fixturebuckets and the listener",
    });
  }, 300_000);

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
      for (const name of ENVOY_PACKAGES.map((pkg) => path.basename(pkg))) {
        symlinkSync(path.join(envoyBin, name), path.join(bin, name));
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
