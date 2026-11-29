import { searchResponse } from "../web/src/__tests__/search-fixture";
import type { SearchResult } from "../web/src/api/types";
import { REF_PICKER_WORDS } from "../web/src/features/refs/ref-picker";
import { setLiveSessions } from "./agents";
import { createIssue, createProjectDocument, getArtifactText } from "./api";
import { documentEditor, openSpec, placeCaret } from "./editor";
import {
  commentField,
  expectPickerArrowWalk,
  highlightedRow,
  openRefPicker,
  pickerRows,
  refPicker,
} from "./ref-picker";
import {
  ANCHOR,
  COMPONENT_TITLE,
  PERSON_LOGIN,
  ROLE_REFERENCE,
  ROLE_TOKEN,
  SESSION_REFERENCE,
  SESSION_TITLE,
  seedReferenceWorld,
} from "./reference-surfaces";
import { expect, test } from "./test";
import { asUser, signIn } from "./users";
import { NO_MATCH } from "./writing-boxes";

/** The triggers select result kinds. All rows share one keyboard order. */

// SLOW(>=2s): the one reference world - three projects, fifteen issues, the host's question
// blocks settling into asks, the architecture source sync and the live session - and then the
// picker opened at five queries, each open reading the registry, the issue's collaborators, the
// project's components and the search route.
test("the three triggers select their own kinds and keyword search answers first", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const world = await seedReferenceWorld();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    // Every search the picker makes, whichever of the two paths the client picks for it: a
    // request carrying a member a released build does not serve goes to the results route
    // (`everyBuildReadsSearch`), and the picker's always names its door's kinds, so today
    // every one of them lands there. The row's claim is one search per query, not the path.
    const searched: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (url.pathname === "/api/v1/search" || url.pathname === "/api/v1/search/results") {
        searched.push(url.searchParams.get("q") ?? "");
      }
    });
    await page.goto(`/issues/${world.host.key}/conversation`);
    const field = commentField(page);

    const parties = await openRefPicker(field, "@");
    for (const label of [PERSON_LOGIN, SESSION_TITLE, ROLE_TOKEN]) {
      await expect(parties.getByRole("option", { name: label }).first()).toBeVisible();
    }
    expect((await pickerRows(parties)).every((row) => /^(People|Agents|Roles): /u.test(row))).toBe(
      true
    );
    await expect(parties.getByRole("option", { name: COMPONENT_TITLE })).toHaveCount(0);
    await expect(parties.getByRole("group")).toHaveCount(0);
    await field.fill("@release coordinator");
    expect(searched).toEqual([]);
    await field.fill("");
    await field.fill(`@${SESSION_TITLE}`);
    await expect(highlightedRow(parties)).toContainText(SESSION_TITLE);

    // A text match beginning with the number cannot outrank the issue with that number.
    const number = world.target.key.split("-")[1];
    await createIssue({ project: "CORE", title: `${number} reasons to warm the cache` });
    const numbered = await openRefPicker(field, `#${number}`);
    await expect(highlightedRow(numbered)).toContainText(world.target.key);

    for (let index = 0; index < 6; index++) {
      await createProjectDocument("CORE", {
        content: `Notes on ${world.target.key} and ${world.target.key}.`,
        name: `Cache notes ${index}`,
      });
    }
    const graph = await openRefPicker(field, `[[${world.target.key}`);
    await expect(highlightedRow(graph)).toContainText(world.target.key);

    for (const key of [
      world.target.key.toLowerCase().replace("-", ""),
      world.target.key,
      world.target.key.replace("-", " "),
    ]) {
      const issues = await openRefPicker(field, `#${key}`);
      await expect(highlightedRow(issues)).toContainText(world.target.key);
      expect((await pickerRows(issues)).every((row) => row.startsWith("Issues: "))).toBe(true);
    }

    const all = await openRefPicker(field, "[[cache");
    await expect.poll(() => pickerRows(all)).toContain(`Issues: ${world.target.title}`);
    await expect(all.getByRole("group")).toHaveCount(0);

    // A node of another project, found through the search route and written as its address.
    await field.fill("");
    const other = await openRefPicker(field, "#Cross-project");
    await other.getByRole("option", { name: world.other.title }).click();
    await expect(field).toHaveValue(`dispatch://${world.other.key}`);
  } finally {
    await alice.close();
  }
});

