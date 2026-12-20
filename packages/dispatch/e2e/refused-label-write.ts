import { patchIssue } from "./api";
import { holdFirstRequest } from "./editor";
import type { DispatchProcess } from "./harness-processes";
import { keptEntry, pendingWrites, watchAnswers, watchWrites } from "./keyed-writes";
import { navigateInApp } from "./sends";
import { expect, type Page } from "./test";

/** Holds a label save until Bob has closed the issue, so Dispatch refuses the save. The label
 *  write is kept and shown with Retry: it is not inline, and ISSUE_CLOSED is not a conflict that
 *  only the reader can settle (`CONFLICT_CODES`). The returned `saves` keeps recording attempts. */
export async function refuseLabelSave(
  page: Page,
  issue: { key: string; title: string },
  options: { process?: DispatchProcess } = {}
) {
  const path = `/api/v1/issues/${issue.key}`;
  const label = "kept-through-retire";
  const saves = watchWrites(page, "PATCH", path);
  // The page-side reader (`watchAnswers`), not the route's: the held save, released by the hold
  // below with `fallback`, reached the route reader in Chromium, but in WebKit it listed no answer
  // in 15 s (live-socket.e2e.ts's retired-build row, @webkit).
  const answers = watchAnswers(page, "PATCH", path);
  const { held } = await holdFirstRequest(page, new RegExp(`${path}$`), { method: "PATCH" });
  await navigateInApp(page, `/issues/${issue.key}`);
  await expect(page.getByRole("heading", { level: 1, name: issue.title })).toBeVisible();
  const editLabels = page.getByRole("button", { name: "Edit labels" });
  await editLabels.click();
  const labelSearch = page.getByRole("combobox", { name: "Search or create label" });
  await labelSearch.fill(label);
  await expect(page.getByRole("option", { name: `Create "${label}"` })).toBeVisible();
  await labelSearch.press("Enter");
  await editLabels.click();
  const request = await held;
  await patchIssue(issue.key, { status: "done" }, { ...options, login: "bob" });
  await request.fallback();
  await expect
    .poll(() => answers)
    .toEqual([expect.objectContaining({ code: "ISSUE_CLOSED", status: 409 })]);
  expect(saves).toEqual([
    { input: expect.objectContaining({ labels: [label] }), key: expect.any(String) },
  ]);
  const refusedKey = saves[0]?.key;
  if (refusedKey === undefined) throw new Error("The refused label save sent no key");
  const refusedName = `dispatch.write:${refusedKey}`;
  await expect
    .poll(() => keptEntry(page, refusedName))
    .toMatchObject({
      key: refusedKey,
      presentation: "indicator",
      state: { refusal: { code: "ISSUE_CLOSED", kind: "api", status: 409 }, status: "refused" },
    });
  const indicator = pendingWrites(page);
  await expect(indicator).toContainText(`Not saved: Labels of ${issue.key}`);
  await expect(indicator.getByRole("button", { exact: true, name: "Retry" })).toBeVisible();
  return { refusedKey, refusedName, saves };
}
