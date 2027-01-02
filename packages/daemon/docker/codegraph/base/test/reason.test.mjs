// errorReason: what a log line, a receipt or a state file says about an error. The log rule allows no path, so the
// reason is the error's code or its name, never its message, which can hold one. buildReason: what the build prints,
// which keeps the text of the tool's own diagnostics alone.
import assert from "node:assert/strict";
import { test } from "node:test";
import { buildReason } from "../lib/build.mjs";
import { Diagnostic, PreconditionFailed } from "../lib/errors.mjs";
import { createGcsBackend } from "../lib/gcs.mjs";
import { withLockFile } from "../lib/holds.mjs";
import { errorReason } from "../lib/reason.mjs";
import { fakeGcs } from "./fake-gcs.mjs";
import { tmpdir } from "./helpers.mjs";

const SECRET = "/work/src/some-checkout/private/file.ts";

test("errorReason gives an error's code, else its name, and never its message", () => {
  const coded = Object.assign(new Error(`ENOENT: no such file or directory, open '${SECRET}'`), {
    code: "ENOENT",
  });
  assert.equal(errorReason(coded), "ENOENT");
  assert.equal(
    errorReason(Object.assign(new Error(SECRET), { code: 404 })),
    "404",
    "a numeric code"
  );
  assert.equal(errorReason(new TypeError(`cannot read ${SECRET}`)), "TypeError");
  assert.equal(
    errorReason(Object.assign(new RangeError(SECRET), { code: `bad ${SECRET}` })),
    "RangeError",
    "a code that is not a plain token is not printed"
  );
  assert.equal(errorReason(SECRET), "error", "a thrown string is not printed");
  assert.equal(errorReason(undefined), "error");
  for (const value of [coded, new TypeError(SECRET), SECRET, { message: SECRET, name: SECRET }])
    assert.ok(!errorReason(value).includes("/"), `no path: ${errorReason(value)}`);
});

test("a store lock that is not taken in time fails with the reason lock-timeout", async () => {
  const file = `${tmpdir("cgb-reason.")}/x.lock`;
  const outer = await withLockFile(file, async () => {
    try {
      await withLockFile(file, async () => {}, { waitSeconds: 1 });
      return "taken";
    } catch (error) {
      return errorReason(error);
    }
  });
  assert.equal(outer, "lock-timeout");
});

test("build prints a diagnostic's text, a Cloud Storage status error's status, and of any other error its code or name (review 3, pass 4)", async () => {
  const fetch = new Diagnostic("git fetch exited 128 (3 lines on stderr, not shown)");
  assert.equal(buildReason(fetch), fetch.message, "a diagnostic keeps its text");
  const refused = new PreconditionFailed("west", "v1/github.com/a/b/index.json", 7);
  assert.equal(buildReason(refused), refused.message, "a failed precondition keeps its text");
  for (const [label, error, printed] of [
    ["a plain Error", new Error(`invalid object name ${SECRET}`), "Error"],
    ["a TypeError", new TypeError(`cannot read ${SECRET}`), "TypeError"],
    ["a system error", Object.assign(new Error(`open '${SECRET}'`), { code: "ENOENT" }), "ENOENT"],
    [
      "a coded Error",
      Object.assign(new Error(SECRET), { code: "invalid-object-name" }),
      "invalid-object-name",
    ],
  ])
    assert.equal(buildReason(error), printed, label);
  // A Cloud Storage refusal of an object whose name is a path, as an index entry can name one.
  const fake = fakeGcs();
  const endpoint = await fake.listen();
  try {
    const backend = createGcsBackend({ endpoint, token: async () => fake.state.token });
    fake.failReads("b", 403);
    const refusal = await backend.stat("b", `v1${SECRET}`).then(
      () => null,
      (error) => error
    );
    assert.match(refusal?.message ?? "", /HTTP 403/, "CONTROL: the server refused the read");
    const said = buildReason(refusal);
    assert.match(said, /HTTP 403/, `the status: ${said}`);
    assert.ok(!said.includes(SECRET) && !said.includes("private"), `no object name: ${said}`);
  } finally {
    await fake.close();
  }
});
