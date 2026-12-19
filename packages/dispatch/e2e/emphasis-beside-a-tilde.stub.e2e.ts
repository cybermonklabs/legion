/** @stack stub
 *  An asterisk beside a tilde, read in a past version of the spec: the tree the server read that
 *  version's markdown into, which the page draws from one fixed answer, so it runs against typed
 *  answers from the builders in `e2e/stub/answers/`
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 */
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { expectParagraphReadings } from "./editor";
import type { PastVersionScene } from "./stub/answers/states/past-version";
import { stubbed } from "./stub/stub-test";

// An asterisk beside a tilde opens or closes emphasis as the browser's engine (micromark) says:
// a tilde is punctuation, so `b*~*` emphasizes the tilde, while `~**b<*` and `*b**~~` pair
// nothing. One reader of that answer needs a browser and the rest do not: a past version hands
// the tree the server read that version's markdown into (VersionView.tsx, which feeds the
// read-only editor `markdown_tree` and parses nothing in the browser), so this row is the
// server's own reading drawn by the engine, and it reads the document and its reading
// from the one fixture table. The spec editor binds to the Yjs fragment the server writes, which
// `fixtures.json` pins without a browser (`pm_json`, `yjs_update_v1_b64`); a comment parses
// through the headless engine, which `web/src/features/refs/fixture-table-readings.test.ts` runs
// over every document of that table; and the spelling the stored text takes for each run is
// `packages/envoy/internal/dispatch/pmdoc/writer_spelling_test.go`'s.
//
// What the row reads is the version the server already stored, so it runs against typed answers
// from the builders in `e2e/stub/answers/` rather than against a harness
// (packages/dispatch/e2e/stub/README.md, "The stubbed layer"); its state is
// `states/emphasis-beside-a-tilde.ts`.

const entry = fixture("emphasis-beside-a-tilde");

const test = stubbed<PastVersionScene>();

test("an asterisk beside a tilde emphasizes as the engine reads it in a past version of the spec @pr", async ({
  page,
  scene,
}) => {
  await page.goto(`/issues/${scene.issue}/artifacts/spec?v=1`);
  await expectParagraphReadings(page.getByTestId("version-view"), entry.reading.paragraphs);
});
