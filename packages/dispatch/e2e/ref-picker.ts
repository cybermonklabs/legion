import type { Artifact } from "@legion/contracts";
import type { SearchResult } from "@legion/contracts/dispatch-api-v2";
import { expect, type Locator, type Page } from "@playwright/test";
import type { RefPickerRow } from "../web/src/features/refs/ref-picker";
import { searchPath } from "./search";

export function refPicker(scope: Page | Locator): Locator {
  return scope.getByRole("listbox", { name: "References" });
}

export function commentField(page: Page): Locator {
  return page.getByRole("textbox", { exact: true, name: "Comment" }).last();
}

export const rowKinds: Record<RefPickerRow["kind"], string> = {
  agent: "Agents",
  ask: "Asks",
  "ask-part": "Ask parts",
  check: "Checks",
  comment: "Comments",
  "comment-block": "Comment blocks",
  component: "Components",
  date: "Dates",
  document: "Documents",
  "document-block": "Document blocks",
  issue: "Issues",
  message: "Messages",
  "message-block": "Message blocks",
  person: "People",
  requirement: "Requirements",
  role: "Roles",
};

export function pickerRows(list: Locator): Promise<string[]> {
  return list.evaluate(
    (node, names) =>
      [...node.querySelectorAll<HTMLElement>('[role="option"]')].map((option) => {
        const kind = option.dataset.refKind as RefPickerRow["kind"];
        return `${names[kind]}: ${option.querySelector("span span")?.textContent ?? ""}`;
      }),
    rowKinds
  );
}

export function highlightedRow(list: Locator): Locator {
  return list.locator('[role="option"][aria-selected="true"]');
}

export function hiddenParts(list: Locator): Promise<string[]> {
  return list.evaluate((node) => {
    const { bottom, left, right, top } = node.getBoundingClientRect();
    const inset = 6;
    const parts = {
      foot: bottom - inset,
      head: top + inset,
      middle: (top + bottom) / 2,
    };
    return Object.entries(parts)
      .filter(([, y]) =>
        [left + inset, (left + right) / 2, right - inset].some(
          (x) => !node.contains(document.elementFromPoint(x, y))
        )
      )
      .map(([part]) => part);
  });
}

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

export async function openRefPicker(field: Locator, text: string): Promise<Locator> {
  await field.fill(text);
  const list = refPicker(field.page());
  await expect(list).toBeVisible();
  return list;
}

export async function openFresh(field: Locator, text: string): Promise<Locator> {
  await field.fill("");
  await expect(refPicker(field.page())).toHaveCount(0);
  return openRefPicker(field, text);
}

export function isMeaning(url: string, words: string): boolean {
  const asked = new URL(url);
  return (
    searchPath(asked) &&
    asked.searchParams.get("q") === words &&
    !asked.searchParams.has("keywords_only")
  );
}

export function isKeywords(url: string, words: string): boolean {
  const asked = new URL(url);
  return (
    searchPath(asked) &&
    asked.searchParams.get("q") === words &&
    asked.searchParams.get("keywords_only") === "true"
  );
}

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

export async function pickReference(
  field: Locator,
  text: string,
  option: string | RegExp
): Promise<void> {
  const list = await openRefPicker(field, text);
  await list.getByRole("option", { name: option }).first().click();
}
