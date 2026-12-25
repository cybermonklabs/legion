/** @stack real its claim is the number of embeddings the server asks the fake embedder for, counted
 *  on the server's own calls */
import { createIssue, createProject, search as searchByApi } from "./api";
import { embeddedQueries, forgetEmbedCalls, setEmbedMarkers } from "./fake-embedder-helpers";
import { modKey } from "./keyboard-palette";
import { searchable } from "./search";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const query = "quasar";
const meaningGroup = [query, "octant"];

interface TiersFixture {
  readonly sightings: string;
  readonly brightness: string;
  readonly octant: string;
}

async function seedTiersFixture(): Promise<TiersFixture> {
  await createProject({ key: "CORE", name: "Core" });
  const sightings = await createIssue({ project: "CORE", title: "Quasar sightings log" });
  const brightness = await createIssue({ project: "CORE", title: "Quasar brightness notes" });
  const octant = await createIssue({ project: "CORE", title: "Octant calibration" });
  await searchable(query, "issue", sightings.key);
  await searchable(query, "issue", brightness.key);
  return { brightness: brightness.key, octant: octant.key, sightings: sightings.key };
}

async function openBarOnFixture(page: Page, fixture: TiersFixture): Promise<void> {
  await expect
    .poll(
      async () =>
        ((await searchByApi(query)).results ?? []).map((hit) =>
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
  await page.clock.pauseAt(Date.now() + 60_000);
}

async function typeWithoutMeaning(
  page: Page,
  box: Locator,
  options: Locator,
  words: string
): Promise<void> {
  for (const letter of words) {
    await box.pressSequentially(letter);
    await page.clock.runFor(25);
  }
  const [keyword] = await Promise.all([
    page.waitForResponse((response) => {
      const url = new URL(response.url());
      return (
        url.pathname === "/api/v1/search/results" &&
        url.searchParams.get("q") === words &&
        url.searchParams.get("keywords_only") === "true"
      );
    }),
    page.clock.runFor(150),
  ]);
  await keyword.finished();
  // Advance just enough for rendering after the real keyword response, without
  // spending the pause that starts the meaning request.
  await expect
    .poll(
      async () => {
        await page.clock.runFor(1);
        return options.count();
      },
      { intervals: [100] }
    )
    .toBe(2);
  expect(await embeddedQueries()).toEqual([]);
}

async function expectMeaningAfterPause(page: Page, words: string): Promise<void> {
  await page.clock.runFor(500);
  await page.clock.resume();
  await expect.poll(embeddedQueries).toEqual([words]);
}

// SLOW(>=2s): three seeded issues, the wait for the queue to embed them, and the two searches
test("keystrokes embed nothing, and a pause embeds once and lists the hit words alone never find", async ({
  browser,
}) => {
  await setEmbedMarkers([meaningGroup]);
  const fixture = await seedTiersFixture();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openBarOnFixture(page, fixture);
    const dialog = page.getByRole("dialog", { name: "Search" });
    const box = page.getByRole("combobox", { name: "Search" });
    const options = dialog.getByRole("option");

    await typeWithoutMeaning(page, box, options, query);
    const highlighted = await box.getAttribute("aria-activedescendant");
    expect(highlighted).toMatch(/^search-option-issue-/);

    await expectMeaningAfterPause(page, query);
    await expect(options).toHaveCount(3);
    await expect(page.locator(`#search-option-issue-${fixture.octant}`)).toBeVisible();

    expect(await box.getAttribute("aria-activedescendant")).toBe(highlighted);
    await box.press("Enter");
    const opened = (highlighted ?? "").replace("search-option-issue-", "");
    await expect(page).toHaveURL(new RegExp(`/issues/${opened}$`));
    expect([fixture.sightings, fixture.brightness]).toContain(opened);
    expect(await embeddedQueries()).toEqual([query]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the same fixture, and a longer query typed a letter at a time.
test("a query typed faster than the pause embeds once however many letters it has", async ({
  browser,
}) => {
  await setEmbedMarkers([meaningGroup]);
  const fixture = await seedTiersFixture();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openBarOnFixture(page, fixture);
    const dialog = page.getByRole("dialog", { name: "Search" });
    const box = page.getByRole("combobox", { name: "Search" });
    const options = dialog.getByRole("option");

    const typed = `${query} sightings`;
    await typeWithoutMeaning(page, box, options, typed);
    await expect(options.first()).toHaveAttribute("id", `search-option-issue-${fixture.sightings}`);

    await expectMeaningAfterPause(page, typed);
    await expect(page.locator(`#search-option-issue-${fixture.sightings}`)).toBeVisible();
    expect(await embeddedQueries()).toEqual([typed]);
  } finally {
    await context.close();
  }
});
