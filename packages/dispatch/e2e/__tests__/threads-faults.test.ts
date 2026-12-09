import { expect, test } from "bun:test";

import { rowsOfListing, titleSeparator } from "../configurations";
import { R1_FAULT_COUNTS, R1_FAULT_TOTAL, R1_FAULTS, R1_WIDTHS } from "../threads-faults";
import { rowLimit } from "./bounded-subprocess";
import { listing, retained } from "./playwright-listing";

/**
 * The inventory row "every fault of R1 has its row" of Threads' reviewed design
 * (dispatch://INFRA-6935, plan v21 line 92), whose claim needs no browser, so it stands here
 * rather than among the browser rows of `e2e/threads-design.e2e.ts` (`e2e/no-browser-rows.ts`).
 * It reads `e2e/threads-faults.ts`, the record's 244 faults as data, and fails for an entry with
 * neither the titles of the rows that prove it answered nor a reason no layout of this part can
 * fix it, for a row title no test of the suite has, and for a count of faults at a width other
 * than the record's.
 *
 * The suite's titles are the rows Playwright itself lists, as `reading-walk.test.ts` reads them,
 * not titles read out of the specs' text: a title in a comment declares no row, and a row marked
 * `test.fixme` or `test.skip` declares one Playwright never runs. A test has a title where its own
 * title or the title of a `describe` that holds it is that title, since a row with one case per
 * width is a `describe` of that title.
 */

/** Every title a row Playwright runs carries, its own and each of its `describe` blocks'. */
const suiteTitles = retained(
  listing(import.meta.url, "e2e/playwright.config.ts", {}).then(
    (report) =>
      new Set(
        rowsOfListing(report)
          .filter((row) => row.expectedStatus !== "skipped")
          .flatMap((row) => row.title.split(titleSeparator))
      )
  )
);

test(
  "every fault of R1 has its row",
  async () => {
    const titles = await suiteTitles;
    // A listing that read no row would leave every title below unheld for a reason the rule
    // does not name.
    expect(titles.size, "the listing reads the suite's rows").toBeGreaterThan(0);
    const unanswered = R1_FAULTS.filter(
      (fault) =>
        (fault.rows === undefined || fault.rows.length === 0) && (fault.reason ?? "") === ""
    ).map((fault) => `${fault.width} px fault ${fault.number}: neither rows nor a reason`);
    const missing = new Map<string, number>();
    for (const fault of R1_FAULTS) {
      for (const title of fault.rows ?? []) {
        if (!titles.has(title)) missing.set(title, (missing.get(title) ?? 0) + 1);
      }
    }
    const unheld = [...missing].map(
      ([title, faults]) => `no test of the suite is titled "${title}" (${faults} faults name it)`
    );
    const counts = R1_WIDTHS.flatMap((width) => {
      const count = R1_FAULTS.filter((fault) => fault.width === width).length;
      return count === R1_FAULT_COUNTS[width]
        ? []
        : [`${width} px holds ${count} faults, where the record counts ${R1_FAULT_COUNTS[width]}`];
    });
    const total =
      R1_FAULTS.length === R1_FAULT_TOTAL
        ? []
        : [`the list holds ${R1_FAULTS.length} faults, where the record counts ${R1_FAULT_TOTAL}`];
    expect([...unanswered, ...unheld, ...counts, ...total]).toEqual([]);
  },
  rowLimit("listing")
);
