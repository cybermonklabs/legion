/** @stack real the server answers a whole delete of an issue file; once the page is back on the
 *  owner's list, that list never draws the deleted file, whether the list read after the delete
 *  is slow or a read of the list begun before the delete lands after it */
import { expect, type Page, test } from "@playwright/test";

import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";

import { createIssue, createProject } from "./api";
import { header, openConfirmation, uploadPdf } from "./file-delete-helpers";
import { resetDatabase } from "./seed";
import { signIn } from "./users";

test.beforeEach(async ({ context }) => {
  await resetDatabase();
  await signIn(context, "alice");
});

// A row's route callbacks can still be holding a read when the row ends: each row's routes go with
// it, and a callback still running then is not reported into the next row.
test.afterEach(async ({ page }) => {
  await page.unrouteAll({ behavior: "ignoreErrors" });
});

/** One read of the owner's list the page sent: when the row's route began it and, once its answer
 *  reached the page, when that was. */
type ListRead = { began: number; landed?: number };

/** From the moment the page is back on the owner's list, `listPage`, samples it every 100 ms until
 *  a read of the list begun after the delete has landed, and 500 ms more; then expects that such a
 *  read landed and that no sample drew the deleted file's row, `slug`. `reads` are the row's reads
 *  of the list, and `deleteAnswered` says when the delete's answer reached the page, once it has. */
async function expectListNeverDrawsDeleted(
  page: Page,
  listPage: string,
  slug: string,
  reads: readonly ListRead[],
  deleteAnswered: () => number | undefined
): Promise<void> {
  const row = page.getByTestId(`artifact-${slug}`);
  const samples: string[] = [];
  const fresh = () =>
    reads.find((read) => {
      const answered = deleteAnswered();
      return answered !== undefined && read.began >= answered;
    });
  for (let i = 0; i < 100; i++) {
    const landed = fresh()?.landed;
    if (new URL(page.url()).pathname === listPage) {
      samples.push(
        `${i * 100}ms deleted row ${await row.count()} read after the delete landed ${landed !== undefined}`
      );
    }
    if (landed !== undefined && Date.now() > landed + 500) break;
    // The list is sampled every 100 ms, so a draw of the deleted row is seen, which a read held
    // 3 s would keep on the page that long.
    await page.waitForTimeout(100);
  }
  const trace = samples.join("\n");
  expect(
    fresh()?.landed,
    `no read of the owner's list began after the delete and landed:\n${trace}`
  ).toBeDefined();
  expect(
    samples.filter((sample) => / deleted row [1-9]/u.test(sample)),
    `the owner's list drew the deleted file:\n${trace}`
  ).toEqual([]);
}

// SLOW(>=2s): each read of the owner's list after the delete is held 3 s, so a list the page drew
// from a read before the delete would stay on the page that long.
test("after a whole delete the owner's list never draws the deleted file, while the list read after the delete is slow", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const first = await uploadPdf(issue.key, "report.pdf", "one");
  await uploadPdf(issue.key, "report.pdf", "two");
  const { name, slug } = first.artifact;
  const listPage = `/issues/${issue.key}/artifacts`;

  // Each read of the owner's list after the delete's answer is held 3 s at the browser, as a slow
  // network would hold it; the reads before the delete pass.
  const reads: ListRead[] = [];
  let deleteAnswered: number | undefined;
  await page.route(`**/api/v1/issues/${issue.key}/artifacts*`, async (route) => {
    if (route.request().method() !== "GET") return route.continue();
    const read: ListRead = { began: Date.now() };
    reads.push(read);
    if (deleteAnswered !== undefined) await new Promise((resolve) => setTimeout(resolve, 3_000));
    const response = await route.fetch();
    await route.fulfill({ response });
    read.landed = Date.now();
  });
  page.on("response", (response) => {
    if (response.request().method() === "DELETE" && response.status() === 204)
      deleteAnswered = Date.now();
  });

  // A person reaches the file through the owner's list, which the page then holds from before the
  // delete: the Artifacts tab, then the file's row.
  await page.goto(listPage);
  await expect(page.getByTestId(`artifact-${slug}`)).toBeVisible();
  await page.getByTestId(`artifact-${slug}`).getByRole("link", { name }).first().click();
  await expect(header(page).getByRole("heading", { name })).toBeVisible();

  const dialog = await openConfirmation(page, "Delete", `Delete ${name}?`);
  await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
  await expect(page).toHaveURL(listPage);

  await expectListNeverDrawsDeleted(page, listPage, slug, reads, () => deleteAnswered);
});

// SLOW(>=2s): a read of the owner's list begun before the delete is held until the page is back
// on that list, and the read after the delete is held 3 s.
test("after a whole delete the owner's list never draws the deleted file from a list read begun before the delete that lands after it", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const first = await uploadPdf(issue.key, "report.pdf", "one");
  await uploadPdf(issue.key, "report.pdf", "two");
  const { name, slug } = first.artifact;
  const listPage = `/issues/${issue.key}/artifacts`;

  // "pass" lets a read through; "hold" answers the next read from the server at once and keeps
  // that answer, from before the delete, at the browser until the test releases it; "slow" holds a
  // read 3 s.
  let mode: "pass" | "hold" | "slow" = "pass";
  let release: () => void = () => {};
  const released = new Promise<void>((resolve) => {
    release = resolve;
  });
  let heldBegan: () => void = () => {};
  const held = new Promise<void>((resolve) => {
    heldBegan = resolve;
  });
  const reads: ListRead[] = [];
  let deleteAnswered: number | undefined;
  await page.route(`**/api/v1/issues/${issue.key}/artifacts*`, async (route) => {
    if (route.request().method() !== "GET") return route.continue();
    const read: ListRead = { began: Date.now() };
    reads.push(read);
    if (mode === "hold") {
      mode = "pass";
      const response = await route.fetch();
      heldBegan();
      await released;
      await route.fulfill({ response }).catch(() => undefined);
      read.landed = Date.now();
      return;
    }
    if (mode === "slow") await new Promise((resolve) => setTimeout(resolve, 3_000));
    const response = await route.fetch();
    await route.fulfill({ response }).catch(() => undefined);
    read.landed = Date.now();
  });
  page.on("response", (response) => {
    if (response.request().method() === "DELETE" && response.status() === 204) {
      deleteAnswered = Date.now();
      mode = "slow";
    }
  });

  // The owner's list is on the page; another file's upload announces itself, and the page reads
  // the list again: that read, answered before the delete, is held at the browser.
  await page.goto(listPage);
  await expect(page.getByTestId(`artifact-${slug}`)).toBeVisible();
  // Past the refresh scheduler's interval from the list's first fetch (`MIN_REFETCH_INTERVAL_MS`),
  // with 200 ms to spare, so the refresh the upload asks for reads the list at once.
  await page.waitForTimeout(MIN_REFETCH_INTERVAL_MS + 200);
  mode = "hold";
  await uploadPdf(issue.key, "other.pdf", "other");
  await held;
  // With that read out, the person opens the file and deletes it.
  await page.getByTestId(`artifact-${slug}`).getByRole("link", { name }).first().click();
  await expect(header(page).getByRole("heading", { name })).toBeVisible();
  const dialog = await openConfirmation(page, "Delete", `Delete ${name}?`);
  await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
  await expect(page).toHaveURL(listPage);
  // Back on the owner's list, the read from before the delete lands.
  release();

  await expectListNeverDrawsDeleted(page, listPage, slug, reads, () => deleteAnswered);
});
