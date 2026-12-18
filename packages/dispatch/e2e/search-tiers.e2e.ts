/** @stack real its claim is the number of embeddings the server asks the fake embedder for, counted
 *  on the server's own calls */
import { createIssue, createProject, search as searchByApi } from "./api";
import { embeddedQueries, forgetEmbedCalls, setEmbedMarkers } from "./fake-embedder-helpers";
import { modKey } from "./keyboard-palette";
import { searchable } from "./search";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

// The bar's two tiers, read from the embeddings each costs (dispatch://INFRA-1042): a keystroke
// searches the words alone and embeds nothing, and only a pause pays for an embedding and gets
// the search by meaning. The fake embedder counts the calls the server makes
// (`e2e/fake-embedder.ts`), so each claim here is a number the row reads back rather than a
// stretch of time it waited out. A run whose server embeds nowhere starts no fake embedder, and
// `setEmbedMarkers` skips the row (`e2e/harness-embedder.ts`).

/** The words typed: two seeded issues hold them and the third does not. */
const query = "quasar";
/** What the fake embedder embeds as one vector: the word the query is and the word of the one
 *  issue the query's words never match. The meaning leg then finds that issue and the keyword
 *  leg never does, so the list a pause paints is visibly the fused one. */
const meaningGroup = [query, "octant"];

interface TiersFixture {
  /** The issue the words of either query find. */
  readonly sightings: string;
  /** The issue the one-word query finds as well. */
  readonly brightness: string;
  /** The issue only the search by meaning finds. */
  readonly octant: string;
}

async function seedTiersFixture(): Promise<TiersFixture> {
  await createProject({ key: "CORE", name: "Core" });
  const sightings = await createIssue({ project: "CORE", title: "Quasar sightings log" });
  const brightness = await createIssue({ project: "CORE", title: "Quasar brightness notes" });
  const octant = await createIssue({ project: "CORE", title: "Octant calibration" });
  // The two issues the words find are the keystroke tier's whole list, so each is searchable
  // before a row types them.
  await searchable(query, "issue", sightings.key);
  await searchable(query, "issue", brightness.key);
  return { brightness: brightness.key, octant: octant.key, sightings: sightings.key };
}

/** Opens the bar over the home page with the embedder's counter at zero. The seeded issues are
 *  embedded as the queue picks them up, so the row first waits for a search by meaning to find
 *  the issue no words of the query match - the one read that says those vectors are in place -
 *  and then forgets the calls that wait itself made. */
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
  await page.goto("/");
  await expect(page.getByRole("button", { name: /^search/i })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  await expect(page.getByRole("combobox", { name: "Search" })).toBeFocused();
}

// SLOW(>=2s): three seeded issues, the wait for the queue to embed them, and the two searches
// one query makes.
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

    // The burst: every keystroke lands inside the pause, so the only searches made are the
    // keystroke tier's, which ask the route for the keyword leg alone.
    await box.pressSequentially(query, { delay: 25 });
    expect(await embeddedQueries()).toEqual([]);
    await expect(options).toHaveCount(2);
    const highlighted = await box.getAttribute("aria-activedescendant");
    expect(highlighted).toMatch(/^search-option-issue-/);

    // The pause: one embedding, counted here rather than waited out, and the fused order it
    // answers replaces the list - the issue the query's words match nowhere is in it now.
    await expect.poll(embeddedQueries).toEqual([query]);
    await expect(options).toHaveCount(3);
    await expect(page.locator(`#search-option-issue-${fixture.octant}`)).toBeVisible();

    // The row the reader was looking at is still in the list, so it still holds the highlight,
    // and Enter opens that row and nothing else. Opening embeds nothing of its own.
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

    // Sixteen keystrokes, each inside the pause: every one of them cancels the search by
    // meaning the keystroke before it was heading for, and only the last query is ever
    // embedded. Two words: any word of a query may match, so the words find the two issues
    // that hold `quasar`, the one that holds both words first, and not the third.
    const typed = `${query} sightings`;
    await box.pressSequentially(typed, { delay: 25 });
    expect(await embeddedQueries()).toEqual([]);
    await expect(dialog.getByRole("option")).toHaveCount(2);
    await expect(dialog.getByRole("option").first()).toHaveAttribute(
      "id",
      `search-option-issue-${fixture.sightings}`
    );

    // Waiting for that one embedding is what makes the count exact: every keystroke before it
    // had its chance to embed and took none, so this stretch of typing cost one embedding and
    // not sixteen.
    await expect.poll(embeddedQueries).toEqual([typed]);
    await expect(page.locator(`#search-option-issue-${fixture.sightings}`)).toBeVisible();
    expect(await embeddedQueries()).toEqual([typed]);
  } finally {
    await context.close();
  }
});

// Scratch (INFRA-8856 c-declared): the outside network, from inside the target's run.
test("scratch probe: the outside network is out of reach", async () => {
  const { connect } = await import("node:net");
  const { lookup } = await import("node:dns/promises");
  const connected = await new Promise<string>((resolve) => {
    const socket = connect({ host: "1.1.1.1", port: 443 });
    socket.setTimeout(5000, () => {
      socket.destroy();
      resolve("timed out");
    });
    socket.once("connect", () => {
      socket.destroy();
      resolve("connected");
    });
    socket.once("error", (error) => resolve(`error ${error.message}`));
  });
  const resolved = await lookup("example.com").then(
    (answer) => `resolved ${answer.address}`,
    (error: NodeJS.ErrnoException) => `failed ${error.code}`
  );
  console.log(`SCRATCH-PROBE inside: connect 1.1.1.1:443 ${connected}; lookup example.com ${resolved}`);
  expect(connected).not.toBe("connected");
  expect(resolved).toMatch(/^failed/);
});
