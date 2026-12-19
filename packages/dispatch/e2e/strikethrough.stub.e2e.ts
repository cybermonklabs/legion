/** @stack stub
 *  Tilde runs of different lengths, read in a past version of the spec: the tree the server read
 *  that version's markdown into, drawn by the engine from one fixed answer, so it runs against
 *  typed answers from the builders in `e2e/stub/answers/`
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { expectParagraphReadings } from "./editor";
import type { PastVersionScene } from "./stub/answers/states/past-version";
import { stubbed } from "./stub/stub-test";

// A run of tildes strikes only when it pairs with a run of its own length, and a run may open
// right after an escaped tilde. Three readers answer that, and only one of them needs a browser:
// a past version draws the tree the server read that version's markdown into (VersionView.tsx,
// which feeds the read-only editor `markdown_tree` and parses nothing in the browser), so this
// row is the server's own reading drawn by the engine, and it reads
// the document and its reading from the one fixture table. The spec editor binds to the Yjs
// fragment the server writes, which `fixtures.json` pins without a browser (`pm_json`,
// `yjs_update_v1_b64`); a comment parses through the headless engine, which
// `web/src/features/refs/fixture-table-readings.test.ts` runs over every document of that table;
// and the spelling the stored text takes for an unpaired tilde is
// `packages/envoy/internal/dispatch/pmdoc/writer_spelling_test.go`'s.
//
// What the row reads is the version the server already stored, so it runs against typed answers
// from the builders in `e2e/stub/answers/` rather than against a harness
// (packages/dispatch/e2e/stub/README.md, "The stubbed layer"); its state is
// `states/strikethrough.ts`.

const entry = fixture("strikethrough-run-lengths");

const test = stubbed<PastVersionScene>();

test("tilde runs of different lengths stay text in a past version of the spec, and a run after an escaped tilde strikes @pr", async ({
  page,
  scene,
}) => {
  await page.goto(`/issues/${scene.issue}/artifacts/spec?v=1`);
  await expectParagraphReadings(page.getByTestId("version-view"), entry.reading.paragraphs);
});
