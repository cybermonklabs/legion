/** @stack real each operator form and each Filter row narrows a list the server answers */
import { CONTROL } from "../web/src/components/control-names";
import { createComment, createIssue, createProject, patchIssue } from "./api";
import { control, controlRow, openFilterPanel } from "./filters";
import { changeItems } from "./hand-written-rows";
import { usesFakeEmbedder } from "./harness-embedder";
import { pressOnceTheShellListens } from "./keyboard";
import { sql } from "./psql";
import { searchable } from "./search";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const operatorTitles = [
  "Brass astrolabe sextant case",
  "Brass astrolabe theodolite steel mount",
  "Brass astrolabe mirror",
  "Astrolabe of brass",
  "Brass sextant",
];

async function openSearch(page: Page): Promise<void> {
  await pressOnceTheShellListens(page, "/");
  await expect(page.getByRole("dialog", { name: "Search" })).toBeVisible();
}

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
test("the operator forms are offered as the words are typed, and each narrows the rows", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "INFRA", name: "INFRA work" });
  const keys = new Map<string, string>();
  for (const title of operatorTitles) {
    keys.set(title, (await createIssue({ force: true, project: "INFRA", title })).key);
  }
  for (const key of keys.values()) {
    await searchable("brass", "issue", key);
  }
  const rowsOf = (...titles: string[]) =>
    titles.map((title) => `search-option-issue-${keys.get(title) ?? title}`);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.goto("/");
    await expect(page).toHaveTitle("Inbox · Dispatch");
    await openSearch(page);
    const dialog = page.getByRole("dialog", { name: "Search" });
    const search = page.getByRole("combobox", { name: "Search" });
    const options = dialog.getByRole("option");
    const rows = () => options.evaluateAll((all) => all.map((option) => option.id));
    const forms = dialog.getByTestId("search-operators");
    const inUse = (name: string) => forms.locator(`[data-operator="${name}"][data-in-use="true"]`);

    await search.fill("brass");
    await expect
      .soft(forms.getByRole("listitem"), "the three forms are offered")
      .toContainText(['"two words"', "this OR that", "-word"]);
    await expect.soft(inUse("phrase")).toHaveCount(0);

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

    await search.fill('"brass astrolabe" sextant OR theodolite');
    await expect
      .poll(async () => [...(await rows())].sort())
      .toEqual(
        rowsOf("Brass astrolabe theodolite steel mount", "Brass astrolabe sextant case").sort()
      );
    await expect.soft(inUse("or")).toHaveCount(1);
    await expect.soft(inUse("phrase")).toHaveCount(1);

    await search.fill('"brass astrolabe" sextant OR theodolite -steel');
    await expect.poll(rows).toEqual(rowsOf("Brass astrolabe sextant case"));
    await expect.soft(inUse("exclude")).toHaveCount(1);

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
test("each Filter row narrows the same list and reads back in the words the person chose", async ({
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
  await changeItems(
    `update comments set created_at = now() - interval '10 days', edited_at = edited_at where id = '${older.id}'`
  );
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
  const context = await asUser(browser, "alice", { locale: "en-GB", timezoneId: "UTC" });
  const since = threeDaysBack();

  try {
    const page = await context.newPage();
    await page.goto("/");
    await expect(page).toHaveTitle("Inbox · Dispatch");
    await openSearch(page);
    const dialog = page.getByRole("dialog", { name: "Search" });
    const search = page.getByRole("combobox", { name: "Search" });
    const options = dialog.getByRole("option");
    const bar = controlRow(dialog);

    await expect(bar).toBeVisible();
    await search.fill("astrolabe");
    await expect(options).toHaveCount(5);

    const narrow = await openFilterPanel(page, dialog);
    const row = (field: string) =>
      narrow.getByRole("button", { exact: true, name: `Filter by ${field}` });
    await row("project").click();
    await narrow.getByRole("option", { exact: true, name: "INFRA" }).click();
    await page.keyboard.press("Escape");
    await expect(options).toHaveCount(4);

    await row("status").click();
    await narrow.getByRole("option", { exact: true, name: "Todo" }).click();
    await expect(options).toHaveCount(3);

    await row("author").click();
    await narrow.getByRole("option", { exact: true, name: "alice" }).click();
    await expect(options).toHaveCount(2);

    await row("updated since").click();
    await narrow.getByLabel("Updated since", { exact: true }).fill(since.value);
    await page.keyboard.press("Enter");
    await expect(options).toHaveCount(1);
    await expect(options.first()).toContainText("case is ready");

    await expect(control(bar, CONTROL.panelTrigger)).toHaveAccessibleName("Filter · 4");
    await expect(row("project")).toContainText("INFRA");
    await expect(row("status")).toContainText("Todo");
    await expect(row("author")).toContainText("alice");
    await expect(row("updated since")).toContainText(since.text);
    await expect(search).toHaveValue("astrolabe");

    await row("author").click();
    await narrow.getByRole("button", { exact: true, name: "Clear author" }).click();
    await page.keyboard.press("Escape");
    await expect(options).toHaveCount(2);
    await expect(row("author")).toContainText("Any");
  } finally {
    await context.close();
  }
});
