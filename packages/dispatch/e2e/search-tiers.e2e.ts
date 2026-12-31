/** @stack real its claim is the number of embeddings the server asks the fake embedder for, counted
 *  on the server's own calls */
import { LIVE_SOCKET_SILENT_MS } from "../web/src/api/live-socket";
import {
  KEYSTROKE_DEBOUNCE_MS,
  MEANING_PAUSE_MS,
} from "../web/src/features/search/useTieredSearch";
import { createIssue, createProject, search as searchByApi } from "./api";
import { forgetEmbedCalls, queryEmbeddings, setEmbedMarkers } from "./fake-embedder-helpers";
import { holdRequests, untilRoutesSeeRequests } from "./held-press";
import { modKey } from "./keyboard-palette";
import { pauseClock } from "./page-clock";
import { searchable, searchPath } from "./search";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const query = "quasar";
const meaningGroup = [query, "octant"];
const MOST_KEYS_PER_CHANGE = 2;
const SHORTEST_SEARCH = 2;
const LETTER_MS = Math.floor((KEYSTROKE_DEBOUNCE_MS - 1) / MOST_KEYS_PER_CHANGE);
const CLOCK_LEAD_MS = LIVE_SOCKET_SILENT_MS / 2;

interface TiersFixture {
  readonly sightings: string;
  readonly brightness: string;
  readonly octant: string;
}

async function seedTiersFixture(): Promise<TiersFixture> {
  await createProject({ key: "CORE", name: "Core" });
  const octant = await createIssue({ project: "CORE", title: "Octant calibration" });
  const sightings = await createIssue({ project: "CORE", title: "Quasar sightings log" });
  const brightness = await createIssue({ project: "CORE", title: "Quasar brightness notes" });
  await searchable(query, "issue", sightings.key);
  await searchable(query, "issue", brightness.key);
  return { brightness: brightness.key, octant: octant.key, sightings: sightings.key };
}

async function openBarOnFixture(page: Page, fixture: TiersFixture): Promise<void> {
  await expect
    .poll(
      async () =>
        ((await searchByApi(query)).items ?? []).map((hit) =>
          hit.owner.kind === "issue" ? hit.owner.key : ""
        ),
      { timeout: 60_000 }
    )
    .toContain(fixture.octant);
  await forgetEmbedCalls();
  await page.clock.install();
  await page.goto("/");
  await expect(page.getByRole("button", { name: /^search/i })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  await expect(page.getByRole("combobox", { name: "Search" })).toBeFocused();
}

async function typeOnHeldClock(
  page: Page,
  box: Locator,
  words: string,
  meaningSearches: () => number
): Promise<void> {
  expect(
    MEANING_PAUSE_MS,
    "the pause must be longer than the time between two letters"
  ).toBeGreaterThan(LETTER_MS);
  await pauseClock(page, CLOCK_LEAD_MS);
  for (const letter of words) {
    await box.pressSequentially(letter);
    await page.clock.runFor(LETTER_MS);
  }
  await page.clock.runFor(MEANING_PAUSE_MS - LETTER_MS - 1);
  await untilRoutesSeeRequests(page);
  expect(meaningSearches(), "a search by meaning went out before the pause was over").toBe(0);
  expect(await queryEmbeddings()).toEqual({});
  await page.clock.resume();
}

// SLOW(>=2s): three seeded issues, the wait for the queue to embed them, and the two searches
test("keystrokes embed nothing, and a pause embeds once and lists the hit words alone never find", async ({
  browser,
}, testInfo) => {
  await setEmbedMarkers([meaningGroup]);
  const fixture = await seedTiersFixture();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openBarOnFixture(page, fixture);
    const dialog = page.getByRole("dialog", { name: "Search" });
    const box = page.getByRole("combobox", { name: "Search" });
    const options = dialog.getByRole("option");

    const meaning = await holdRequests(
      page,
      "GET",
      /\/api\/v2\/search-results(?:\?|$)/,
      (request) => {
        const asked = new URL(request.url());
        return (
          searchPath(asked) &&
          asked.searchParams.get("q") === query &&
          asked.searchParams.get("keywords_only") !== "true"
        );
      }
    );
    let highlighted: string | null;
    try {
      await typeOnHeldClock(page, box, query, meaning.count);
      await expect.poll(meaning.count).toBe(1);
      await expect(options).toHaveCount(2);
      await testInfo.attach("keyword option identities", {
        body: JSON.stringify({
          optionIds: await options.evaluateAll((all) => all.map((option) => option.id)),
          query,
        }),
        contentType: "application/json",
      });
      highlighted = await box.getAttribute("aria-activedescendant");
      expect(highlighted).toMatch(/^search-option-issue-/);
    } finally {
      await meaning.release();
    }

    await expect.poll(queryEmbeddings).toEqual({ [query]: 1 });
    await expect(options).toHaveCount(3);
    await expect(page.locator(`#search-option-issue-${fixture.octant}`)).toBeVisible();

    expect(await box.getAttribute("aria-activedescendant")).toBe(highlighted);
    await box.press("Enter");
    const opened = (highlighted ?? "").replace("search-option-issue-", "");
    await expect(page).toHaveURL(new RegExp(`/issues/${opened}$`));
    expect([fixture.sightings, fixture.brightness]).toContain(opened);
    expect(await queryEmbeddings()).toEqual({ [query]: 1 });
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the same fixture, and a longer query typed a letter at a time.
test("a query typed faster than the pause embeds once however many letters it has", async ({
  browser,
}, testInfo) => {
  await setEmbedMarkers([meaningGroup]);
  const fixture = await seedTiersFixture();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openBarOnFixture(page, fixture);
    const dialog = page.getByRole("dialog", { name: "Search" });
    const box = page.getByRole("combobox", { name: "Search" });

    const typed = `${query} sightings`;
    expect(
      (typed.length - SHORTEST_SEARCH) * LETTER_MS,
      "typing the query must take longer than the pause"
    ).toBeGreaterThan(MEANING_PAUSE_MS);
    const meaning = await holdRequests(
      page,
      "GET",
      /\/api\/v2\/search-results(?:\?|$)/,
      (request) => {
        const asked = new URL(request.url());
        return (
          searchPath(asked) &&
          asked.searchParams.get("q") === typed &&
          asked.searchParams.get("keywords_only") !== "true"
        );
      }
    );
    try {
      await typeOnHeldClock(page, box, typed, meaning.count);
      await expect.poll(meaning.count).toBe(1);
      await expect(dialog.getByRole("option")).toHaveCount(2);
      await testInfo.attach("keyword option identities", {
        body: JSON.stringify({
          optionIds: await dialog
            .getByRole("option")
            .evaluateAll((all) => all.map((option) => option.id)),
          query: typed,
        }),
        contentType: "application/json",
      });
      await expect(dialog.getByRole("option").first()).toHaveAttribute(
        "id",
        `search-option-issue-${fixture.sightings}`
      );
    } finally {
      await meaning.release();
    }

    await expect.poll(queryEmbeddings).toEqual({ [typed]: 1 });
    await expect(dialog.getByRole("option")).toHaveCount(3);
    await expect(page.locator(`#search-option-issue-${fixture.sightings}`)).toBeVisible();
    expect(await queryEmbeddings()).toEqual({ [typed]: 1 });
  } finally {
    await context.close();
  }
});
