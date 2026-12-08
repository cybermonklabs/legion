import { afterAll, afterEach, beforeAll, expect, test } from "bun:test";
import { keepTheReadersPlace } from "@legion/design/shell/readers-place";
import { whatItDoes } from "@legion/design/shell/readers-scroll";
import {
  anEditor,
  hearTheReader,
  holdThePagePortForEachRow,
  keydown,
  pageOf,
  restoreTheBrowser,
  THE_READERS_CASES,
} from "@legion/design/testing/readers-place-harness";
import { bindTheIssuePagesKeys } from "../../__tests__/readers-place-harness";

holdThePagePortForEachRow();
afterEach(restoreTheBrowser);

// The page's own shortcuts, as the issue page registers them, in the application's registry:
// the one the table reads (`bindTheIssuePagesKeys`, the harness).
let unregister: (() => void) | undefined;
beforeAll(() => {
  unregister = bindTheIssuePagesKeys();
});
afterAll(() => unregister?.());

// Every input of the table, delivered through the listeners the harness holds (`hearTheReader`).
for (const row of THE_READERS_CASES) {
  if (
    !row.input.some(
      (step) =>
        step.type === "keydown" && (step.key === "s" || step.key === "1" || step.key === "t")
    )
  )
    continue;
  const outcome = row.moves ? "waits for the movement it begins" : "is answered";

  // A panel's arrival: the document's own keeper, and a panel landing above the reader.
  test(`${row.entry}: a panel landing above a reader after ${row.name} ${outcome}`, () => {
    const page = pageOf(40, 0);
    page.scrollTo(1_250);
    const release = keepTheReadersPlace(page.drawn);
    try {
      hearTheReader(row.input);
      page.grow(3, 332);
      page.resized();

      expect(page.scrollY()).toBe(row.moves ? 1_250 : 1_582);
    } finally {
      release();
    }
  });
}

// The page's own keys are read by what each declares where it is bound, not as the letter they
// are: `s` focuses the Status, whose focus scrolls the page to the header, and a chord switches
// the tab; a digit writes the priority and moves nobody.
test("a key the page binds reads as its binding declares, and the same letter unbound as a letter", () => {
  expect({
    "a digit the page binds": whatItDoes(keydown("1")),
    "a letter the page binds": whatItDoes(keydown("s")),
    "a letter the page leaves alone": whatItDoes(keydown("q")),
    "the letter it binds, typed into a field": whatItDoes(keydown("s", {}, anEditor())),
  }).toEqual({
    "a digit the page binds": "moves nothing",
    "a letter the page binds": "moves the reader",
    "a letter the page leaves alone": "moves nothing",
    "the letter it binds, typed into a field": "moves nothing",
  });
});
