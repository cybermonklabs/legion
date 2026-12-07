import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { buildDispatchReference, referenceRouteFromHref } from "./routes";

/** A dashboard URL of this Dispatch, as a path under its origin, and the `dispatch://` reference
 *  the page asks the names read for where a text cites it; null where the page names nothing in
 *  text. */
interface DashboardReferenceRow {
  readonly href: string;
  readonly reference: string | null;
}

const SERVER = "https://dispatch.test";

/** The one table of those references, read from where the server's tests read it
 *  (`TestDashboardReferenceMatchesTheSharedTable` in `text/refs_href_test.go`): the server answers
 *  a cited member under `text.DashboardReference`'s form, and the page asks for it under this
 *  one, so a URL the two write differently is asked for twice. */
const DASHBOARD_REFERENCE_ROWS: readonly DashboardReferenceRow[] = JSON.parse(
  readFileSync(
    fileURLToPath(
      new URL(
        "../../../../../envoy/internal/dispatch/text/testdata/dashboard-references.json",
        import.meta.url
      )
    ),
    "utf8"
  )
);

test("the server's dashboard reference table has rows", () => {
  expect(DASHBOARD_REFERENCE_ROWS.length).toBeGreaterThan(0);
});

test.each(DASHBOARD_REFERENCE_ROWS.map((row) => [row.href, row.reference] as const))(
  "%s is asked for as %p",
  (href, reference) => {
    const route = referenceRouteFromHref(`${SERVER}${href}`, [SERVER]);
    expect(route === undefined ? null : buildDispatchReference(route)).toBe(reference);
  }
);
