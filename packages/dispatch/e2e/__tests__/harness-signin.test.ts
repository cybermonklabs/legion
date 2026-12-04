import { describe, expect, test } from "bun:test";
import { tmpdir } from "node:os";
import { fileURLToPath } from "node:url";

import { rowLimit, runBounded } from "./bounded-subprocess";

const module = (name: string) => fileURLToPath(new URL(`../${name}`, import.meta.url));

function run(argv: string[], env: Record<string, string>) {
  return runBounded({
    argv,
    bound: "short",
    // TMPDIR: the child writes under its temporary directory, which on a machine whose TMPDIR
    // names the only writable volume is not /tmp.
    env: { PATH: process.env.PATH ?? "", TMPDIR: tmpdir(), ...env },
    from: import.meta.url,
  });
}

// A process of its own per import: the refusal is the module's evaluation, which runs once.
const importPorts = (env: Record<string, string>) =>
  run(["bun", "-e", `await import(${JSON.stringify(module("harness-ports.ts"))})`], env);
const twoProcesses = { DISPATCH_E2E_PROCESSES: "2" };
const oidc = { ...twoProcesses, DISPATCH_E2E_SIGNIN: "oidc" };

describe("DISPATCH_E2E_SIGNIN", () => {
  // Each value is one import of its own, so the row's limit is read from the two lists.
  const refusedSignins = ["dev", "OIDC", " oidc", "1"];
  const acceptedSignins: Record<string, string>[] = [{}, { DISPATCH_E2E_SIGNIN: "" }, oidc];
  test(
    "every harness importer refuses a value other than oidc or unset, naming those",
    async () => {
      for (const value of refusedSignins) {
        const { code, stderr } = await importPorts({ ...twoProcesses, DISPATCH_E2E_SIGNIN: value });
        expect(code).not.toBe(0);
        expect(stderr).toContain(
          `DISPATCH_E2E_SIGNIN must be "oidc" or unset, not ${JSON.stringify(value)}`
        );
      }
      for (const env of acceptedSignins) {
        expect((await importPorts(env)).code).toBe(0);
      }
    },
    rowLimit(...[...refusedSignins, ...acceptedSignins].map(() => "short" as const))
  );

  // Each value is one import of its own, so the row's limit is read from the list.
  const fewerProcesses = ["", "1"];
  test(
    "oidc is refused without two processes",
    async () => {
      for (const processes of fewerProcesses) {
        const { code, stderr } = await importPorts({
          DISPATCH_E2E_PROCESSES: processes,
          DISPATCH_E2E_SIGNIN: "oidc",
        });
        expect(code).not.toBe(0);
        expect(stderr).toContain("DISPATCH_E2E_SIGNIN=oidc needs DISPATCH_E2E_PROCESSES=2");
      }
    },
    rowLimit(...fewerProcesses.map(() => "short" as const))
  );

  test(
    "the issuer's port joins the collision check under oidc only",
    async () => {
      const resolve = [
        "bun",
        "-e",
        `(await import(${JSON.stringify(module("harness-ports.ts"))})).harnessPorts()`,
      ];
      const clash = { DISPATCH_E2E_SIGNIN_ISSUER_PORT: "9036", FAKE_ENVOY_PORT: "9036" };
      const underOidc = await run(resolve, { ...clash, ...oidc });
      expect(underOidc.code).not.toBe(0);
      expect(underOidc.stderr).toContain(
        "FAKE_ENVOY_PORT and DISPATCH_E2E_SIGNIN_ISSUER_PORT name port 9036"
      );
      expect((await run(resolve, { ...clash, ...twoProcesses })).code).toBe(0);
    },
    rowLimit("short", "short")
  );
});
