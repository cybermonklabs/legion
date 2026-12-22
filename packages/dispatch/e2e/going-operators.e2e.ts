/** @stack real each operator form and each chip narrows a list the server answers */
import { createComment, createIssue, createProject, patchIssue } from "./api";
import { controlRow, openFilterPanel } from "./filters";
import { usesFakeEmbedder } from "./harness-embedder";
import { pressOnceTheShellListens } from "./keyboard";
import { sql } from "./psql";
import { searchable } from "./search";
import { REMOVE_CHIP } from "./table-controls";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

// Check k18 of dispatch://INFRA-1042/artifact/verification-md, serving R16: the operator forms
// the query already reads are offered in the bar as a person types, each narrowing the list it
// is typed into, and a project, a status, an author and a date are chips the person adds, each
// narrowing that list and each reading back in the words they chose.

/** The titles the operator rows are asserted on. Each form of the query holds a different set
 *  of them: `brass astrolabe` every one, since each holds one of its words or both, the phrase
 *  all but `Astrolabe of brass` and `Brass sextant`, the `OR` only the two of those naming a
 *  sextant or a theodolite, and `-steel` only the first. */
const operatorTitles = [
  "Brass astrolabe sextant case",
  "Brass astrolabe theodolite steel mount",
  "Brass astrolabe mirror",
  "Astrolabe of brass",
  "Brass sextant",
];

/** Opens the bar with `/`. The queries below name no action and no project, so every row the
 *  list holds for them is a hit. Each caller opens it straight after a navigation, so the key
 *  waits for the shell's keymap (`e2e/keyboard.ts`): pressed before the viewer's read
 *  (`/auth/whoami`) has answered, it reaches no listener and the bar never opens. */
async function openSearch(page: Page): Promise<void> {
  await pressOnceTheShellListens(page, "/");
  await expect(page.getByRole("dialog", { name: "Search" })).toBeVisible();
}

/** The day three days back: the value the date control takes, and the words the chip reads it
 *  back as, in the context's own locale and time zone. */
function threeDaysBack(): { text: string; value: string } {
  const day = new Date(Date.now() - 3 * 24 * 60 * 60 * 1000);
  const thisYear = day.getUTCFullYear() === new Date().getUTCFullYear();
  return {
    text: new Intl.DateTimeFormat("en-GB", {
      day: "numeric",
      month: "long",
      timeZone: "UTC",
      ...(thisYear ? {} : { year: "numeric" }),
    }).format(day),
    value: day.toISOString().slice(0, 10),
  };
}