test("the picker shows keyword hits before meaning and ignores an abandoned answer", async ({
  browser,
}) => {
  const { host, target, other } = await seedReferenceWorld();
  const context = await asUser(browser, "alice");
  const earlier = Promise.withResolvers<void>();
  const later = Promise.withResolvers<void>();
  const hit = ({ key, title, status }: typeof target): SearchResult => ({
    href: `/issues/${key}`,
    id: key,
    kind: "issue",
    owner: { kind: "issue", key, title, status },
    rank: 1,
    snippet: title,
  });
  const first = hit(target);
  const second = hit(other);
  const queryOf = (url: string) => new URL(url).searchParams;
  const isMeaning = (url: string, words: string) => {
    const query = queryOf(url);
    return query.get("q") === words && !query.has("keywords_only");
  };

  try {
    const page = await context.newPage();
    await page.route(/\/api\/v1\/search(?:\/results)?\?/, async (route) => {
      const url = route.request().url();
      if (isMeaning(url, "navigation")) {
        await earlier.promise;
        // The browser may have closed this request while its answer was held.
        await route.fulfill({ json: searchResponse([first]) }).catch(() => undefined);
      } else if (isMeaning(url, "release")) {
        await later.promise;
        await route.fulfill({ json: searchResponse([second, first]) });
      } else {
        await route.fulfill({ json: searchResponse([first, second]) });
      }
    });
    await page.goto(`/issues/${host.key}/conversation`);
    const field = commentField(page);
    const olderRequest = page.waitForRequest((request) => isMeaning(request.url(), "navigation"));
    const list = await openRefPicker(field, "[[navigation");
    await olderRequest;
    await expect(highlightedRow(list)).toContainText(target.title);

    const aborted = page.waitForEvent("requestfailed", {
      predicate: (request) => isMeaning(request.url(), "navigation"),
    });
    await field.fill("[[release");
    await aborted;
    await expect(list.getByRole("option").first()).toContainText(target.title);
    await expect(highlightedRow(list)).toContainText(target.title);

    later.resolve();
    await expect(list.getByRole("option").first()).toContainText(other.title);
    await expect(highlightedRow(list)).toContainText(target.title);
    earlier.resolve();
    await expect(list.getByRole("option")).toHaveCount(2);
    await field.press("Enter");
    await expect(field).toHaveValue(`dispatch://${target.key}`);
  } finally {
    earlier.resolve();
    later.resolve();
    await context.close();
  }
});

