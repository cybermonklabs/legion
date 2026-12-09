import { expect, test } from "bun:test";

import {
  defaultListAddress,
  type ListAddress,
  listPageParameters,
} from "../../web/src/features/issues-list/list-declaration";
import type { IssueListV2Item } from "../api";
import {
  isPageReadOf,
  listIdentity,
  nextPosition,
  type PageLink,
  placeOf,
} from "../issues-list-seed";

// The browser rows of the Issues list name each read of a page by its place in the list's chain
// of pages (`issues-list-seed.ts`): the list reads its first page from the start and each later
// page after the position of the next-to-last row it holds before it, so a read's place is read
// off the answered read its position leads from. These rows hold that reading without a browser.

/** The URL of the list's read of `parameters`, as the page sends it. */
function readUrl(parameters: readonly (readonly [string, string])[]): URL {
  const url = new URL("http://127.0.0.1/api/v2/issues");
  for (const [name, value] of parameters) url.searchParams.append(name, value);
  return url;
}

/** A row of an answer, with the fields a position is written from. */
function row(key: string, rank: string, created: string): IssueListV2Item {
  return {
    created_at: created,
    key,
    rank,
    resolved_priority: 2,
    status: "todo",
    updated_at: "2026-12-09T08:30:00.654321Z",
  } as IssueListV2Item;
}

/** The view all by last update, grouped by project. */
const GROUPED: ListAddress = { ...defaultListAddress, group: "project", sort: "-updated" };

test("a read from the start is place 0 and each later read follows the read its position leads from", () => {
  const links: PageLink[] = [
    { after: undefined, list: "L", next: "p98" },
    { after: "p98", list: "L", next: "p198" },
    { after: "p198", list: "L", next: "p298" },
    { after: "p298", list: "L" },
  ];
  expect(links.map((_link, at) => placeOf(links, at))).toEqual([0, 1, 2, 3]);
});

test("a later read that no answered read of its own list leads to has no place", () => {
  const links: PageLink[] = [
    { after: undefined, list: "L" },
    { after: undefined, list: "M", next: "p98" },
    { after: "p98", list: "L" },
  ];
  expect(placeOf(links, 2)).toBeUndefined();
});

test("the newest read before a later read decides its place, and no read after it does", () => {
  const links: PageLink[] = [
    { after: undefined, list: "L", next: "p98" },
    { after: "p98", list: "L", next: "x" },
    // A refresh of the first page whose next-to-last row is now the old second page's.
    { after: undefined, list: "L", next: "x" },
    { after: "x", list: "L" },
    { after: "p98", list: "L", next: "y" },
  ];
  expect(placeOf(links, 3), "the refreshed first page leads to x").toBe(1);
  expect(placeOf(links, 1), "a read after it decides nothing").toBe(1);
});

test("a later page's read names its first page's list, and an offset or another bound another", () => {
  const first = readUrl(listPageParameters(defaultListAddress, 0));
  const later = readUrl(listPageParameters(defaultListAddress, 1, "r,2026-12-01T10:00:00Z,A-1"));
  expect(later.searchParams.get("limit"), "a later page reads its overlap row too").toBe("101");
  expect(listIdentity(later)).toBe(listIdentity(first));
  const byOffset = new URL(first);
  byOffset.searchParams.set("offset", "100");
  expect(listIdentity(byOffset)).not.toBe(listIdentity(first));
  const wider = new URL(first);
  wider.searchParams.set("limit", "250");
  expect(listIdentity(wider)).not.toBe(listIdentity(first));
});

test("isPageReadOf takes only the reads the list at an address sends", () => {
  const position = "ALPHA,2026-12-09T08:30:00Z,ALPHA-3";
  const first = readUrl(listPageParameters(GROUPED, 0));
  const later = readUrl(listPageParameters(GROUPED, 1, position));
  expect(isPageReadOf(first, GROUPED)).toBe(true);
  expect(isPageReadOf(later, GROUPED)).toBe(true);
  expect(isPageReadOf(first, defaultListAddress), "another order").toBe(false);
  const byOffset = new URL(first);
  byOffset.searchParams.set("offset", "100");
  expect(isPageReadOf(byOffset, GROUPED), "no page read sends an offset").toBe(false);
  const short = new URL(first);
  short.searchParams.set("after", position);
  expect(isPageReadOf(short, GROUPED), "a read after a position asks a row more").toBe(false);
  const twice = new URL(later);
  twice.searchParams.append("after", position);
  expect(isPageReadOf(twice, GROUPED), "a read names one position").toBe(false);
});

test("nextPosition is the position of the answer's next-to-last row, in the read's own order", () => {
  const items = [
    row("ALPHA-1", "a", "2026-12-01T10:00:00.123456Z"),
    row("BRAVO-2", "b", "2026-12-02T10:00:00.123456Z"),
    row("ALPHA-3", "c", "2026-12-03T10:00:00.123456Z"),
  ];
  const board = readUrl(listPageParameters(defaultListAddress, 0));
  expect(nextPosition(board, items)).toBe("b,2026-12-02T10:00:00.123456Z,BRAVO-2");
  const grouped = readUrl(listPageParameters(GROUPED, 0));
  expect(nextPosition(grouped, items)).toBe("BRAVO,2026-12-09T08:30:00.654321Z,BRAVO-2");
  expect(nextPosition(board, items.slice(0, 1)), "one row leads to no position").toBeUndefined();
});