// SLOW(>=2s): five seeded issues and five searches of them, one per form the person adds to
// the words in the box.
test("the operator forms are offered as the words are typed, and each narrows the rows", async ({
  browser,
}) => {
  // Every check here carries the suite's own 15 s deadline, and a run where the bar shows none
  // of this reports each miss, which takes longer than one row's default budget.
  test.setTimeout(120_000);
  await createProject({ key: "INFRA", name: "INFRA work" });
  const keys = new Map<string, string>();
  for (const title of operatorTitles) {
    // These titles share their words on purpose, which is what the related-item check refuses.
    keys.set(title, (await createIssue({ force: true, project: "INFRA", title })).key);
  }
  // Every issue holds `brass`, so each is searchable before the row types its words.
  for (const key of keys.values()) {
    await searchable("brass", "issue", key);
  }
  /** The option ids of the issues with these titles, in this order. */
  const rowsOf = (...titles: string[]) =>
    titles.map((title) => `search-option-issue-${keys.get(title) ?? title}`);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.goto("/");
    // Wait for the authenticated Inbox title so the global `/` listener is attached.
    await expect(page).toHaveTitle("Inbox · Dispatch");
    await openSearch(page);
    const dialog = page.getByRole("dialog", { name: "Search" });
    const search = page.getByRole("combobox", { name: "Search" });
    const options = dialog.getByRole("option");
    const rows = () => options.evaluateAll((all) => all.map((option) => option.id));
    const forms = dialog.getByTestId("search-operators");
    const inUse = (name: string) => forms.locator(`[data-operator="${name}"][data-in-use="true"]`);

    // What the bar shows is checked with `expect.soft` and the rows with a plain `expect`, so
    // a run where the query reads an operator the bar never shows reports both halves.

    // All three are offered from the first keystroke, so a person who knows none of them is
    // told what the box can do while they are using it.
    await search.fill("brass");
    await expect
      .soft(forms.getByRole("listitem"), "the three forms are offered")
      .toContainText(['"two words"', "this OR that", "-word"]);
    await expect.soft(inUse("phrase")).toHaveCount(0);

    // The words as they stand: every issue holding any of them, best first. BM25 places an issue
    // holding both words above `Brass sextant`, which holds one, and of two that hold both the
    // one with the shorter title above the longer.
    await search.fill("brass astrolabe");
    await expect
      .poll(rows)
      .toEqual(
        rowsOf(
          "Astrolabe of brass",
          "Brass astrolabe mirror",
          "Brass astrolabe sextant case",
          "Brass astrolabe theodolite steel mount",
          "Brass sextant"
        )
      );

    // The quotes narrow that list to the issues whose words are that phrase.
    await search.fill('"brass astrolabe"');
    await expect
      .poll(rows)
      .toEqual(
        rowsOf(
          "Brass astrolabe mirror",
          "Brass astrolabe sextant case",
          "Brass astrolabe theodolite steel mount"
        )
      );
    await expect.soft(inUse("phrase")).toHaveCount(1);

    // `OR` narrows it again: of those three, the two that also name a sextant or a theodolite.
    // Their order is not asserted: the rarer `theodolite` stands in the longer title, and which of
    // the two BM25 weighs more depends on the average length of every item in the database, which
    // the other specs of the run change.
    await search.fill('"brass astrolabe" sextant OR theodolite');
    await expect
      .poll(async () => [...(await rows())].sort())
      .toEqual(
        rowsOf("Brass astrolabe theodolite steel mount", "Brass astrolabe sextant case").sort()
      );
    await expect.soft(inUse("or")).toHaveCount(1);
    await expect.soft(inUse("phrase")).toHaveCount(1);

    // `-word` narrows it to the one of those two that does not name steel.
    await search.fill('"brass astrolabe" sextant OR theodolite -steel');
    await expect.poll(rows).toEqual(rowsOf("Brass astrolabe sextant case"));
    await expect.soft(inUse("exclude")).toHaveCount(1);

    // Under the switch nearly every spec runs with, the server embeds nowhere, so every search
    // here is the keyword half alone and the bar says so above the hits it still shows
    // (`e2e/harness-embedder.ts`). A run that gives the server an embedder is not degraded and
    // draws no such line, and that is this row's own claim: the banner follows the deployment,
    // not the operators, which the rows above it have already judged.
    const degraded = dialog.getByTestId("search-degraded");
    if (usesFakeEmbedder) {
      await expect.soft(degraded).toHaveCount(0);
    } else {
      await expect.soft(degraded).toContainText("Searching words only");
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two projects, three issues and five comments, and five searches of the seeded
// content, one per chip added.
test("each chip narrows the same list and reads back in the words the person chose", async ({
  browser,
}) => {
  await createProject({ key: "INFRA", name: "INFRA work" });
  await createProject({ key: "LINUX", name: "LINUX work" });
  const kept = await createIssue({ project: "INFRA", title: "Instrument log" });
  const elsewhere = await createIssue({ project: "LINUX", title: "Kernel log" });
  const started = await createIssue({ project: "INFRA", title: "Retired notes" });
  await patchIssue(kept.key, { status: "todo" });
  await patchIssue(elsewhere.key, { status: "todo" });
  await patchIssue(started.key, { status: "in_progress" });
  const ready = await createComment(kept.key, { body: "The astrolabe case is ready." });
  const kernel = await createComment(elsewhere.key, { body: "The kernel astrolabe demo runs." });
  const retired = await createComment(started.key, { body: "This astrolabe is retired." });
  const polished = await createComment(
    kept.key,
    { body: "I polished the astrolabe mirror." },
    { login: "bob" }
  );
  const older = await createComment(kept.key, { body: "The astrolabe arrived last week." });
  // The search copies a comment's time from its row when the search items worker reads it, and
  // an update of created_at alone queues no read, so the update also names edited_at, which does.
  await sql(
    `update comments set created_at = now() - interval '10 days', edited_at = edited_at where id = '${older.id}'`
  );
  // The five comments are the rows `astrolabe` finds, so each is searchable before the row types
  // it, and the copy of the older one holds its older time before the date chip narrows by it.
  for (const comment of [ready, kernel, retired, polished, older]) {
    await searchable("astrolabe", "comment", comment.id);
  }
  await expect
    .poll(() =>
      sql(
        `select count(*) from search_items
         where kind = 'comment' and id = '${older.id}' and written_at < now() - interval '9 days'`
      )
    )
    .toBe("1");
  // The chip's words are the reader's own: this context reads dates as `3 November`.
  const context = await asUser(browser, "alice", { locale: "en-GB", timezoneId: "UTC" });
  const since = threeDaysBack();

  try {
    const page = await context.newPage();
    await page.goto("/");
    // Wait for the authenticated Inbox title so the global `/` listener is attached.
    await expect(page).toHaveTitle("Inbox · Dispatch");
    await openSearch(page);
    const dialog = page.getByRole("dialog", { name: "Search" });
    const search = page.getByRole("combobox", { name: "Search" });
    const options = dialog.getByRole("option");
    // The chips stand in the bar's own control bar, beside the box the words are typed in, as
    // many as its line has room for and the rest behind one `+N more`; the Filter panel lists
    // every one at its top, with its remove control, whatever the line holds (R8).
    const bar = controlRow(dialog);

    // The bar the four chips are added from, before any of them is used: a bar without it
    // fails here rather than at a click on a control that does not exist.
    await expect(bar).toBeVisible();
    await search.fill("astrolabe");
    await expect(options).toHaveCount(5);

    // The four narrowings are added from the panel the row's one **Filter** trigger opens, and
    // `AnchoredPanel` portals that panel to the body rather than into the dialog.
    const narrow = await openFilterPanel(page, dialog);
    await narrow.getByRole("button", { exact: true, name: "Project" }).click();
    await page
      .getByRole("listbox", { name: "Project options" })
      .getByRole("option", { name: "INFRA" })
      .click();
    await expect(options).toHaveCount(4);

    await narrow.getByRole("button", { exact: true, name: "Status" }).click();
    await page
      .getByRole("listbox", { name: "Status options" })
      .getByRole("option", { name: "Todo" })
      .click();
    await expect(options).toHaveCount(3);

    await narrow.getByLabel("Author").fill("alice");
    await narrow.getByLabel("Author").press("Enter");
    await expect(options).toHaveCount(2);

    await narrow.getByLabel("Updated since").fill(since.value);
    await expect(options).toHaveCount(1);
    await expect(options.first()).toContainText("case is ready");

    // Each chip says what it narrowed by in the words it was chosen with, and none of them was
    // written into the words the person typed. The panel, still open, lists them all at its top.
    const chips = narrow.getByRole("button", { name: REMOVE_CHIP });
    await expect(chips).toHaveCount(4);
    await expect(chips.filter({ hasText: "Project INFRA" })).toHaveCount(1);
    await expect(chips.filter({ hasText: "Status Todo" })).toHaveCount(1);
    await expect(chips.filter({ hasText: "Author alice" })).toHaveCount(1);
    await expect(chips.filter({ hasText: `Updated since ${since.text}` })).toHaveCount(1);
    await expect(chips.filter({ hasText: "project:INFRA" })).toHaveCount(0);
    await expect(search).toHaveValue("astrolabe");

    // A chip comes off on its own, and the rows it was holding back come back.
    await narrow.getByRole("button", { name: "Remove Author alice filter" }).click();
    await expect(options).toHaveCount(2);
    await expect((await openFilterPanel(page, dialog)).getByLabel("Author")).toBeVisible();
  } finally {
    await context.close();
  }
});
