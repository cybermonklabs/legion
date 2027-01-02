// c-r10-list, the bucket arm (R10): the builder's list write (writeSources) never puts an older revision over a newer
// one. Against a fake bucket, revision 5 publishes while a delayed writer of revision 4 waits after its read of
// v1/sources.json; the delayed writer then goes on, and the bucket keeps revision 5. The negative control runs the same
// arm against a copy of the tool whose writer has no revision check (test/mutant.mjs): it leaves revision 4. Each runs
// against the fake Cloud Storage server and the file:// backend, over no list and over revision 3.
import assert from "node:assert/strict";
import { describe, test } from "node:test";
import { fakeGcs } from "./fake-gcs.mjs";
import { LISTED, tmpdir } from "./helpers.mjs";
import { mutant, REAL } from "./mutant.mjs";
import { pauseAt, reached, release } from "./pause.mjs";

const SOURCES = "v1/sources.json";
const POINT = "after-sources-read";
const list = (revision) => ({ revision, sources: LISTED.sources });

// A writer of the list without its revision check.
const DEFECT = () =>
  mutant({
    file: "lib/build.mjs",
    from: "current && !(current.revision < sources.revision)",
    to: "false",
  });

async function world(kind, lib) {
  if (kind === "file") {
    const { createFileBackend } = await lib.import("lib/file-backend.mjs");
    return { backend: createFileBackend(tmpdir("cgb-c-r10.")), close: async () => {} };
  }
  const { createGcsBackend } = await lib.import("lib/gcs.mjs");
  const gcs = fakeGcs();
  const endpoint = await gcs.listen();
  return {
    backend: createGcsBackend({ endpoint, token: async () => gcs.state.token }),
    close: () => gcs.close(),
  };
}

async function arm(kind, lib, seed) {
  const { writeSources } = await lib.import("lib/build.mjs");
  const { backend, close } = await world(kind, lib);
  try {
    if (seed)
      await backend.upload(
        "west",
        SOURCES,
        { data: Buffer.from(JSON.stringify(list(seed))) },
        { ifGenerationMatch: 0 }
      );
    // The delayed writer of revision 4 reads the list, then waits.
    const pause = pauseAt(POINT);
    const delayed = writeSources(backend, "west", list(4), { env: pause.env });
    await reached(pause.dir, POINT);
    const five = await writeSources(backend, "west", list(5), { env: {} });
    assert.deepEqual(five, { written: true, revision: 5 }, "c-r10-list: revision 5 publishes");
    release(pause.dir, POINT);
    const four = await delayed;
    const held = JSON.parse((await backend.read("west", SOURCES)).data).revision;
    assert.equal(held, 5, `c-r10-list: the bucket keeps revision 5; it holds revision ${held}`);
    assert.deepEqual(
      four,
      { written: false, revision: 5 },
      "c-r10-list: the delayed writer writes nothing"
    );
  } finally {
    await close();
  }
}

for (const kind of ["gcs", "file"])
  describe(`c-r10-list bucket arm, ${kind === "gcs" ? "fake Cloud Storage server" : "file:// backend"}`, {
    concurrency: 4,
  }, () => {
    for (const seed of [null, 3]) {
      const over = seed ? `over revision ${seed}` : "over no list";
      test(`a delayed writer of revision 4 that read before revision 5 landed leaves revision 5, ${over}`, () =>
        arm(kind, REAL, seed));

      test(`negative control: a writer without its revision check leaves revision 4, ${over}`, async (t) => {
        let failure = null;
        try {
          await arm(kind, DEFECT(), seed);
        } catch (error) {
          failure = error;
        }
        assert.ok(failure, "the arm passed against a writer without its revision check");
        t.diagnostic(`the arm failed: ${String(failure.message).split("\n")[0]}`);
        assert.match(
          failure.message,
          /^c-r10-list: the bucket keeps revision 5; it holds revision 4/
        );
      });
    }
  });
