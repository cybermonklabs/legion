/** @stack real the picker's rows come from the server's search and its registry read, and the row
 *  that reaches another project's node is that search answering across projects */
import { DISPATCH_WRITING_BOXES, type DispatchWritingBox } from "@legion/contracts";

import { searchResponse } from "../web/src/__tests__/search-fixture";
import type { Issue, SearchResult, SearchResultKind } from "../web/src/api/types";
import { REF_PICKER_PARTY_WORDS, REF_PICKER_WORDS } from "../web/src/features/refs/ref-picker";
import { MEANING_PAUSE_MS } from "../web/src/features/search/useTieredSearch";
import { setLiveSessions } from "./agents";
import {
  createIssue,
  createPriority,
  createProject,
  createProjectDocument,
  getArtifact,
  getArtifactText,
  getIssue,
  syncArchitectureSource,
} from "./api";
import { DOCUMENT_PAGES, savedDocument } from "./document-pages";
import { doorRowsFault } from "./door-rows";
import { documentEditor, openSpec, placeCaret } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { expectIssuePageDrawn } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { editTitleButton, issueHeader } from "./issue-page-p";
import { modKey } from "./keyboard-palette";
import {
  commentField,
  documentHit,
  expectPickerArrowWalk,
  highlightedRow,
  isKeywords,
  isMeaning,
  openFresh,
  openRefPicker,
  pickerChoices,
  pickerRows,
  refPicker,
} from "./ref-picker";
import {
  ANCHOR,
  COMPONENT_MODEL,
  COMPONENT_REPO,
  COMPONENT_TITLE,
  PERSON_LOGIN,
  ROLE_REFERENCE,
  ROLE_TOKEN,
  referenceSession,
  SESSION_ID,
  SESSION_REFERENCE,
  SESSION_TITLE,
  seedReferenceWorld,
} from "./reference-surfaces";
import { spendPageClock } from "./round-trips";
import { searchable, searchPath } from "./search";
import { settledState, settledValue } from "./settled";
import { expect, type Locator, test } from "./test";
import { asUser, signIn } from "./users";
import { NO_MATCH } from "./writing-boxes";

/** The triggers select result kinds. All rows share one keyboard order. */

/** The four forms a key is typed in: compact and lower case, as written, lower case with its
 *  hyphen, and with a space for the hyphen. */
function keyForms(key: string): string[] {
  return [key.toLowerCase().replace("-", ""), key, key.toLowerCase(), key.replace("-", " ")];
}

/** The first row the list draws, as `pickerRows` names it. */
async function firstRow(list: Locator): Promise<string | undefined> {
  return (await pickerRows(list))[0];
}

/** What the search answers for an issue, as its own row. */
function issueHit({ key, title, status }: Issue): SearchResult {
  return {
    href: `/issues/${key}`,
    id: key,
    kind: "issue",
    owner: { key, kind: "issue", status, title },
    rank: 1,
    snippet: title,
  };
}

