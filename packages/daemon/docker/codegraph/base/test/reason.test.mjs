// errorReason: what a log line, a receipt or a state file says about an error. The log rule allows no path, so the
// reason is the error's code or its name, never its message, which can hold one.
import assert from "node:assert/strict";
import { test } from "node:test";
import { withLockFile } from "../lib/holds.mjs";
import { errorReason } from "../lib/reason.mjs";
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
