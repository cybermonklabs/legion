// c-r4-chains negative control: a trigger that compares the tip with the newest entry, not the newest usable one,
// creates no Job after the deleted object, and the chain fails there.
import assert from "node:assert/strict";
import { test } from "node:test";
import { indexName, newestEntry } from "../lib/model.mjs";
import { readJson } from "../lib/store.mjs";
import { chain } from "./trigger-world.mjs";

const newestOnly =
  ({ backend }) =>
  async (bucket, source, engine) => {
    const index = await readJson(
      backend,
      bucket,
      indexName(source.repo, source.repositoryId, engine)
    );
    return index ? newestEntry(index.value) : null;
  };

test("c-r4-chains fails at the lost object when the trigger reads the newest entry, not the newest usable one", async () => {
  await assert.rejects(chain({ newestUsable: newestOnly }), (error) => {
    assert.match(String(error), /arm 5a: a later pass rebuilds the tip/);
    return true;
  });
});