// SLOW(>=2s): visit both recent item types and change the signed-in reader in the same browser.
test("empty pickers use only the signed-in reader's recent items", async ({ browser }) => {
  const world = await seedReferenceWorld();
  const { artifact } = await createProjectDocument("CORE", {
    content: "# Release notes\n\nPrepare the release.\n",
    name: "Release notes",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const field = commentField(page);
    const target = `/issues/${world.target.key}/conversation`;
    const host = `/issues/${world.host.key}/conversation`;
    for (let visit = 0; visit < 2; visit++) {
      await page.goto(target);
      await expect(field).toBeVisible();
    }
    await page.goto(`/projects/CORE/documents/${artifact.slug}`);
    await expect(documentEditor(page)).toContainText("Prepare the release.");
    await page.goto(host);

    const issue = `Issues: ${world.target.key} ${world.target.title}`;
    const opened = `Issues: ${world.host.key} ${world.host.title}`;
    const document = `Documents: ${artifact.name}`;
    const hash = await openRefPicker(field, "#");
    await expect.poll(() => pickerRows(hash)).toEqual([opened, issue]);
    const graph = await openRefPicker(field, "[[");
    await expect.poll(() => pickerRows(graph)).toEqual([opened, document, issue]);

    await signIn(alice, "bob");
    await page.reload();
    const otherReader = await openRefPicker(field, "[[");
    await expect.poll(() => pickerRows(otherReader)).toEqual([opened]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the one reference world again, and the picker opened twice over a draft the row
// types a character at a time so the caret is where a reader's would be.
test("the arrows move, Enter and Tab take the row, and the pick lands at the caret", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const world = await seedReferenceWorld();
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${world.host.key}/conversation`);
    const field = commentField(page);

    // The words after the caret are already written: the reader goes back to the front and
    // types the mention in the middle of the sentence.
    await field.fill(" then deploy");
    await field.press("Home");
    await field.pressSequentially("Ship after @Reference");
    const list = refPicker(page);
    await expect
      .poll(async () => (await pickerRows(list)).slice(0, 2))
      .toEqual([`Agents: ${SESSION_TITLE}`, `Roles: ${ROLE_TOKEN}`]);

    // The first row is the one Enter would take; the arrow moves to the next.
    await expect(highlightedRow(list)).toContainText(SESSION_TITLE);
    await field.press("ArrowDown");
    await expect(highlightedRow(list)).toContainText(ROLE_TOKEN);
    await field.press("Enter");
    await expect(field).toHaveValue(`Ship after [@${ROLE_TOKEN}](${ROLE_REFERENCE}) then deploy`);

    // Tab takes the highlighted row as Enter does, and moves no focus out of the box.
    await field.fill("");
    await field.pressSequentially("@Reference");
    await expect
      .poll(async () => (await pickerRows(list)).slice(0, 1))
      .toEqual([`Agents: ${SESSION_TITLE}`]);
    await field.press("Tab");
    await expect(field).toHaveValue(`[@${SESSION_TITLE}](${SESSION_REFERENCE})`);
    await expect(field).toBeFocused();

    // A door opens in the address of a link the reader is writing, and the pick there is the
    // address alone, which completes that link. The query is a whole word: the search route
    // matches words, not the first letters of one.
    await field.fill("");
    await field.pressSequentially("[the warm one](#cache");
    await list.getByRole("option", { name: world.target.title }).click();
    await expect(field).toHaveValue(`[the warm one](dispatch://${world.target.key}`);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the one reference world again, and the picker opened four times in the comment
// composer, three of them over a query the search route answers before the row goes on.
test("spaces keep matching queries open, and Escape dismisses the current trigger", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const world = await seedReferenceWorld();
  const alice = await asUser(browser, "alice");

  // The four controls share one box, the Conversation's comment composer that the two rows
  // above drive, because what each one asserts is the shared field's: the list it closes, the
  // draft it leaves, and the key it hands on to the page.
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${world.host.key}/conversation`);
    const field = commentField(page);
    const list = refPicker(page);

    const answered = await openRefPicker(field, "#cache");
    await expect.poll(() => pickerRows(answered)).toContain(`Issues: ${world.target.title}`);
    await field.pressSequentially(" ");
    await expect(list).toBeVisible();
    await expect(field).toHaveValue("#cache ");
    await field.fill("#vvvnotfound otherunknown");
    await expect(list).toHaveCount(0);
    await expect(field).toHaveValue("#vvvnotfound otherunknown");
    await field.fill("# Release notes");
    await expect(list).toHaveCount(0);
    await expect(field).toHaveValue("# Release notes");

    // Escape closes the list and leaves the trigger the reader typed, and the list stays shut
    // while the reader writes on after it. The unit rows are useRefPicker.test.tsx's "Escape
    // closes the picker and leaves the character the reader typed" and MentionField.test.tsx's
    // "an open picker takes the arrows, Enter, Tab and Escape ahead of the host".
    await field.fill("");
    await openRefPicker(field, "@ca");
    await field.press("Escape");
    await expect(list).toHaveCount(0);
    await expect(field).toHaveValue("@ca");
    await field.pressSequentially("che");
    await expect(field).toHaveValue("@cache");
    await expect(list).toHaveCount(0);

    // A query nothing answers shows the empty state and no row, so Enter takes nothing: the box
    // types its own line break, as Enter does in this composer, and no address is written. The
    // unit row is useRefPicker.test.tsx's "the list says it is loading, that nothing matches,
    // and that Dispatch is unreachable".
    await field.fill("");
    const empty = await openRefPicker(field, `[[${NO_MATCH}`);
    await expect(empty.getByTestId("ref-picker-empty")).toHaveText(REF_PICKER_WORDS.empty);
    await expect(empty.getByRole("option")).toHaveCount(0);
    await field.press("Enter");
    await expect(field).toHaveValue(`[[${NO_MATCH}\n`);
    await expect(list).toHaveCount(0);

    // Ctrl+K in the composer, with the list open, opens the search palette and no other dialog:
    // the build before this change opened a reference dialog of the composer's own on that key
    // instead. The key reaches the palette and types nothing into the draft, and the list
    // closes with the box the palette takes the focus from. The unit row is
    // surface-lists.test.ts's "no file imports a reader this change deleted", whose row "the
    // Ctrl+K reference dialog is imported nowhere" holds that the dialog's module is gone.
    await field.fill("");
    await openRefPicker(field, "@ca");
    await field.press("Control+k");
    await expect(page.getByRole("dialog", { name: "Search" })).toBeVisible();
    await expect(page.getByRole("combobox", { name: "Search" })).toBeFocused();
    await expect(page.getByRole("dialog")).toHaveCount(1);
    await expect(list).toHaveCount(0);
    await expect(field).toHaveValue("@ca");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seed the issue and exercise the full keyboard traversal of a scrolling list.
test("the keyboard keeps each option inside the scrollable picker", async ({ browser }) => {
  test.setTimeout(120_000);
  const world = await seedReferenceWorld();
  await setLiveSessions(
    Array.from({ length: 30 }, (_, index) => ({
      session_id: `release-coordinator-${index}`,
      title: `Release coordinator ${String(index).padStart(2, "0")}`,
    }))
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${world.host.key}/conversation`);
    const field = commentField(page);
    await openRefPicker(field, "@release coordinator");
    await expectPickerArrowWalk(field, 30);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the one reference world, and the host's spec opened in the live editor and
// connected before the row types a heading into it and reads it back from the stored text.
test("in the document body `#` and a space make a heading, and the picker the `#` opened closes", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const world = await seedReferenceWorld();
  const alice = await asUser(browser, "alice");

  // The document body is the box where `#` and a space make a heading: its editor converts a
  // block that starts with them into one. A textarea keeps the characters as they are typed,
  // which the row above already holds for a space. The unit row is useRefPicker.test.tsx's "a
  // space typed before a row is taken closes the picker, leaving a heading a heading", which
  // reads the characters in a textarea; no unit row types a heading into the editor.
  try {
    const page = await alice.newPage();
    await openSpec(page, world.host.key, ANCHOR);
    const editor = documentEditor(page);
    const list = refPicker(page);

    // A block of its own after the anchor paragraph, where `#` is both a door and the start of
    // a heading.
    await placeCaret(page, "after", ANCHOR);
    await page.keyboard.press("Enter");
    await page.keyboard.type("#");
    await expect(list).toBeVisible();

    // The space closes the list and reaches the editor, which makes the block a heading.
    await page.keyboard.type(" Release notes");
    await expect(list).toHaveCount(0);
    await expect(editor.getByRole("heading", { level: 1, name: "Release notes" })).toBeVisible();
    // The stored text holds the heading, and not a paragraph holding `\# Release notes`.
    await expect
      .poll(async () => (await getArtifactText(world.host.primary_artifact_id)).markdown, {
        timeout: 30_000,
      })
      .toContain(`${ANCHOR}\n\n# Release notes\n\n`);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): seed the reference world, then open the issue composer and its live document.
test("a delivering comment picker omits non-routable sessions that the document can cite", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const world = await seedReferenceWorld();
  await setLiveSessions([
    { session_id: "route-session", title: "Route reachable" },
    { session_id: "route.session", title: "Route dotted" },
    { session_id: "route:session", title: "Route colon" },
  ]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${world.host.key}/conversation`);
    const list = await openRefPicker(commentField(page), "@Route");
    await expect(list.getByRole("option", { name: /^Route reachable\b/u })).toBeVisible();
    await expect(list.getByRole("option", { name: /^Route (dotted|colon)\b/u })).toHaveCount(0);

    await openSpec(page, world.host.key, ANCHOR);
    await placeCaret(page, "after", ANCHOR);
    await page.keyboard.press("Enter");
    await page.keyboard.type("@Route");
    const documentList = refPicker(page);
    const dotted = documentList.getByRole("option", { name: /^Route dotted\b/u });
    await expect(dotted).toBeVisible();
    await expect(documentList.getByRole("option", { name: /^Route colon\b/u })).toBeVisible();
    await dotted.click();
    await expect
      .poll(async () => (await getArtifactText(world.host.primary_artifact_id)).markdown)
      .toContain("dispatch://agent/route.session");
  } finally {
    await alice.close();
  }
});