// SLOW(>=2s): the one reference world - three projects, fifteen issues, the host's question
// blocks settling into asks, the architecture source sync and the live session - and then the
// picker opened at sixteen queries, each open reading the registry, the issue's collaborators,
// the project's components and the search route.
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
      if (searchPath(url)) {
        searched.push(url.searchParams.get("q") ?? "");
      }
    });
    // The page's clock, which the absence window below runs, from the load on.
    await page.clock.install();
    await page.goto(`/issues/${world.host.key}/conversation`);
    const field = commentField(page);

    const parties = await openRefPicker(field, "@");
    for (const label of [PERSON_LOGIN, SESSION_TITLE, ROLE_TOKEN]) {
      await expect(parties.getByRole("row", { name: label }).first()).toBeVisible();
    }
    expect((await pickerRows(parties)).every((row) => /^(People|Agents|Roles): /u.test(row))).toBe(
      true
    );
    await expect(parties.getByRole("row", { name: COMPONENT_TITLE })).toHaveCount(0);
    await expect(parties.getByRole("group")).toHaveCount(0);
    await field.fill(`@${SESSION_TITLE}`);
    await expect(parties.getByRole("row", { name: SESSION_TITLE }).first()).toBeVisible();
    // An absence window: the pause tier fires MEANING_PAUSE_MS after the last keystroke, so the
    // pause is spent on the page's clock, and once the read after it has come back, a search this
    // door made has reached the listener.
    await spendPageClock(page, MEANING_PAUSE_MS, () => searched.length, 0, "the @ door searched");
    // The control: the same words behind `[[` reach the listener, so it sees a search when one
    // is made.
    await field.fill(`[[${SESSION_TITLE}`);
    await expect.poll(() => searched).toContain(SESSION_TITLE);
    await field.fill("");
    await field.fill(`@${SESSION_TITLE}`);
    await expect
      .poll(() => pickerRows(parties))
      .toEqual([`Agents: ${SESSION_TITLE}`, `Roles: ${ROLE_TOKEN}`]);

    // A text match beginning with the number cannot outrank the issue with that number. The match
    // is searchable first, so the ranking is read with it in the answer.
    const number = world.target.key.split("-")[1];
    const reasons = await createIssue({
      project: "CORE",
      title: `${number} reasons to warm the cache`,
    });
    await searchable("reasons", "issue", reasons.key);
    const numbered = await openFresh(field, `#${number}`);
    await expect.poll(() => firstRow(numbered)).toBe(`Issues: ${world.target.title}`);

    // Six documents that name the key, each searchable before the key is typed, so the ranking
    // is read with them in the answer.
    const notes: string[] = [];
    for (let index = 0; index < 6; index++) {
      const { artifact } = await createProjectDocument("CORE", {
        content: `Notes on ${world.target.key} and ${world.target.key}.`,
        name: `Cache notes ${index}`,
      });
      notes.push(artifact.id);
    }
    for (const id of notes) {
      await searchable("notes", "document", id);
    }
    const graph = await openFresh(field, `[[${world.target.key}`);
    await expect.poll(() => firstRow(graph)).toBe(`Issues: ${world.target.title}`);

    // Each form of a one-digit key and of a two-digit key of another project.
    for (const [form, title] of [
      ...keyForms(world.target.key).map((form) => [form, world.target.title] as const),
      ...keyForms(world.acme.key).map((form) => [form, world.acme.title] as const),
    ]) {
      const issues = await openFresh(field, `#${form}`);
      await expect.poll(() => firstRow(issues), { message: `#${form}` }).toBe(`Issues: ${title}`);
      expect(
        (await pickerRows(issues)).every((row) => row.startsWith("Issues: ")),
        `#${form} lists only issues`
      ).toBe(true);
    }

    const all = await openRefPicker(field, "[[cache");
    await expect.poll(() => pickerRows(all)).toContain(`Issues: ${world.target.title}`);
    await expect(all.getByRole("group")).toHaveCount(0);

    // A node of another project, found through the search route and written as its address.
    await field.fill("");
    const other = await openRefPicker(field, "#Cross-project");
    await other.getByRole("row", { name: world.other.title }).click();
    await expect(field).toHaveValue(`dispatch://${world.other.key}`);
  } finally {
    await alice.close();
  }
});

