import { expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { processRow } from "../process-row";
import { storeAnswer } from "./store.fixture";
import { runOn, testStore } from "./store-fixture.test-helper";

// Each row makes its folders in one folder of the file, which is removed once after the last
// row: a removal starts a process, and one after each row took much of this file's time.
const temporaryRoot = temporaryDirectory("activity-store-fixture", { root: bunModuleRoot() });
const temporary = (suffix?: string) => mkdtempSync(join(temporaryRoot, `${suffix ?? "row"}-`));
const helper = join(import.meta.dir, "store-fixture.test-helper.ts");

const deployment = {
  TRANSCRIPT_STORE_URL: "https://store.example/",
  TRANSCRIPT_STORE_TOKEN_FILE: "/run/store-token",
  ACTIVITY_TRANSCRIPT_STORE_URL: "https://activity-store.example/",
  ACTIVITY_TRANSCRIPT_STORE_TOKEN_FILE: "/run/activity-store-token",
};

test("the deployment's store settings name no test store", () => {
  expect(testStore(deployment)).toBeUndefined();
  expect(testStore({ ...deployment, ACTIVITY_TEST_STORE_URL: "" })).toBeUndefined();
});

test.each([
  "http://127.0.0.1:8123/",
  "http://127.4.5.6:1/",
  "http://localhost:8123/",
  "http://[::1]:8123/",
])("a test store on this host, %s, is read with its URL alone", (url) => {
  expect(testStore({ ...deployment, ACTIVITY_TEST_STORE_URL: url })).toEqual({
    ACTIVITY_TRANSCRIPT_STORE_URL: url,
  });
});

test.each([
  "https://store.example/",
  "http://10.0.0.8:8123/",
  "http://127.0.0.1.example/",
  "http://localhost.example:8123/",
  "http://127.0.0.1@store.example:8123/",
])("a test store on another host, %s, needs ACTIVITY_TEST_STORE_ALLOW_REMOTE=1", (url) => {
  for (const allow of [undefined, "", "0", "true"])
    expect(() =>
      testStore({ ACTIVITY_TEST_STORE_URL: url, ACTIVITY_TEST_STORE_ALLOW_REMOTE: allow })
    ).toThrow(`which is not a loopback host. Set ACTIVITY_TEST_STORE_ALLOW_REMOTE=1`);
  expect(
    testStore({ ACTIVITY_TEST_STORE_URL: url, ACTIVITY_TEST_STORE_ALLOW_REMOTE: "1" })
  ).toEqual({ ACTIVITY_TRANSCRIPT_STORE_URL: url });
});

test("a test store setting that is no URL is refused by name", () => {
  expect(() => testStore({ ACTIVITY_TEST_STORE_URL: "store" })).toThrow(
    "ACTIVITY_TEST_STORE_URL is not a URL."
  );
});

processRow(
  "a store-fixture case skips with the deployment's settings and runs on the test store alone",
  async () => {
    const credentials: (string | null)[] = [];
    let deploymentRequests = 0;
    const testServer = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: (request) => {
        credentials.push(request.headers.get("Authorization"));
        return storeAnswer('{"value":1}\n');
      },
    });
    const deploymentServer = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: () => {
        deploymentRequests++;
        return storeAnswer('{"value":2}\n');
      },
    });
    try {
      const cwd = temporary();
      const token = join(cwd, "token");
      await Bun.write(token, "deployment-token\n");
      await Bun.write(
        join(cwd, "probe.test.ts"),
        `import { expect } from "bun:test";
import { inline, runOn, storeTest } from ${JSON.stringify(helper)};
storeTest("probe", async () => {
  const rows = await runOn("SELECT n AS value FROM events.probe", {
    "events.probe": inline("n UInt8", ["(1)"]),
  });
  expect(rows).toEqual([{ value: 1 }]);
});
`
      );
      const stores = {
        TRANSCRIPT_STORE_URL: deploymentServer.url.href,
        TRANSCRIPT_STORE_TOKEN_FILE: token,
        ACTIVITY_TRANSCRIPT_STORE_URL: deploymentServer.url.href,
        ACTIVITY_TRANSCRIPT_STORE_TOKEN_FILE: token,
      };
      const probe = async (env: Record<string, string>) => {
        const child = Bun.spawn([process.execPath, "test", "./probe.test.ts"], {
          cwd,
          env: {
            PATH: process.env.PATH ?? "",
            TMPDIR: cwd,
            BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
            ...stores,
            ...env,
          },
          stdout: "pipe",
          stderr: "pipe",
        });
        const [code, out, err] = await settled(
          "the store-fixture probe to exit",
          Promise.all([
            child.exited,
            new Response(child.stdout).text(),
            new Response(child.stderr).text(),
          ])
        );
        return { code, text: `${out}${err}` };
      };

      const skipped = await probe({});
      expect(skipped.text).toMatch(/^\s*1 skip$/m);
      expect(skipped.code).toBe(0);
      const ran = await probe({ ACTIVITY_TEST_STORE_URL: testServer.url.href });
      expect(ran.text).toMatch(/^\s*1 pass$/m);
      expect(ran.code).toBe(0);
      const refused = await probe({ ACTIVITY_TEST_STORE_URL: "http://store.example/" });
      expect(refused.text).toContain(
        "ACTIVITY_TEST_STORE_URL names store.example, which is not a loopback host."
      );
      expect(refused.code).not.toBe(0);
      // The test store gets two requests, each with no credential: the creation of the
      // transcripts database that the reader names, and the probe's query.
      expect({ credentials, deploymentRequests }).toEqual({
        credentials: [null, null],
        deploymentRequests: 0,
      });
    } finally {
      await Promise.all([testServer.stop(true), deploymentServer.stop(true)]);
    }
  }
);

test("the literal fixture refuses an unsubstituted production relation before opening the store", async () => {
  await expect(
    runOn("SELECT count() AS rows FROM events.session_batches WHERE batch = {batch:UInt64}", {})
  ).rejects.toThrow("literal SQL fixture still names a production relation");
});
