import { describe, expect, setDefaultTimeout, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type * as EnvoyConfigModule from "../envoy-config";
import { shellQuote } from "../shell-quote";

setDefaultTimeout(HANG_GUARD_MS);

const tempDir = temporaryDirectories("envoy-config-copies");

function writeFile(file: string, contents: unknown): string {
  mkdirSync(path.dirname(file), { recursive: true });
  writeFileSync(file, JSON.stringify(contents));
  return file;
}

function commandEnvironment(home: string): Record<string, string | undefined> {
  return { HOME: home, PATH: process.env["PATH"] };
}

describe("a ! command in envoy.json", () => {
  test("is kept for every copy of the module in the process, by command, file and directory", async () => {
    const home = tempDir();
    const env = commandEnvironment(home);
    const runs = path.join(home, "runs");
    const sharedToken = fixtureSecret("dsp");
    const command = `!echo run >> ${shellQuote(runs)}; echo ${sharedToken}`;
    const first = writeFile(path.join(home, "one", "envoy.json"), { dispatch: { token: command } });
    const second = writeFile(path.join(home, "two", "envoy.json"), {
      dispatch: { token: command },
    });
    const source = "../envoy-config.ts";
    const copies: (typeof EnvoyConfigModule)[] = [
      await import(`${source}?a`),
      await import(`${source}?b`),
    ];
    expect(copies[0]).not.toBe(copies[1]);
    for (const copy of copies) {
      expect(await copy.fileValue(command, "dispatch.token", first, env)).toBe(sharedToken);
    }
    expect(readFileSync(runs, "utf-8")).toBe("run\n");
    for (const copy of copies) {
      expect(await copy.fileValue(command, "dispatch.token", second, env)).toBe(sharedToken);
    }
    expect(readFileSync(runs, "utf-8")).toBe("run\nrun\n");
  });

  test("read again while its command runs, by any copy of the module, waits for that one run", async () => {
    const home = tempDir();
    const env = commandEnvironment(home);
    const runs = path.join(home, "runs");
    const sharedToken = fixtureSecret("dsp");
    const command = `!echo run >> ${shellQuote(runs)}; echo ${sharedToken}`;
    const file = writeFile(path.join(home, "envoy.json"), { dispatch: { token: command } });
    const source = "../envoy-config.ts";
    const one: typeof EnvoyConfigModule = await import(`${source}?c`);
    const two: typeof EnvoyConfigModule = await import(`${source}?d`);
    const reads = [one, two, one].map((copy) =>
      copy.fileValue(command, "dispatch.token", file, env)
    );
    const kept = two
      .fileValue(command, "dispatch.token", file, env, "kept")
      .catch((error: unknown) => String(error));
    expect(await Promise.all(reads)).toEqual([sharedToken, sharedToken, sharedToken]);
    expect(await kept).toContain(
      `${file}: dispatch.token's command has not run in this process yet`
    );
    expect(readFileSync(runs, "utf-8")).toBe("run\n");
  });
});
