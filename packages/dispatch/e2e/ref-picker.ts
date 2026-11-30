import { expect, type Locator, type Page } from "@playwright/test";
import type { Artifact, SearchResult } from "../web/src/api/types";
import type { RefPickerKind } from "../web/src/features/refs/ref-picker";

/**
 * The reference picker, in every box that hosts it.
 *
 * One list behind the three doors `[[`, `@` and `#`, drawn by the shared text field
 * (`web/src/features/refs/RefPickerList.tsx`), by a document's body and by an agent's live
 * conversation (`features/agent-view/ReferenceTriggers.tsx`). Whichever host draws it, the list
 * is a `listbox` named `References`, with a flat list of `option` rows.
 *
 * Only the box the reader is writing in has a picker open, so a page has at most one.
 */

/** The picker's list, wherever it is open. */
export function refPicker(scope: Page | Locator): Locator {
  return scope.getByRole("listbox", { name: "References" });
}

/** The docked comment composer's own box, in the Conversation and wherever else one is docked:
 *  `Comment` as a substring reaches an `Edit comment` box too, and a turn part-way through a
 *  tab mounts a box of its own, so the box is taken by its exact name and the last of them. */
export function commentField(page: Page): Locator {
  return page.getByRole("textbox", { exact: true, name: "Comment" }).last();
}

/** The row types in the test fixtures. These are not headings in the picker. */
export const rowKinds: Record<RefPickerKind, string> = {
  agent: "Agents",
  ask: "Asks",
  "ask-part": "Ask parts",
  comment: "Comments",
  "comment-block": "Comment blocks",
  component: "Components",
  document: "Documents",
  "document-block": "Document blocks",
  issue: "Issues",
  message: "Messages",
  "message-block": "Message blocks",
  person: "People",
  role: "Roles",
};

export function pickerRows(list: Locator): Promise<string[]> {
  return list.evaluate(
    (node, names) =>
      [...node.querySelectorAll<HTMLElement>('[role="option"]')].map((option) => {
        const kind = option.dataset.refKind as RefPickerKind;
        return `${names[kind]}: ${option.querySelector("span span")?.textContent ?? ""}`;
      }),
    rowKinds
  );
}

/** The row the picker has highlighted, which Enter and Tab take. */
export function highlightedRow(list: Locator): Locator {
  return list.locator('[role="option"][aria-selected="true"]');
}

/** Press every arrow key and check the selected row, not just its position in the list. */
export async function expectPickerArrowWalk(field: Locator, count: number): Promise<void> {
  const list = refPicker(field.page());
  const rows = list.getByRole("option");
  await expect(rows).toHaveCount(count);
  const selectedInView = (index: number) =>
    rows.nth(index).evaluate((row) => {
      if (row.getAttribute("aria-selected") !== "true" || row.parentElement === null) return false;
      const visible = row.closest('[role="listbox"]')?.getBoundingClientRect();
      const active = row.getBoundingClientRect();
      return (
        visible !== undefined &&
        active.top >= visible.top - 1 &&
        active.bottom <= visible.bottom + 1
      );
    });
  await expect.poll(() => selectedInView(0)).toBe(true);
  for (let index = 1; index < count; index++) {
    await field.press("ArrowDown");
    await expect.poll(() => selectedInView(index)).toBe(true);
  }
  for (let index = count - 2; index >= 0; index--) {
    await field.press("ArrowUp");
    await expect.poll(() => selectedInView(index)).toBe(true);
  }
}

/** Opens a door in `field` by writing `text` into it, and waits for the list. The whole value is
 *  written, so a caller that needs the box's own text kept types it itself. */
export async function openRefPicker(field: Locator, text: string): Promise<Locator> {
  await field.fill(text);
  const list = refPicker(field.page());
  await expect(list).toBeVisible();
  return list;
}

/** Opens a door in an emptied `field`, so the rows a caller reads are drawn for `text`, never the
 *  rows the list still held for the text before it. */
export async function openFresh(field: Locator, text: string): Promise<Locator> {
  await field.fill("");
  await expect(refPicker(field.page())).toHaveCount(0);
  return openRefPicker(field, text);
}

/** Both paths a search reaches: the picker's request names its kinds, so it goes to the results
 *  route today, and a stub that held only one path would hold nothing on the other. */
export const SEARCH_ROUTE = /\/api\/v1\/search(?:\/results)?\?/;

/** Whether `url` searches `words` with the whole search, meaning as well as words. */
export function isMeaning(url: string, words: string): boolean {
  const query = new URL(url).searchParams;
  return query.get("q") === words && !query.has("keywords_only");
}

/** Whether `url` searches `words` with the keyword half alone (`keywords_only`). */
export function isKeywords(url: string, words: string): boolean {
  const query = new URL(url).searchParams;
  return query.get("q") === words && query.get("keywords_only") === "true";
}

/** What the search answers for a document of CORE, as the document's own row. */
export function documentHit(artifact: Pick<Artifact, "id" | "name" | "slug">): SearchResult {
  return {
    artifact: { name: artifact.name, slug: artifact.slug },
    href: `/projects/CORE/documents/${artifact.slug}`,
    id: artifact.id,
    kind: "document",
    owner: { kind: "document", name: artifact.name, project: "CORE", slug: artifact.slug },
    rank: 1,
    snippet: artifact.name,
  };
}

/** Writes `text` into `field` and takes the row named `option`, as a reader clicking it does.
 *  A row's accessible name is its words and the line under them, so a name another kind's row
 *  also holds - a role token and the session that holds it - is given as an anchored pattern. */
export async function pickReference(
  field: Locator,
  text: string,
  option: string | RegExp
): Promise<void> {
  const list = await openRefPicker(field, text);
  await list.getByRole("option", { name: option }).first().click();
}
