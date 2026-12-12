/** @stack real types into the live document over the plain-HTTP origin, and its two tabs share
 *  one background budget while the server delivers real corrections over /ws/live */
import { createComment, createIssue, createProject, getArtifactText, patchIssue } from "./api";
import {
  bob,
  openBudgetPage,
  seedBudgetScene,
  setPageHidden,
  settledBrowser,
} from "./background-read-fixture";
import {
  bucketClaims,
  budgetKeys,
  emptyBucket,
  recordBucketClaims,
} from "./background-read-storage";
import { connectedDot, documentEditor, typeAtEnd } from "./editor";
import { httpsTarget, plainHttpHost, plainHttpSkipReason } from "./plain-http-origin";
import { expect, type Page, test } from "./test";
import { asPlainHttpUser } from "./users";

// Runs only in the `chromium-plain-http` project (e2e/playwright.config.ts, e2e/plain-http-origin.ts):
// the page's origin is a plain-HTTP host name that is not loopback, so it is no secure context and
// `crypto.randomUUID` is undefined there. Block ids and Markdown bodies must mint without it.
const agent = {
  actor: { kind: "session" as const, id: "e2e-plain-http", origin: { tmux: "dispatch:1.9" } },
  as: "agent" as const,
};
const typed = "Typed on a plain-HTTP origin.";

test.skip(httpsTarget, plainHttpSkipReason);

// The default context is left signed out: this project's host name resolves only inside Chromium
// (its `--host-resolver-rules`), and the sign-in behind that option goes through
// `context.request`, which resolves names in Node and would answer ENOTFOUND (e2e/test.ts,
// e2e/users.ts). The rows below sign in through a page instead, with `asPlainHttpUser`.
test.use({ signedIn: false });

/** Each test checks its own origin once its page opens. On a secure origin `crypto.randomUUID`
 * exists and both tests pass with or without the fix, so a fixture that drifted there must fail
 * here, in any run, filtered to one test or not. */
async function expectPlainHttpOrigin(page: Page): Promise<void> {
  const url = new URL(page.url());
  expect(url.protocol).toBe("http:");
  expect(url.hostname).toBe(plainHttpHost);
  expect(await page.evaluate(() => window.isSecureContext)).toBe(false);
  expect(await page.evaluate(() => typeof navigator.locks)).toBe("undefined");
  expect(await page.evaluate(() => typeof crypto.randomUUID)).toBe("undefined");
  expect(await page.evaluate(() => typeof crypto.getRandomValues)).toBe("function");
  expect(await page.evaluate(() => crypto.getRandomValues(new Uint8Array(16)).byteLength)).toBe(16);
}

test("a document opens and takes a new paragraph with no page error", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue(
    { project: "CORE", spec: "## Plan\n\nShip it.\n", title: "Plain-HTTP document" },
    agent
  );
  const alice = await asPlainHttpUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
    await page.goto(`/issues/${issue.key}/spec`);
    await expectPlainHttpOrigin(page);
    await expect(documentEditor(page)).toContainText("Ship it.");
    await expect(connectedDot(page)).toHaveText("connected");

    await typeAtEnd(page, typed);
    // Its own paragraph: a failed Enter leaves the text appended to "Ship it." instead.
    await expect(documentEditor(page).locator("p", { hasText: typed })).toHaveText(typed);
    await expect
      .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
      .toContain(typed);
    expect(errors).toEqual([]);
  } finally {
    await alice.close();
  }
});

