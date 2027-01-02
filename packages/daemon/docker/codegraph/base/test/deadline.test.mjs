// A storage read past its deadline (lib/deadline.mjs) ends at the deadline with the code ETIMEDOUT, and its storage
// request ends with it. Against a server in place of Cloud Storage that takes each request and never answers, the
// server sees the request's socket close soon after the deadline, and no second request follows. The file:// backend,
// whose reads are synchronous, refuses a read or stat whose signal has already ended; readJson passes its signal on.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import path from "node:path";
import { test } from "node:test";
import { setTimeout as sleep } from "node:timers/promises";
import { pathToFileURL } from "node:url";
import { withDeadline } from "../lib/deadline.mjs";
import { createFileBackend } from "../lib/file-backend.mjs";
import { createGcsBackend } from "../lib/gcs.mjs";
import { readJson } from "../lib/store.mjs";
import { HERE, tmpdir } from "./helpers.mjs";
import { stalledStorage } from "./stalled-storage.mjs";

const DEADLINE_MS = 200;
// Bounds for a loaded machine (load average near 38): seconds, where an idle one takes milliseconds.
const SETTLE_MS = 10_000;
// Longer than the GCS client's first backoff (250 ms): a retry after the abort would reach the server within it.
const RETRY_WINDOW_MS = 2000;

// A deadline's end: what the read's caller sees when the deadline passes first.
const ENDED = () => Object.assign(new Error("deadline"), { code: "ETIMEDOUT" });

const outcomeOf = (promise) =>
  promise.then(
    () => "answered",
    (error) => error
  );

function counting() {
  const asked = { tokens: 0 };
  return {
    asked,
    token: async () => {
      asked.tokens++;
      return "t";
    },
  };
}

for (const op of ["read", "stat"])
  test(`a stalled GCS ${op} ends at its deadline with its request aborted, and is not retried`, async () => {
    const storage = await stalledStorage();
    const { asked, token } = counting();
    const backend = createGcsBackend({ endpoint: storage.endpoint, token });
    try {
      let inner;
      const started = Date.now();
      const outcome = await outcomeOf(
        withDeadline((signal) => {
          inner = backend[op]("bucket", "v1/sources.json", { signal });
          return inner;
        }, DEADLINE_MS)
      );
      const took = Date.now() - started;
      assert.equal(outcome?.code, "ETIMEDOUT", `the ${op} ended with ${outcome?.code ?? outcome}`);
      assert.doesNotMatch(
        outcome.message,
        /bucket|sources|127\.0\.0\.1/,
        "the timeout names no path"
      );
      assert.ok(took >= DEADLINE_MS - 20, `the ${op} ended ${took} ms in, before its deadline`);
      assert.ok(took < SETTLE_MS, `the ${op} ended ${took} ms in, long after its deadline`);
      const closed = await storage.closed(0, SETTLE_MS);
      assert.notEqual(
        closed,
        "open",
        `the ${op}'s storage request was still open ${SETTLE_MS} ms after its deadline`
      );
      const ran = await Promise.race([outcomeOf(inner), sleep(SETTLE_MS, "running")]);
      assert.notEqual(
        ran,
        "running",
        `the backend's ${op} still ran ${SETTLE_MS} ms after its deadline`
      );
      assert.notEqual(
        ran,
        "answered",
        `the backend's ${op} answered a request the server never answered`
      );
      await sleep(RETRY_WINDOW_MS);
      assert.equal(
        storage.requests.length,
        1,
        `the server saw ${storage.requests.length} requests: a retry after the abort`
      );
      assert.equal(asked.tokens, 1, "the client asked for a second token after the abort: a retry");
    } finally {
      await storage.close();
    }
  });

test("a GCS read or stat whose signal has already ended sends no request", async () => {
  const storage = await stalledStorage();
  const { asked, token } = counting();
  const backend = createGcsBackend({ endpoint: storage.endpoint, token });
  try {
    for (const op of ["read", "stat"]) {
      const signal = AbortSignal.abort(ENDED());
      const outcome = await Promise.race([
        outcomeOf(backend[op]("bucket", "v1/sources.json", { signal })),
        sleep(SETTLE_MS, "running"),
      ]);
      assert.equal(outcome?.code, "ETIMEDOUT", `the ${op} ended with ${outcome?.code ?? outcome}`);
    }
    await sleep(RETRY_WINDOW_MS);
    assert.deepEqual(storage.requests, [], "a read whose signal had ended reached the server");
    assert.equal(asked.tokens, 0, "a read whose signal had ended asked for a token");
  } finally {
    await storage.close();
  }
});

test("a read that answers before its deadline gives its answer, and its signal never ends", async () => {
  let given;
  const got = await withDeadline(async (signal) => {
    given = signal;
    await sleep(10);
    return "bytes";
  }, SETTLE_MS);
  assert.equal(got, "bytes");
  await sleep(50);
  assert.equal(given?.aborted, false, "the signal of a read that answered in time was aborted");
});

test("the file:// backend refuses a read or stat whose signal has ended, and readJson passes its signal on", async () => {
  const backend = createFileBackend(tmpdir("cgb-deadline."));
  await backend.upload(
    "bucket",
    "v1/x.json",
    { data: Buffer.from('{"a":1}') },
    { ifGenerationMatch: 0 }
  );
  const live = new AbortController().signal;
  assert.deepEqual(
    (await readJson(backend, "bucket", "v1/x.json", { signal: live }))?.value,
    { a: 1 },
    "CONTROL: readJson with a live signal reads the object"
  );
  assert.ok(
    await backend.stat("bucket", "v1/x.json", { signal: live }),
    "CONTROL: a stat with a live signal describes the object"
  );
  const signal = AbortSignal.abort(ENDED());
  for (const [what, run] of [
    ["read", () => backend.read("bucket", "v1/x.json", { signal })],
    ["stat", () => backend.stat("bucket", "v1/x.json", { signal })],
    ["readJson", () => readJson(backend, "bucket", "v1/x.json", { signal })],
  ])
    await assert.rejects(
      run(),
      (error) => error.code === "ETIMEDOUT",
      `a file:// ${what} whose signal had ended answered`
    );
});

// The test runner holds its own process open, so this runs in a process of its own, whose only handle is the deadline.
test("a read that holds no handle of its own still ends at its deadline, not in an empty event loop", () => {
  const helper = pathToFileURL(path.join(HERE, "..", "lib", "deadline.mjs")).href;
  const script = `import { withDeadline } from ${JSON.stringify(helper)};
const outcome = await withDeadline(() => new Promise(() => {}), 100).catch((error) => error.code);
process.stdout.write(String(outcome));`;
  const run = spawnSync(process.execPath, ["--input-type=module", "-e", script], {
    encoding: "utf8",
    timeout: SETTLE_MS,
  });
  assert.equal(
    run.stdout,
    "ETIMEDOUT",
    `the process ended with status ${run.status} and printed ${JSON.stringify(run.stdout)}`
  );
});