test("the picker shows keyword hits before meaning and ignores an abandoned answer", async ({
  browser,
}) => {
  const { acme, host, target, other } = await seedReferenceWorld();
  const context = await asUser(browser, "alice");
  const earlier = Promise.withResolvers<void>();
  const later = Promise.withResolvers<void>();
  const regrouped = Promise.withResolvers<void>();
  const first = issueHit(target);
  const second = issueHit(other);
  const third = issueHit(acme);

  try {
    const page = await context.newPage();
    await page.route(searchPath, async (route) => {
      const url = route.request().url();
      if (isMeaning(url, "navigation")) {
        await earlier.promise;
        // The browser may have closed this request while its answer was held.
        await route.fulfill({ json: searchResponse([first]) }).catch(() => undefined);
      } else if (isMeaning(url, "release")) {
        await later.promise;
        await route.fulfill({ json: searchResponse([second, first]) });
      } else if (isMeaning(url, "deploy")) {
        await regrouped.promise;
        await route.fulfill({ json: searchResponse([third, first]) });
      } else {
        await route.fulfill({ json: searchResponse([first, second]) });
      }
    });
    await page.goto(`/issues/${host.key}/conversation`);
    const field = commentField(page);
    const olderRequest = page.waitForRequest((request) => isMeaning(request.url(), "navigation"));
    const keywordAnswer = page.waitForResponse((response) =>
      isKeywords(response.url(), "navigation")
    );
    const list = await openRefPicker(field, "[[navigation");
    await olderRequest;
    await keywordAnswer;
    // The whole search answers one row and is still held: the two drawn are the keyword half's.
    await expect(pickerChoices(list)).toHaveCount(2);
    await expect(highlightedRow(list)).toContainText(target.title);

    const aborted = page.waitForEvent("requestfailed", {
      predicate: (request) => isMeaning(request.url(), "navigation"),
    });
    await field.fill("[[release");
    await aborted;
    await expect(pickerChoices(list).first()).toContainText(target.title);
    await expect(highlightedRow(list)).toContainText(target.title);

    later.resolve();
    await expect(pickerChoices(list).first()).toContainText(other.title);
    await expect(highlightedRow(list)).toContainText(target.title);
    earlier.resolve();
    await expect(pickerChoices(list)).toHaveCount(2);
    await field.press("Enter");
    await expect(field).toHaveValue(`dispatch://${target.key}`);

    // The whole answer leaves out the row the reader moved the highlight to, so the first row
    // of that answer is highlighted, and it is what Enter takes.
    await openFresh(field, "[[deploy");
    await expect
      .poll(() => pickerRows(list))
      .toEqual([`Issues: ${target.title}`, `Issues: ${other.title}`]);
    await field.press("ArrowDown");
    await expect(highlightedRow(list)).toContainText(other.title);
    regrouped.resolve();
    await expect
      .poll(() => pickerRows(list))
      .toEqual([`Issues: ${acme.title}`, `Issues: ${target.title}`]);
    await expect(highlightedRow(list)).toContainText(acme.title);
    await field.press("Enter");
    await expect(field).toHaveValue(`dispatch://${acme.key}`);
  } finally {
    earlier.resolve();
    later.resolve();
    regrouped.resolve();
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
    await list.getByRole("row", { name: world.target.title }).click();
    await expect(field).toHaveValue(`[the warm one](dispatch://${world.target.key}`);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the one reference world again, and the picker opened nine times in the comment
// composer, six of them over a query the search route answers, holds or fails before the row
// goes on.
test("spaces keep matching queries open, and Escape dismisses the current trigger", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const world = await seedReferenceWorld();
  const alice = await asUser(browser, "alice");
  // Two answers held, to read the list while a request is out: `warm cache`'s, and `12 and`'s,
  // which then holds no row. The whole search of `warm` is held too, so the rows of `warm` are
  // the keyword half's and do not change while the row reads them. Every query is recorded.
  const longer = Promise.withResolvers<void>();
  const emptied = Promise.withResolvers<void>();
  const asked: string[] = [];

  // The controls share one box, the Conversation's comment composer that the two rows above
  // drive, because what each one asserts is the shared field's: the list it closes, the draft
  // it leaves, and the key it hands on to the page.
  try {
    const page = await alice.newPage();
    await page.route(searchPath, async (route) => {
      const url = route.request().url();
      const words = new URL(url).searchParams.get("q") ?? "";
      asked.push(words);
      if (words === "12") {
        await route.fulfill({ json: searchResponse([issueHit(world.acme)]) });
        return;
      }
      if (words === "12 and") {
        await emptied.promise;
        await route.fulfill({ json: searchResponse([]) }).catch(() => undefined);
        return;
      }
      // The keyword half of `cache more` fails, and its whole search stays out, so the one
      // failure the list can say is the keyword half's.
      if (isKeywords(url, "cache more")) {
        await route.fulfill({ json: { code: "INTERNAL", error: "Search failed." }, status: 500 });
        return;
      }
      if (words === "warm cache" || isMeaning(url, "warm") || isMeaning(url, "cache more")) {
        await longer.promise;
      }
      await route.continue().catch(() => undefined);
    });
    // The page's clock, which the absence window below runs, from the load on.
    await page.clock.install();
    await page.goto(`/issues/${world.host.key}/conversation`);
    const field = commentField(page);
    const list = refPicker(page);

    const answered = await openRefPicker(field, "#cache");
    await expect.poll(() => pickerRows(answered)).toContain(`Issues: ${world.target.title}`);
    await field.pressSequentially(" ");
    await expect(list).toBeVisible();
    await expect(field).toHaveValue("#cache ");
    // A search that fails after a space leaves the list open, saying it failed.
    await field.fill("#cache more");
    await expect(list).toContainText(REF_PICKER_WORDS.unreachable);
    await expect(field).toHaveValue("#cache more");
    await field.fill("#vvvnotfound otherunknown");
    await expect(list).toHaveCount(0);
    await expect(field).toHaveValue("#vvvnotfound otherunknown");
    await field.fill("# Release notes");
    await expect(list).toHaveCount(0);
    await expect(field).toHaveValue("# Release notes");

    // While the answer for `warm cache` is out, the list stays open on the rows of `warm`, none
    // of which can be taken; once it answers, its own rows are listed and one is highlighted.
    const warm = await openFresh(field, "[[warm");
    await expect.poll(() => pickerRows(warm)).toContain(`Issues: ${world.target.title}`);
    await expect(highlightedRow(warm)).toHaveCount(1);
    const warmRows = (await pickerRows(warm)).sort();
    const longerOut = page.waitForRequest((request) => isKeywords(request.url(), "warm cache"));
    await field.fill("[[warm cache");
    await longerOut;
    await expect(warm).toBeVisible();
    await expect.poll(async () => (await pickerRows(warm)).sort()).toEqual(warmRows);
    await expect(highlightedRow(warm)).toHaveCount(0);
    longer.resolve();
    await expect(highlightedRow(warm)).toHaveCount(1);
    await expect.poll(() => pickerRows(warm)).toContain(`Issues: ${world.target.title}`);

    // `see #12 and on`: the list stays open on the rows of `12` while the answer for `12 and` is
    // out, closes once that answer holds no row, and leaves the text; it stays shut, and
    // searches nothing, while the reader writes on.
    const twelve = await openFresh(field, "see #12");
    await expect.poll(() => pickerRows(twelve)).toEqual([`Issues: ${world.acme.title}`]);
    const emptyOut = page.waitForRequest((request) => isKeywords(request.url(), "12 and"));
    await field.fill("see #12 and");
    await emptyOut;
    await expect.poll(() => pickerRows(twelve)).toEqual([`Issues: ${world.acme.title}`]);
    emptied.resolve();
    await expect(twelve).toHaveCount(0);
    await expect(field).toHaveValue("see #12 and");
    await field.pressSequentially(" on");
    await expect(field).toHaveValue("see #12 and on");
    // An absence window: a list or a search for `12 and on` would come within the pause tier's
    // wait, so the pause is spent on the page's clock, and once the read after it has come back,
    // such a search has reached the route and what the timers queued has been drawn.
    await spendPageClock(
      page,
      MEANING_PAUSE_MS,
      () => asked.filter((words) => words.startsWith("12 and ")).length,
      0,
      "a search for `12 and on` went out"
    );
    await expect(twelve).toHaveCount(0);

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
    // Once the caret leaves that trigger and comes back, the list opens on it again.
    await field.press("Home");
    await field.press("End");
    await expect(list).toBeVisible();

    // A query nothing answers shows the empty state and no row, so Enter takes nothing: the box
    // types its own line break, as Enter does in this composer, and no address is written. The
    // unit row is useRefPicker.test.tsx's "the list says it is loading, that nothing matches,
    // and that Dispatch is unreachable".
    await field.fill("");
    const empty = await openRefPicker(field, `[[${NO_MATCH}`);
    await expect(empty.getByTestId("ref-picker-empty")).toHaveText(REF_PICKER_WORDS.empty);
    await expect(pickerChoices(empty)).toHaveCount(0);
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
    await field.press(`${await modKey(page)}+k`);
    await expect(page.getByRole("dialog", { name: "Search" })).toBeVisible();
    await expect(page.getByRole("combobox", { name: "Search" })).toBeFocused();
    await expect(page.getByRole("dialog")).toHaveCount(1);
    await expect(list).toHaveCount(0);
    await expect(field).toHaveValue("@ca");
  } finally {
    longer.resolve();
    emptied.resolve();
    await alice.close();
  }
});

// SLOW(>=2s): the one reference world, and the Conversation loaded twice, each time with every
// read of the full agent list, which the @ picker reads while it is open, held or refused.
test("a space keeps @ open while the agent list is out, lists the role once it answers, and says when it failed", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const world = await seedReferenceWorld();
  const alice = await asUser(browser, "alice");
  const isAgentList = (url: URL) => url.pathname === "/api/v1/agents";
  const listed = Promise.withResolvers<void>();
  // The role's token, its hyphen typed as a space.
  const typed = `@${ROLE_TOKEN.replace("-", " ")}`;

  try {
    const page = await alice.newPage();
    await page.route(isAgentList, async (route) => {
      await listed.promise;
      await route.continue().catch(() => undefined);
    });
    await page.goto(`/issues/${world.host.key}/conversation`);
    const field = commentField(page);
    const list = refPicker(page);
    await field.pressSequentially(typed);
    await expect(field).toHaveValue(typed);
    await expect(list).toContainText(REF_PICKER_PARTY_WORDS.loading);
    listed.resolve();
    await expect.poll(() => pickerRows(list)).toEqual([`Roles: ${ROLE_TOKEN}`]);

    const refusedPage = await alice.newPage();
    await refusedPage.route(isAgentList, (route) =>
      route.fulfill({ json: { code: "INTERNAL", error: "The agent list is down." }, status: 500 })
    );
    await refusedPage.goto(`/issues/${world.host.key}/conversation`);
    const refusedField = commentField(refusedPage);
    const refusedList = refPicker(refusedPage);
    await refusedField.pressSequentially(typed);
    await expect(refusedField).toHaveValue(typed);
    await expect(refusedList).toContainText(REF_PICKER_PARTY_WORDS.unreachable);
    await expect(refusedList).toBeVisible();
  } finally {
    listed.resolve();
    await alice.close();
  }
});

// SLOW(>=2s): the one reference world, a second component synced into CORE's architecture, four
// project documents, three live sessions, and the picker opened at two queries.
test("the rows are one list: equal names first, a search hit before a local row, then names the query starts, then the search's order", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const world = await seedReferenceWorld();
  // CORE's architecture gains the component whose name is the query's words.
  await seedFakeGithub({
    [COMPONENT_REPO]: {
      contents: "read",
      files: {
        ...COMPONENT_MODEL,
        "relay-switch.md": "---\ntitle: Relay Switch\n---\nThe switch between two relays.\n",
      },
      installation_id: 101,
    },
  });
  expect((await syncArchitectureSource("CORE", COMPONENT_REPO)).last_error).toBeNull();
  const projectDocument = async (name: string, content: string) =>
    (await createProjectDocument("CORE", { content, name })).artifact;
  const named = await projectDocument("relay-switch.md", "# Relay switch\n\nThe relay switch.\n");
  const runbook = await projectDocument(
    "relay-switch-runbook.md",
    "# Runbook\n\nReset the relay switch.\n"
  );
  const operations = await projectDocument(
    "operations.md",
    `# Operations\n\n${"The relay switch trips. ".repeat(8)}\n`
  );
  const handoff = await projectDocument("handoff.md", "# Handoff\n\nCheck the relay switch.\n");
  await setLiveSessions([
    referenceSession,
    // Its directory alone holds the query's words, which its row's detail shows.
    {
      capabilities: ["steer"],
      dir: "/srv/relay_switch",
      machine_id: "box-night",
      roles: [],
      session_id: "night-shift",
      title: "Night shift",
    },
    // Its name holds the role's token after another word.
    {
      capabilities: ["steer"],
      dir: "/srv/backup",
      machine_id: "box-backup",
      roles: [],
      session_id: "backup-reviewer",
      title: `Backup ${ROLE_TOKEN}`,
    },
  ]);
  const alice = await asUser(browser, "alice");
  const whole = Promise.withResolvers<void>();
  // The search answers the documents in an order that is not the list's, and its whole answer
  // in another, with one more document, so only the list's own ranking gives the rows below.
  const keywordHits = searchResponse([operations, runbook, named].map(documentHit));
  const wholeHits = searchResponse([runbook, handoff, named, operations].map(documentHit));

  try {
    const page = await alice.newPage();
    await page.route(searchPath, async (route) => {
      const url = route.request().url();
      if (isKeywords(url, "relay_switch")) {
        await route.fulfill({ json: keywordHits });
      } else if (isMeaning(url, "relay_switch")) {
        await whole.promise;
        await route.fulfill({ json: wholeHits }).catch(() => undefined);
      } else {
        await route.continue().catch(() => undefined);
      }
    });
    await page.goto(`/issues/${world.host.key}/conversation`);
    const field = commentField(page);

    // A separator, letter case and the file extension do not change the name match.
    const list = await openRefPicker(field, "[[relay_switch");
    const keywordRows = [
      "Documents: relay-switch.md",
      "Components: Relay Switch",
      "Documents: relay-switch-runbook.md",
      "Documents: operations.md",
      "Agents: Night shift",
    ];
    await expect.poll(() => pickerRows(list)).toEqual(keywordRows);
    await expect(list.getByRole("group")).toHaveCount(0);
    await expect(highlightedRow(list)).toContainText("relay-switch.md");
    const wholeAnswer = page.waitForResponse((response) =>
      isMeaning(response.url(), "relay_switch")
    );
    whole.resolve();
    await wholeAnswer;
    await expect
      .poll(() => pickerRows(list))
      .toEqual([...keywordRows.slice(0, 3), "Documents: handoff.md", ...keywordRows.slice(3)]);
    await expect(highlightedRow(list)).toContainText("relay-switch.md");

    // Among the parties: the role whose name is the query comes before the agent whose name
    // only holds it, though agents are listed before roles.
    const parties = await openFresh(field, `@${ROLE_TOKEN}`);
    await expect
      .poll(() => pickerRows(parties))
      .toEqual([`Roles: ${ROLE_TOKEN}`, `Agents: Backup ${ROLE_TOKEN}`]);
  } finally {
    whole.resolve();
    await alice.close();
  }
});