test("a comment body renders formatted rather than as literal Markdown", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Plain-HTTP comment" });
  await createComment(issue.key, { body: "A **formatted** comment." }, agent);
  const alice = await asPlainHttpUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await expectPlainHttpOrigin(page);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    await expect(turns.locator("strong", { hasText: "formatted" })).toBeVisible();
    await expect(turns.locator("[data-markdown-fallback]")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two real insecure-origin tabs race for tokens and receive real event corrections.
test("two tabs of a plain-HTTP origin share one budget record and both render their updates", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  const scene = await seedBudgetScene(12);
  const alice = await asPlainHttpUser(browser, "alice");
  try {
    const pages = [
      await openBudgetPage(alice, scene, recordBucketClaims),
      await openBudgetPage(alice, scene, recordBucketClaims),
    ];
    for (const { page } of pages) await expectPlainHttpOrigin(page);
    const initial = await emptyBucket(pages[0].page);
    // The transaction chain starts at the seeded empty record, not at a load's earlier polls.
    await Promise.all(
      pages.map(({ page }) =>
        page.evaluate(() => {
          Reflect.get(window, "budgetClaims").length = 0;
        })
      )
    );
    const began = initial.updatedAt;
    const from = pages.map(({ traffic }) => traffic.starts.length);
    await patchIssue(scene.source, { title: "Both insecure tabs receive this correction" }, bob);
    for (let at = 0; at < scene.targets.length; at += 4) {
      await Promise.all(
        scene.targets
          .slice(at, at + 4)
          .map((key) => patchIssue(key, { title: `Insecure update ${key}` }, bob))
      );
    }
    await expect
      .poll(() =>
        pages.reduce(
          (n, { traffic }, index) =>
            n +
            traffic.starts.slice(from[index]).filter((start) => start.purpose === "background")
              .length,
          0
        )
      )
      .toBeGreaterThanOrEqual(6);
    const elapsedMs = Date.now() - began;
    const starts = pages.flatMap(({ traffic }, index) =>
      traffic.starts.slice(from[index]).filter((start) => start.purpose === "background")
    );
    // Identity is checked over both loads too: IndexedDB promises safety and eventual progress,
    // not that each tab has already won a claim in this first six-start sample.
    const allStarts = pages.flatMap(({ traffic }) => traffic.starts);
    const browserIds = new Set(allStarts.map((start) => start.browser));
    const tabIds = new Set(allStarts.map((start) => start.tab));
    expect(browserIds.size).toBe(1);
    expect([...browserIds][0]).toMatch(/^[-A-Za-z0-9_]{1,256}$/);
    expect(tabIds.size).toBe(2);
    expect([...tabIds].every((id) => id !== undefined && /^[-A-Za-z0-9_]{1,256}$/.test(id))).toBe(
      true
    );
    // Empty at the fixture's epoch: at most one shared token per 570 ms, not one per tab.
    expect(starts.length).toBeLessThanOrEqual(Math.floor(elapsedMs / 570) + 1);
    for (const { page } of pages) {
      expect(await budgetKeys(page)).toEqual(["bucket"]);
      await expect(page.getByTestId("issue-header").getByRole("heading", { level: 1 })).toHaveText(
        "Both insecure tabs receive this correction",
        { timeout: 30_000 }
      );
    }
    // Stop new claims before taking two independent page snapshots. Otherwise one tab can
    // record a later read of a commit the other tab made just after its snapshot was taken.
    await Promise.all(
      pages.map(async ({ page, traffic }) => {
        await setPageHidden(page, true);
        await settledBrowser(traffic);
      })
    );
    const claims = (await Promise.all(pages.map(({ page }) => bucketClaims(page)))).flat();
    expect(claims.length).toBeGreaterThanOrEqual(6);
    const remaining = [...claims];
    let previous = initial;
    while (remaining.length > 0) {
      // Two serialized transactions can share a millisecond. A denied claim then writes the
      // same record it read, so timestamp sorting cannot order it before that record's grant.
      // Consume those no-op claims first, then follow the next read of the committed record.
      const unchanged = remaining.findIndex(
        (claim) =>
          claim.read.tokens === previous.tokens &&
          claim.read.updatedAt === previous.updatedAt &&
          claim.written.tokens === previous.tokens &&
          claim.written.updatedAt === previous.updatedAt
      );
      const next =
        unchanged >= 0
          ? unchanged
          : remaining.findIndex(
              (claim) =>
                claim.read.tokens === previous.tokens && claim.read.updatedAt === previous.updatedAt
            );
      expect(
        next,
        "each committed claim reads the previous tab's committed record"
      ).toBeGreaterThanOrEqual(0);
      const [claim] = remaining.splice(next, 1);
      expect(claim.written.tokens).toBeGreaterThanOrEqual(0);
      previous = claim.written;
    }
    console.log(
      `background-read-budget ${JSON.stringify({
        row: "plain HTTP",
        backgroundStarts: starts.length,
        browsers: browserIds.size,
        serializedClaims: claims.length,
        tabs: tabIds.size,
        elapsedMs,
        initialLoadReads: pages.map(
          ({ traffic }) =>
            traffic.starts.filter((start) => start.purpose === "initial" && start.method === "GET")
              .length
        ),
      })}`
    );
  } finally {
    await alice.close();
  }
});
