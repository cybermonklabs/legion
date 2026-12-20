import { describe, expect, test } from "bun:test";
import { chmodSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { rowLimit, runBounded } from "./bounded-subprocess";

const module = (name: string) => fileURLToPath(new URL(`../${name}`, import.meta.url));
const runServer = module("run-server.sh");
const runGithubListener = module("run-github-listener.sh");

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

const oidc = { DISPATCH_E2E_PROCESSES: "2", DISPATCH_E2E_SIGNIN: "oidc" };
// Any executable file stands for the listener binary where nothing starts it: this Bun.
const executable = process.execPath;

/** A directory of its own holding a stand-in listener that prints how many arguments it was given
 *  and its whole environment, then exits: what the wrapper hands the real one. With `provisioner`
 *  it holds a stand-in fixturebuckets beside it as well, which prints its arguments and its
 *  environment, each line prefixed `fixturebuckets `, and exits with `provisioner`'s code. */
function standIn(provisioner?: { readonly exit: number }): {
  readonly binary: string;
  readonly dir: string;
} {
  const dir = mkdtempSync(join(tmpdir(), "github-listener-stand-in-"));
  const binary = join(dir, "envoy-listener");
  writeFileSync(binary, '#!/usr/bin/env bash\necho "argc=$#"\nenv\n');
  chmodSync(binary, 0o755);
  if (provisioner !== undefined) {
    const fixture = join(dir, "fixturebuckets");
    writeFileSync(
      fixture,
      `#!/usr/bin/env bash\necho "fixturebuckets args $*"\nenv | sed 's/^/fixturebuckets env /'\nexit ${provisioner.exit}\n`
    );
    chmodSync(fixture, 0o755);
  }
  return { binary, dir };
}

describe("DISPATCH_E2E_GITHUB_EVENTS", () => {
  const refused = ["true", "0", " 1"];
  test(
    "every harness importer refuses a value other than 1 or unset, naming those",
    async () => {
      for (const value of refused) {
        const { code, stderr } = await importPorts({
          ...oidc,
          DISPATCH_E2E_GITHUB_EVENTS: value,
          DISPATCH_E2E_LISTENER_BIN: executable,
        });
        expect(code).not.toBe(0);
        expect(stderr).toContain(
          `DISPATCH_E2E_GITHUB_EVENTS must be "1" or unset, not ${JSON.stringify(value)}`
        );
      }
      expect((await importPorts({ ...oidc, DISPATCH_E2E_GITHUB_EVENTS: "" })).code).toBe(0);
    },
    rowLimit(...[...refused, ""].map(() => "short" as const))
  );

  const outside: Record<string, string>[] = [{}, { DISPATCH_E2E_PROCESSES: "2" }];
  test(
    "1 is refused outside the verified OIDC two-process run",
    async () => {
      for (const env of outside) {
        const { code, stderr } = await importPorts({
          ...env,
          DISPATCH_E2E_GITHUB_EVENTS: "1",
          DISPATCH_E2E_LISTENER_BIN: executable,
        });
        expect(code).not.toBe(0);
        expect(stderr).toContain(
          "DISPATCH_E2E_GITHUB_EVENTS=1 needs DISPATCH_E2E_PROCESSES=2 and DISPATCH_E2E_SIGNIN=oidc"
        );
      }
    },
    rowLimit(...outside.map(() => "short" as const))
  );

  test(
    "1 needs an executable listener binary, and builds none",
    async () => {
      const missing = await importPorts({ ...oidc, DISPATCH_E2E_GITHUB_EVENTS: "1" });
      expect(missing.code).not.toBe(0);
      expect(missing.stderr).toContain(
        "DISPATCH_E2E_GITHUB_EVENTS=1 needs DISPATCH_E2E_LISTENER_BIN"
      );
      const absent = join(tmpdir(), "no-such-envoy-listener");
      const unusable = await importPorts({
        ...oidc,
        DISPATCH_E2E_GITHUB_EVENTS: "1",
        DISPATCH_E2E_LISTENER_BIN: absent,
      });
      expect(unusable.code).not.toBe(0);
      expect(unusable.stderr).toContain(
        `DISPATCH_E2E_LISTENER_BIN=${absent} is not an executable file`
      );
    },
    rowLimit("short", "short")
  );

  test(
    "1 needs fixturebuckets beside the listener binary, which provisions the bus first",
    async () => {
      const bare = standIn();
      const provisioned = standIn({ exit: 0 });
      try {
        const refused = await importPorts({
          ...oidc,
          DISPATCH_E2E_GITHUB_EVENTS: "1",
          DISPATCH_E2E_LISTENER_BIN: bare.binary,
        });
        expect(refused.code).not.toBe(0);
        expect(refused.stderr).toContain(
          `DISPATCH_E2E_LISTENER_BIN=${bare.binary} has no executable fixturebuckets beside it`
        );
        const accepted = await importPorts({
          ...oidc,
          DISPATCH_E2E_GITHUB_EVENTS: "1",
          DISPATCH_E2E_LISTENER_BIN: provisioned.binary,
        });
        expect(accepted.stderr).toBe("");
        expect(accepted.code).toBe(0);
      } finally {
        rmSync(bare.dir, { force: true, recursive: true });
        rmSync(provisioned.dir, { force: true, recursive: true });
      }
    },
    rowLimit("short", "short")
  );
});

describe("DISPATCH_E2E_GITHUB_BODIES", () => {
  test(
    "every harness importer refuses a value other than 1 or unset, and 1 outside an events run",
    async () => {
      const provisioned = standIn({ exit: 0 });
      try {
        const events = {
          ...oidc,
          DISPATCH_E2E_GITHUB_EVENTS: "1",
          DISPATCH_E2E_LISTENER_BIN: provisioned.binary,
        };
        const wrong = await importPorts({ ...events, DISPATCH_E2E_GITHUB_BODIES: "on" });
        expect(wrong.code).not.toBe(0);
        expect(wrong.stderr).toContain('DISPATCH_E2E_GITHUB_BODIES must be "1" or unset, not "on"');
        const outside = await importPorts({ ...oidc, DISPATCH_E2E_GITHUB_BODIES: "1" });
        expect(outside.code).not.toBe(0);
        expect(outside.stderr).toContain(
          "DISPATCH_E2E_GITHUB_BODIES=1 needs DISPATCH_E2E_GITHUB_EVENTS=1"
        );
        const accepted = await importPorts({ ...events, DISPATCH_E2E_GITHUB_BODIES: "1" });
        expect(accepted.stderr).toBe("");
        expect(accepted.code).toBe(0);
      } finally {
        rmSync(provisioned.dir, { force: true, recursive: true });
      }
    },
    rowLimit("short", "short", "short")
  );
});

describe("run-github-listener.sh", () => {
  const stack = {
    DISPATCH_E2E_GITHUB_WEBHOOK_SECRET: "throwaway-webhook-secret-of-the-stack",
    DISPATCH_E2E_NATS_URLS: "nats://127.0.0.1:4299",
  };

  test(
    "no credential, secret or bus of the caller's shell reaches the listener, and no secret rides its arguments",
    async () => {
      const { binary, dir } = standIn({ exit: 0 });
      // What a person's shell may hold: a real bus, a real webhook secret, a token and the
      // addresses of real services. None may reach the listener of a test stack.
      const caller = {
        DISPATCH_URL: "https://dispatch.example.invalid",
        ENVOY_GITHUB_WEBHOOK_SECRET: "a-caller-webhook-secret-that-must-not-reach-it",
        ENVOY_URL: "https://envoy.example.invalid",
        GITHUB_TOKEN: "ghp_caller_token_that_must_not_reach_it",
        NATS_URLS: "nats://envoy.example.invalid:4222",
      };
      try {
        const { code, stdout, stderr } = await run(["bash", runGithubListener], {
          ...stack,
          ...caller,
          DISPATCH_E2E_LISTENER_BIN: binary,
        });
        expect(code).toBe(0);
        const lines = stdout.split("\n");
        expect(
          lines[0],
          "the arguments the listener got, where any process on the machine reads them"
        ).toBe("argc=0");
        const values = lines.slice(1).flatMap((line) => {
          const at = line.indexOf("=");
          return at < 0 ? [] : [[line.slice(0, at), line.slice(at + 1)] as const];
        });
        for (const [name, value] of Object.entries(caller)) {
          expect(
            values.filter(([, held]) => held.includes(value)).map(([held]) => held),
            `the variables carrying the caller's ${name}`
          ).toEqual([]);
        }
        // The one bus it publishes to is the stack's loopback bus.
        expect(values.filter(([, held]) => held.startsWith("nats://"))).toEqual([
          ["NATS_URLS", stack.DISPATCH_E2E_NATS_URLS],
        ]);
        // The provisioning ran first, on that bus alone, in the same swept environment.
        const provisioning = stderr
          .split("\n")
          .filter((line) => line.startsWith("fixturebuckets "));
        expect(provisioning[0]).toBe(`fixturebuckets args -url ${stack.DISPATCH_E2E_NATS_URLS}`);
        for (const [name, value] of Object.entries(caller)) {
          expect(
            provisioning.filter((line) => line.includes(value)),
            `the provisioning's lines carrying the caller's ${name}`
          ).toEqual([]);
        }
      } finally {
        rmSync(dir, { force: true, recursive: true });
      }
    },
    rowLimit("short")
  );

  test(
    "accepts the bus's claimed loopback address but refuses non-loopback addresses",
    async () => {
      const { binary, dir } = standIn({ exit: 0 });
      try {
        const urls = [
          "nats://127.125.29.38:33557",
          "nats://128.0.0.1:4222",
          "nats://127.0.0.1.example.invalid:4222",
        ];
        const results = [];
        for (const url of urls) {
          const { code, stdout } = await run(["bash", runGithubListener], {
            ...stack,
            DISPATCH_E2E_LISTENER_BIN: binary,
            DISPATCH_E2E_NATS_URLS: url,
          });
          const handed = stdout
            .split("\n")
            .find((line) => line.startsWith("NATS_URLS="))
            ?.slice("NATS_URLS=".length);
          results.push({ url, code, handed });
        }
        expect(results).toEqual([
          { url: urls[0], code: 0, handed: urls[0] },
          { url: urls[1], code: 2, handed: undefined },
          { url: urls[2], code: 2, handed: undefined },
        ]);
      } finally {
        rmSync(dir, { force: true, recursive: true });
      }
    },
    rowLimit("short", "short", "short")
  );

  test(
    "refuses a bus that is not the stack's loopback bus, and a port the caller chose",
    async () => {
      const { binary, dir } = standIn({ exit: 0 });
      try {
        const remote = await run(["bash", runGithubListener], {
          ...stack,
          DISPATCH_E2E_LISTENER_BIN: binary,
          DISPATCH_E2E_NATS_URLS: "nats://envoy.example.invalid:4222",
        });
        expect(remote.code).toBe(2);
        expect(remote.stderr).toContain("DISPATCH_E2E_NATS_URLS must be the stack's loopback bus");
        const ported = await run(["bash", runGithubListener], {
          ...stack,
          DISPATCH_E2E_GITHUB_LISTENER_PORT: "9036",
          DISPATCH_E2E_LISTENER_BIN: binary,
        });
        expect(ported.code).toBe(2);
        expect(ported.stderr).toContain("unset DISPATCH_E2E_GITHUB_LISTENER_PORT");
      } finally {
        rmSync(dir, { force: true, recursive: true });
      }
    },
    rowLimit("short", "short")
  );

  test(
    "starts no listener without fixturebuckets beside it, or when the provisioning fails",
    async () => {
      const bare = standIn();
      const failing = standIn({ exit: 3 });
      try {
        const missing = await run(["bash", runGithubListener], {
          ...stack,
          DISPATCH_E2E_LISTENER_BIN: bare.binary,
        });
        expect(missing.code).toBe(2);
        expect(missing.stderr).toContain("no executable fixturebuckets beside the listener");
        expect(missing.stdout).not.toContain("argc=");
        const failed = await run(["bash", runGithubListener], {
          ...stack,
          DISPATCH_E2E_LISTENER_BIN: failing.binary,
        });
        expect(failed.code).toBe(3);
        expect(failed.stdout).not.toContain("argc=");
      } finally {
        rmSync(bare.dir, { force: true, recursive: true });
        rmSync(failing.dir, { force: true, recursive: true });
      }
    },
    rowLimit("short", "short")
  );

  test(
    "DISPATCH_E2E_GITHUB_BODIES=1 turns the listener's bodies on, unset leaves them off, and any other value starts nothing",
    async () => {
      const { binary, dir } = standIn({ exit: 0 });
      try {
        const bodies = (stdout: string) =>
          stdout
            .split("\n")
            .filter((line) => line.startsWith("ENVOY_GITHUB_BODIES="))
            .map((line) => line.slice("ENVOY_GITHUB_BODIES=".length));
        const on = await run(["bash", runGithubListener], {
          ...stack,
          DISPATCH_E2E_GITHUB_BODIES: "1",
          DISPATCH_E2E_LISTENER_BIN: binary,
        });
        expect(on.code).toBe(0);
        expect(bodies(on.stdout)).toEqual(["on"]);
        expect(on.stdout).not.toContain("DISPATCH_E2E_GITHUB_BODIES=");
        const off = await run(["bash", runGithubListener], {
          ...stack,
          DISPATCH_E2E_LISTENER_BIN: binary,
          ENVOY_GITHUB_BODIES: "on",
        });
        expect(off.code).toBe(0);
        expect(bodies(off.stdout), "a caller's own ENVOY_GITHUB_BODIES is swept").toEqual([]);
        const refused = await run(["bash", runGithubListener], {
          ...stack,
          DISPATCH_E2E_GITHUB_BODIES: "on",
          DISPATCH_E2E_LISTENER_BIN: binary,
        });
        expect(refused.code).toBe(2);
        expect(refused.stderr).toContain("DISPATCH_E2E_GITHUB_BODIES must be 1 or unset, not on");
        expect(refused.stdout).not.toContain("argc=");
      } finally {
        rmSync(dir, { force: true, recursive: true });
      }
    },
    rowLimit("short", "short", "short")
  );
});

describe("DISPATCH_E2E_IDENTITY=iap", () => {
  const base = {
    DATABASE_URL: "postgres://postgres@127.0.0.1:1/never-opened",
    DISPATCH_E2E_PORT: "9031",
    DISPATCH_E2E_PROCESSES: "2",
    FAKE_BROKER_PORT: "9032",
    FAKE_ENVOY_PORT: "9033",
    FAKE_GITHUB_PORT: "9034",
  };
  test(
    "run-server.sh refuses the IAP pair beside OIDC sign-in, and without its fixture entry",
    async () => {
      const beside = await run(["bash", runServer], {
        ...base,
        DISPATCH_E2E_IDENTITY: "iap",
        DISPATCH_E2E_SIGNIN: "oidc",
      });
      expect(beside.code).toBe(2);
      expect(beside.stderr).toContain(
        "DISPATCH_E2E_IDENTITY=iap is a pair behind its IAP fixture proxy"
      );
      const entryless = await run(["bash", runServer], { ...base, DISPATCH_E2E_IDENTITY: "iap" });
      expect(entryless.code).not.toBe(0);
      expect(entryless.stderr).toContain(
        "DISPATCH_E2E_IAP_SERVER_BIN must name the test-only IAP process entry"
      );
    },
    rowLimit("short", "short")
  );
});
