// c-r4-chains negative control: a builder that publishes to both buckets as one step (it writes nothing unless
// every bucket takes a write) lists nothing in us-west1 while us-central1 fails, and the chain fails there.
import assert from "node:assert/strict";
import crypto from "node:crypto";
import { test } from "node:test";
import { BUCKETS, chain } from "./trigger-world.mjs";

const oneStep =
  ({ runner, backend }) =>
  async (job) => {
    for (const bucket of [BUCKETS.west, BUCKETS.central]) {
      try {
        await backend.upload(
          bucket,
          `probe/${crypto.randomUUID()}`,
          { data: Buffer.from("x") },
          { ifGenerationMatch: 0 }
        );
      } catch {
        return "Failed";
      }
    }
    return runner(job);
  };

test("c-r4-chains fails at us-west1 alone when the builder publishes both buckets as one step", async () => {
  await assert.rejects(chain({ runner: oneStep }), (error) => {
    assert.match(String(error), /arm 3: west lists a usable base/);
    return true;
  });
});
