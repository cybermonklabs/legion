import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { withoutComments } from "../../theme/css-source";
import { ISSUE_PAGE_DRAWN_ATTRIBUTE } from "./issue-page-drawn";

const styles = withoutComments(
  readFileSync(join(import.meta.dir, "..", "..", "styles.css"), "utf8")
);

// A rule that reaches past the new page's own element to the document reads the attribute the page
// sets on the document element while it is drawn, and no rule searches the document for the
// page's element from `html`: under `html:has()`, each change under the document, a keystroke in
// a writing box among them, has the browser search the whole document again.
test("the rules on the whole document read the new page's document attribute, and none searches from html with :has()", () => {
  expect(styles.match(/html:has\(/g) ?? []).toEqual([]);
  expect(styles).toContain(`html[${ISSUE_PAGE_DRAWN_ATTRIBUTE}]`);
});
