import { beforeAll, expect, test } from "bun:test";
import { createPrivateKey, generateKeyPairSync } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

// `e2e/run-server.sh` passes the server the root of The Spec from `DISPATCH_E2E_SPEC_ROOTS`, read
// before the script removes every inherited `DISPATCH_*` variable, as it reads
// `DISPATCH_E2E_SERVER_BIN`. A stand-in server binary prints what it got. Every run here but the
// "generated key" case is handed one App key through `DISPATCH_E2E_APP_PEM_FILE`, so only that run
// generates a key of its own.
const runServer = fileURLToPath(new URL("../run-server.sh", import.meta.url));
const directory = temporaryDirectory("run-server-spec-roots");
const binary = join(directory, "envoy-dispatch");
const keyBinary = join(directory, "envoy-dispatch-key");
const appPemFile = join(directory, "app.pem");
beforeAll(() => {
  writeFileSync(
    binary,
    '#!/usr/bin/env bash\necho "DISPATCH_SPEC_ROOTS=$(printenv DISPATCH_SPEC_ROOTS || echo unset)"\n',
    { mode: 0o755 }
  );
  writeFileSync(keyBinary, '#!/usr/bin/env bash\nprintf "%s\\n" "$DISPATCH_APP_PEM_B64"\n', {
    mode: 0o755,
  });
  const { privateKey } = generateKeyPairSync("rsa", {
    modulusLength: 2048,
    privateKeyEncoding: { format: "pem", type: "pkcs8" },
  });
  writeFileSync(appPemFile, privateKey);
});

/** `label` is the run's `DISPATCH_E2E_CASE`, which `named` prints: the cases differ in variables
 *  it does not print. */
async function serverGot(label: string, env: Record<string, string>): Promise<string> {
  const { code, named, stderr, stdout } = await runBounded({
    argv: ["bash", runServer],
    bound: "short",
    env: {
      PATH: process.env.PATH ?? "",
      HOME: directory,
      TMPDIR: tmpdir(),
      DATABASE_URL: "postgres://postgres@127.0.0.1:1/never-opened",
      DISPATCH_E2E_APP_PEM_FILE: appPemFile,
      DISPATCH_E2E_CASE: label,
      DISPATCH_E2E_PORT: "8777",
      DISPATCH_E2E_SERVER_BIN: binary,
      FAKE_BROKER_PORT: "9024",
      FAKE_ENVOY_PORT: "9021",
      FAKE_GITHUB_PORT: "9022",
      ...env,
    },
    from: import.meta.url,
  });
  expect(code, `${named}: ${stderr}`).toBe(0);
  return stdout;
}

test(
  "run-server.sh names STE-1 as the root of The Spec unless DISPATCH_E2E_SPEC_ROOTS names others, and an empty value names none",
  async () => {
    expect(await serverGot("default roots", {})).toBe("DISPATCH_SPEC_ROOTS=STE-1\n");
    expect(await serverGot("named roots", { DISPATCH_E2E_SPEC_ROOTS: "ACME-1,ACME-7" })).toBe(
      "DISPATCH_SPEC_ROOTS=ACME-1,ACME-7\n"
    );
    expect(await serverGot("empty roots", { DISPATCH_E2E_SPEC_ROOTS: "" })).toBe(
      "DISPATCH_SPEC_ROOTS=\n"
    );
    // The server's own setting in the caller's shell does not reach it: the sweep removes it.
    expect(await serverGot("server's own roots", { DISPATCH_SPEC_ROOTS: "ACME-9" })).toBe(
      "DISPATCH_SPEC_ROOTS=STE-1\n"
    );
  },
  rowLimit("short", "short", "short", "short")
);

test(
  "run-server.sh hands the server the App key DISPATCH_E2E_APP_PEM_FILE names, and without it a fresh RSA key of its own",
  async () => {
    const given = readFileSync(appPemFile, "utf8");
    expect(await serverGot("given key", { DISPATCH_E2E_SERVER_BIN: keyBinary })).toBe(given);
    const fresh = await serverGot("generated key", {
      DISPATCH_E2E_APP_PEM_FILE: "",
      DISPATCH_E2E_SERVER_BIN: keyBinary,
    });
    expect(fresh).not.toBe(given);
    const key = createPrivateKey(fresh);
    expect(key.asymmetricKeyType).toBe("rsa");
    expect(key.asymmetricKeyDetails?.modulusLength).toBe(2048);
  },
  rowLimit("short", "short")
);