// SLOW(>=2s): the one reference world, eleven more issues so a second project has a twelfth, and
// the live conversation's picker opened once.
test("in the live view, which has no project, a bare number lists that number's issue of every project first", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const world = await seedReferenceWorld();
  // XCORE-2 to XCORE-12, named with no digit, so only its key makes XCORE-12 an answer to `12`.
  let twelfth = world.other;
  for (const word of [
    "alpha",
    "bravo",
    "charlie",
    "delta",
    "echo",
    "foxtrot",
    "golf",
    "hotel",
    "india",
    "juliet",
    "kilo",
  ]) {
    twelfth = await createIssue({ project: "XCORE", title: `Cross ${word}` });
  }
  expect(twelfth.key).toBe("XCORE-12");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/agents/${SESSION_ID}/live`);
    const field = page.getByTestId("agent-composer").locator("textarea");
    await expect(field).toBeVisible();
    await field.pressSequentially("#12");
    const list = refPicker(page);
    await expect
      .poll(async () => (await pickerRows(list)).slice(0, 2).sort())
      .toEqual([`Issues: ${world.acme.title}`, `Issues: ${twelfth.title}`]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the one reference world, and the live conversation's picker held on a longer query.
test("in the live view, a held row cannot be taken: the list says it is loading and Tab stays in the box", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const world = await seedReferenceWorld();
  const alice = await asUser(browser, "alice");
  const longer = Promise.withResolvers<void>();

  try {
    const page = await alice.newPage();
    // Both halves of the search for `cache more` are held; every other search is the server's.
    await page.route(searchPath, async (route) => {
      if (new URL(route.request().url()).searchParams.get("q") !== "cache more") {
        await route.continue().catch(() => undefined);
        return;
      }
      await longer.promise;
      await route
        .fulfill({ json: searchResponse([issueHit(world.target)]) })
        .catch(() => undefined);
    });
    await page.goto(`/agents/${SESSION_ID}/live`);
    const field = page.getByTestId("agent-composer").locator("textarea");
    await expect(field).toBeVisible();
    const list = refPicker(page);
    await field.fill("#cache");
    await expect.poll(() => pickerRows(list)).toContain(`Issues: ${world.target.title}`);

    // The row of `cache` is held while `cache more` is out: none can be taken, the list says it
    // is loading, and Tab neither takes a row nor leaves the box.
    const out = page.waitForRequest((request) => isKeywords(request.url(), "cache more"));
    await field.fill("#cache more");
    await out;
    await expect(list).toContainText(REF_PICKER_WORDS.loading);
    await expect(pickerChoices(list)).toHaveCount(0);
    await field.press("Tab");
    await expect(field).toBeFocused();
    await expect(field).toHaveValue("#cache more");

    // Once `cache more` answers, its row is listed and Enter takes it.
    longer.resolve();
    await expect.poll(() => pickerRows(list)).toEqual([`Issues: ${world.target.title}`]);
    await field.press("Enter");
    await expect(field).toHaveValue(`dispatch://${world.target.key} `);
  } finally {
    longer.resolve();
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

// SLOW(>=2s): a project, an issue and a priority, then the three pages that hold the five boxes
// the writing list leaves without a picker, each written into at every door.
test("each box the writing list leaves without a picker opens none at any door", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A title to edit" });
  const priority = await createPriority({ owner: "alice", title: "Keep one build" });
  const alice = await asUser(browser, "alice");
  const reached = new Set<DispatchWritingBox>();

  try {
    const page = await alice.newPage();
    const list = refPicker(page);
    /** Writes each door into `box` and holds that no list opened. */
    const expectNone = async (name: DispatchWritingBox, box: Locator) => {
      for (const door of ["@", "#", "[["]) {
        await box.fill(`${door}cache`);
        await expect(box).toHaveValue(`${door}cache`);
        // An absence window: a mounted picker draws its list on the keystroke's own render, well
        // inside the pause tier's wait, so the pause is spent on the page's clock, and once the
        // read after it has come back, what the keystroke and the timers queued has been drawn.
        await spendPageClock(page, MEANING_PAUSE_MS, () => list.count(), 0, `${door} in ${name}`);
      }
      reached.add(name);
    };

    // The control: the same door in the priority's description, a covered box on the same page,
    // opens the list, so the reading below can see one. The page's clock, which each absence
    // window runs, from the first load on.
    await page.clock.install();
    await page.goto(`/priorities/${priority.id}`);
    await page.getByRole("textbox", { exact: true, name: "Description" }).click();
    await page.keyboard.type("@cache");
    await expect(list).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(list).toHaveCount(0);

    await page.getByTestId("priority-header").getByRole("heading", { level: 1 }).click();
    await expectNone("priority-title", page.getByRole("textbox", { name: "Title" }));
    await page.keyboard.press("Escape");

    await page.goto("/delivery");
    await expect(page.getByRole("heading", { name: "Set up the delivery timeline" })).toBeVisible();
    await expectNone("delivery-production-jobs", page.getByLabel("Production jobs"));
    await expectNone("delivery-population-authors", page.getByLabel("Population authors"));
    await expectNone("delivery-excluded-repos", page.getByLabel("Excluded repositories"));

    await withIssuePage(page.context(), "alice");
    await page.goto(`/issues/${issue.key}/conversation`);
    await expectIssuePageDrawn(page);
    await editTitleButton(page).click();
    const issueTitle = issueHeader(page).getByRole("textbox", { name: "Issue title" });
    await expectNone("issue-title", issueTitle);
    await page.keyboard.press("Escape");

    // Every box whose rows the list leaves all without a picker is reached here, but Threads'
    // two, which issue-page-threads.e2e.ts reaches with the rest of Threads.
    const covered = new Set(
      DISPATCH_WRITING_BOXES.filter((row) => row.covered).map((row) => row.box)
    );
    const uncovered = DISPATCH_WRITING_BOXES.filter(
      (row) =>
        !covered.has(row.box) &&
        !row.files.some((file) => file.includes("/features/issue-page/threads/"))
    ).map((row) => row.box);
    expect([...reached].sort()).toEqual([...new Set(uncovered)].sort());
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

for (const trigger of ["@", "#", "[["] as const) {
  // SLOW(>=2s): seed two picker targets, open the live spec and wait for the saved reference.
  test(`in the document body the keyboard takes a row of the \`${trigger}\` picker`, async ({
    page,
  }) => {
    const document = await DOCUMENT_PAGES[0].seed(`${ANCHOR}\n`);
    const candidates = new Map<string, string>();
    // The issues `#` and the documents `[[` find by their words, from the search.
    const searched: { id: string; kind: SearchResultKind }[] = [];
    for (const suffix of ["alpha", "beta"]) {
      const title = `Keyboard ${suffix}`;
      if (trigger === "@") {
        candidates.set(`Agents: ${title}`, `dispatch://agent/keyboard-${suffix}`);
      } else if (trigger === "#") {
        const issue = await createIssue({ project: "CORE", title });
        candidates.set(`Issues: ${title}`, `dispatch://${issue.key}`);
        searched.push({ id: issue.key, kind: "issue" });
      } else {
        const { artifact } = await createProjectDocument("CORE", {
          content: "A document the keyboard can pick.\n",
          name: `${title}.md`,
        });
        candidates.set(`Documents: ${artifact.name}`, `dispatch://CORE/artifact/${artifact.slug}`);
        searched.push({ id: artifact.id, kind: "document" });
      }
    }
    // Each is searchable before the row types its words.
    for (const { id, kind } of searched) {
      await searchable("Keyboard", kind, id);
    }
    if (trigger === "@") {
      await setLiveSessions(
        ["alpha", "beta"].map((suffix) => ({
          session_id: `keyboard-${suffix}`,
          title: `Keyboard ${suffix}`,
        }))
      );
    }

    // mentionOptions (packages/dispatch/web/src/features/refs/party-options.ts) sorts agents by
    // last_seen descending, then title. fake-envoy.ts gives these sessions tied timestamps,
    // so alpha precedes beta. Equal search matches follow updated_at desc after the score in
    // packages/envoy/internal/dispatch/api/search.go.
    const expected = trigger === "@" ? [...candidates.keys()] : [...candidates.keys()].reverse();
    // Autosave can make the typed query find this spec and its own issue, which the picker lists
    // after the candidates: the issue, then its spec.
    const autosaved: string[] = [];
    if (trigger !== "@") {
      const host = await getIssue(document.owner.issue);
      autosaved.push(`Issues: ${host.title}`);
      if (trigger === "[[") {
        const spec = await getArtifact(document.id);
        autosaved.push(`Documents: ${spec.name}`);
      }
    }

    await openSpec(page, document.owner.issue, ANCHOR);
    await placeCaret(page, "after", ANCHOR);
    await page.keyboard.press("Enter");
    await page.keyboard.type(`${trigger}Keyboard`);
    const list = refPicker(page);
    const rows = pickerChoices(list);
    const seeded = new Map(
      [...candidates.keys()].map(
        (name) =>
          [
            name,
            rows.filter({
              has: page.getByText(name.slice(name.indexOf(": ") + 2), { exact: true }),
            }),
          ] as const
      )
    );
    // Require the exact candidate prefix, with only the complete host tail allowed after it.
    await expect
      .poll(async () => doorRowsFault(await pickerRows(list), expected, autosaved), {
        message: `the ${trigger} door's rows`,
      })
      .toBeUndefined();
    await expect(rows.first()).toHaveAttribute("aria-selected", "true");
    await page.keyboard.press("ArrowDown");
    await expect(rows.nth(1)).toHaveAttribute("aria-selected", "true");
    if (trigger === "[[") {
      const holderName = (await pickerRows(list)).find((name) => candidates.has(name));
      const holder = seeded.get(holderName ?? "");
      if (holder === undefined) throw new Error("The picker lists no seeded document");
      const parts = list.locator('[data-ref-kind="document-block"]');
      await holder.getByRole("button", { name: "Blocks" }).click();
      await expect(parts.first()).toBeVisible();
      await expect(documentEditor(page)).toBeFocused();
      await page.keyboard.press("ArrowLeft");
      await expect(parts).toHaveCount(0);
      for (const row of seeded.values()) await expect(row).toBeVisible();
    }
    // The exact candidate prefix keeps the second row a candidate even if the host tail arrives later.
    const pickedName = (await pickerRows(list))[1];
    const picked = candidates.get(pickedName);
    const intended = seeded.get(pickedName);
    if (picked === undefined || intended === undefined) {
      throw new Error("The picker lists fewer than two seeded references");
    }
    const bound = await settledValue("the editor picker's row count", () => rows.count());
    for (let moves = 0; moves < bound; moves++) {
      const selected = await settledState("the editor picker's selected row", [
        ["target", intended.and(highlightedRow(list))],
        ["another row", highlightedRow(list)],
      ]);
      if (selected === "target") break;
      await page.keyboard.press("ArrowDown");
    }
    await expect(intended).toHaveAttribute("aria-selected", "true");
    await page.keyboard.press("Enter");
    await expect(list).toHaveCount(0);
    await expect.poll(() => savedDocument(page, document), { timeout: 10_000 }).toContain(picked);
  });
}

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
    await expect(list.getByRole("row", { name: /^Route reachable\b/u })).toBeVisible();
    await expect(list.getByRole("row", { name: /^Route (dotted|colon)\b/u })).toHaveCount(0);

    await openSpec(page, world.host.key, ANCHOR);
    await placeCaret(page, "after", ANCHOR);
    await page.keyboard.press("Enter");
    await page.keyboard.type("@Route");
    const documentList = refPicker(page);
    const dotted = documentList.getByRole("row", { name: /^Route dotted\b/u });
    await expect(dotted).toBeVisible();
    await expect(documentList.getByRole("row", { name: /^Route colon\b/u })).toBeVisible();
    await dotted.click();
    await expect
      .poll(async () => (await getArtifactText(world.host.primary_artifact_id)).markdown)
      .toContain("dispatch://agent/route.session");
  } finally {
    await alice.close();
  }
});
