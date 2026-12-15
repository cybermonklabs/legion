/** @stack real the server's search hits; the server's answer for the query */
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  createProjectDocument,
  resolveAsk,
} from "./api";
import { documentEditor } from "./editor";
import { modKey } from "./keyboard-palette";
import { commentField, openRefPicker } from "./ref-picker";
import { expectIssueReference } from "./reference-surfaces";
import {
  openSearchFromRail,
  searchable,
  searchPath,
  searchSession,
  searchTerm,
  seedSearchFixture,
} from "./search";
import { expect, test } from "./test";
import { asUser } from "./users";

/**
 * The search palette, in the rows whose claim is what the index found: the grouped hits and
 * their marks, an ask hit's own answer, and the two routes a hit opens. The keyboard-hints row
 * is here too: it is read in the desktop and the phone configurations at once, and a stubbed
 * row runs in one of them. So is the row of a search the server cut at its bound, whose claim
 * is how many requests the app sends for it. What the palette draws over one fixed answer is in
 * `search.stub.e2e.ts`, and the fixture both files read is in `search.ts`.
 */

test("Ctrl+K opens the palette, grouped results navigate a document to its highlighted term", async ({
  browser,
}) => {
  const fixture = await seedSearchFixture();
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.goto("/");
    await expect(page.getByRole("button", { name: /^search/i })).toBeVisible();
    await page.locator("body").focus();
    await page.keyboard.press("Control+k");

    const dialog = page.getByRole("dialog", { name: "Search" });
    const search = page.getByRole("combobox", { name: "Search" });
    await expect(dialog).toBeVisible();
    await expect(search).toBeFocused();
    await search.fill(searchTerm);

    const options = dialog.getByRole("option");
    // Three rows, grouped by owner: the comment, under its own issue, and the issue whose spec
    // holds the term (an issue's keyword vector carries its primary document's text), with that
    // document just below it. Which group comes first is not asserted: the comment's short text
    // holds the term once and the issue's longer one twice, and which of the two BM25 scores
    // higher depends on the average length of every item in the database, which the other specs
    // of the run change.
    await expect(options).toHaveCount(3);
    const rowIDs = await options.evaluateAll((all) => all.map((option) => option.id));
    expect(rowIDs.filter((id) => id.startsWith("search-option-comment-"))).toHaveLength(1);
    const issueAt = rowIDs.indexOf(`search-option-issue-${fixture.firstIssueKey}`);
    expect(issueAt).toBeGreaterThanOrEqual(0);
    const issueResult = dialog.locator(`#search-option-issue-${fixture.firstIssueKey}`);
    await expect(issueResult).toBeVisible();
    const documentResult = dialog.getByRole("option", { name: /^doc spec\.md / });
    await expect(documentResult).toBeVisible();
    await expect(documentResult.locator("mark")).toHaveText([searchTerm, searchTerm]);
    await expect(dialog.locator('[role="presentation"]')).toHaveCount(2);
    await expect(
      dialog.locator('[role="presentation"][aria-label="CORE-1: Navigation instruments"]')
    ).toBeVisible();
    await expect(
      dialog.locator('[role="presentation"][aria-label="CORE-2: Other work"]')
    ).toBeVisible();

    const documentID = await documentResult.getAttribute("id");
    expect(documentID).not.toBeNull();
    expect(rowIDs[issueAt + 1], "the document stands just below its own issue").toBe(documentID);
    // Down from the first row to the document, up to its issue and back down to the document.
    for (let row = 0; row < issueAt + 1; row++) {
      await search.press("ArrowDown");
    }
    await expect(search).toHaveAttribute("aria-activedescendant", documentID as string);
    await search.press("ArrowUp");
    await expect(search).toHaveAttribute(
      "aria-activedescendant",
      `search-option-issue-${fixture.firstIssueKey}`
    );
    await search.press("ArrowDown");
    await expect(search).toHaveAttribute("aria-activedescendant", documentID as string);
    await search.press("Enter");

    await expect(page).toHaveURL(
      new RegExp(`/issues/${fixture.firstIssueKey}/spec\\?q=${searchTerm}$`)
    );
    const editor = documentEditor(page);
    await expect(editor).toContainText(searchTerm);
    await expect(editor).toBeInViewport();
    await expect
      .poll(() =>
        page.evaluate(() => {
          // Playwright's TypeScript context lacks CSS Highlight API declarations.
          const css = CSS as unknown as { highlights?: Map<string, Highlight> };
          const highlights = css.highlights?.get("dispatch-search");
          return (
            highlights !== undefined &&
            [...highlights].some((range) => range.toString() === "astrolabe")
          );
        })
      )
      .toBe(true);
    await expect(dialog).toHaveCount(0);

    // The project's user agent names no Mac, so `$mod` is Control and Cmd+K is no key here (the
    // Mac user agent rows of `keyboard-palette.e2e.ts` read Cmd+K).
    await page.keyboard.press("Control+k");
    await expect(dialog).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("a search term lists marked document, comment, ask, and issue-title results in issue groups", async ({
  browser,
}) => {
  await seedSearchFixture();
  const titleIssue = await createIssue({ project: "CORE", title: "Astrolabe calibration" });
  const ask = await createAsk(
    titleIssue.key,
    { question: "Who calibrates the astrolabe?" },
    searchSession
  );
  // The issue and the ask are two of the rows the term finds, so each is searchable before the
  // row types it. The fixture has waited for its own three.
  await searchable(searchTerm, "issue", titleIssue.key);
  await searchable(searchTerm, "ask", ask.id);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openSearchFromRail(page, false);
    const search = page.getByRole("combobox", { name: "Search" });
    await search.fill(searchTerm);

    // Scoped to the palette: inbox rows carry a priority <select> whose options share the role.
    const dialog = page.getByRole("dialog", { name: "Search" });
    const options = dialog.getByRole("option");
    // Five rows: the four the term is marked in, and CORE-1, which the term reached through
    // its spec (an issue's keyword vector carries its primary document's text) and whose own
    // title never held it, so its row marks nothing.
    await expect(options).toHaveCount(5);
    for (const name of [/^issue Astrolabe calibration/, /^doc /, /^comment /, /^ask /]) {
      const option = dialog.getByRole("option", { name });
      await expect(option).toHaveCount(1);
      await expect(option.locator("mark").first()).toHaveText(/astrolabe/i);
    }
    const foundByItsSpec = dialog.getByRole("option", { name: /^issue Navigation instruments/ });
    await expect(foundByItsSpec).toHaveCount(1);
    await expect(foundByItsSpec.locator("mark")).toHaveCount(0);
    await expect(dialog.locator('[role="presentation"]')).toHaveCount(3);
    await expect(
      dialog.locator('[role="presentation"][aria-label="CORE-4: Astrolabe calibration"]')
    ).toBeVisible();
  } finally {
    await context.close();
  }
});

test("an ask hit says whether it is answered, and an answered one shows its latest answer, who gave it and the options chosen", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Planetarium" });
  const answered = await createAsk(
    issue.key,
    {
      options: [{ label: "Brass" }, { label: "Steel" }],
      question: "Which orrery frame do we keep?",
    },
    searchSession
  );
  const resolved = await createAsk(
    issue.key,
    { question: "Should the orrery gears be oiled?" },
    searchSession
  );
  const unanswered = await createAsk(
    issue.key,
    { question: "Who winds the orrery?" },
    searchSession
  );
  const first = await answerAsk(answered.id, {
    expected_edited_at: null,
    selected: ["Brass"],
    text: "Keep the brass one.",
  });
  expect(first.answer).not.toBeNull();
  // A long last answer with a word only its end holds: the hit carries the answer's start
  // alone, so that word never reaches the option or its accessible name.
  const longAnswer = `Keep the steel one after all. ${"The steel frame holds its true under a heavy load and wants no polish between voyages. ".repeat(30)}zenithward`;
  expect(longAnswer.length).toBeGreaterThan(2000);
  await answerAsk(answered.id, {
    expected_answer_at: first.answer?.at,
    expected_edited_at: null,
    selected: [],
    text: longAnswer,
  });
  await resolveAsk(
    resolved.id,
    { kind: "resolved", reason: "Settled in the spec." },
    searchSession
  );
  // The three asks are the rows `orrery` finds, so each is searchable before the row types it.
  for (const ask of [answered, resolved, unanswered]) {
    await searchable("orrery", "ask", ask.id);
  }
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openSearchFromRail(page, false);
    await page.getByRole("combobox", { name: "Search" }).fill("orrery");

    const dialog = page.getByRole("dialog", { name: "Search" });
    await expect(dialog.getByRole("option")).toHaveCount(3);
    await expect(dialog.getByRole("option", { name: /^ask / })).toHaveCount(3);

    const answeredHit = dialog.getByRole("option").filter({ hasText: "Which orrery frame" });
    await expect(answeredHit).toContainText("Answered");
    await expect(answeredHit).toContainText("alice");
    await expect(answeredHit).toContainText("No option chosen");
    await expect(answeredHit).toContainText("Keep the steel one after all.");
    await expect(answeredHit).not.toContainText("zenithward");
    // The option's name is all its text: the excerpt, the status line and the answer's start
    // (`ANSWER_PREVIEW_CHARS` beside `AskHitStatus`), well under the 2,000-character answer.
    await expect(answeredHit).toHaveAccessibleName(/^ask /u);
    await expect(answeredHit).not.toHaveAccessibleName(/zenithward/u);
    await expect(answeredHit).toHaveAccessibleName(/^[\s\S]{1,600}$/u);
    await expect(answeredHit).not.toContainText("Keep the brass one.");
    await expect(answeredHit).not.toContainText("Chose Brass");

    const resolvedHit = dialog.getByRole("option").filter({ hasText: "orrery gears" });
    await expect(resolvedHit).toContainText("Closed, no answer");
    await expect(resolvedHit).toContainText("Resolved by");
    await expect(resolvedHit).not.toContainText("Answered");

    // The server's snippet drops the question's leading stop word.
    const openHit = dialog.getByRole("option").filter({ hasText: "winds the orrery" });
    await expect(openHit).toContainText("Open");
    await expect(openHit).not.toContainText("Answered");
  } finally {
    await context.close();
  }
});

// A search for an issue's key, the commonest search there is, over the marks Postgres itself
// writes: ts_headline marks `CORE-1` as `<b>CORE</b><b>-1</b>`, inside an address and as a bare key
// alike, so no fixture of this suite decides the shape the palette draws. Each hit that cites the
// issue reads as its status mark and its key, its title in its accessible name, with no address
// left, and the key is marked whole: it is drawn in place of the words the server marked, so no
// character of it is one the server matched.
test("a search for an issue key names the issue in every hit that cites it, marked whole", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const cited = await createIssue({ project: "CORE", title: "Gyroscope alignment" });
  const citing = await createIssue({ project: "CORE", title: "Bench work" });
  const comment = await createComment(citing.key, {
    body: `Tracked as dispatch://${cited.key} since Monday.`,
  });
  const message = await createMessage(
    citing.key,
    { body: `Tracked as ${cited.key} since Monday.` },
    searchSession
  );
  // The comment and the message are the rows the key finds, so each is searchable before the row
  // types it.
  await searchable(cited.key, "comment", comment.id);
  await searchable(cited.key, "message", message.id);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openSearchFromRail(page, false);
    await page.getByRole("combobox", { name: "Search" }).fill(cited.key);
    const dialog = page.getByRole("dialog", { name: "Search" });
    for (const name of [/^comment /, /^message /]) {
      const hit = dialog.getByRole("option", { name });
      await expect(hit).toHaveCount(1);
      await expect(hit.locator("mark")).toHaveText([cited.key]);
      await expectIssueReference(hit.locator("[data-dispatch-ref]"), cited);
      await expect(hit.locator("[data-dispatch-ref] mark")).toHaveCount(1);
      await expect(hit).not.toContainText("dispatch://");
      // A body the headline window holds whole is the hit whole, its stop included
      // (`pmdoc.SearchSnippet`), which ts_headline alone drops.
      await expect(hit).toContainText(`Tracked as ${cited.key} since Monday.`);
    }
  } finally {
    await context.close();
  }
});

// One renderer: a hit reads its text the way the comment it came from reads it. A key the
// writer put in a code span is code in the comment, so it names nothing in the hit either; and a
// link whose words the writer wrote shows those words, never the link's markdown with the
// target's name drawn inside it. Postgres cuts a hit's fragment where its own parser finds a
// word, so a fragment can start inside the backticks or the brackets the source wrote.
test("a search hit draws no reference the comment it quotes holds in code, and no worded link's markdown", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const cited = await createIssue({ project: "CORE", title: "Gyroscope alignment" });
  const citing = await createIssue({ project: "CORE", title: "Bench work" });
  const codeSpan = await createComment(citing.key, {
    body: `Run \`${cited.key}\` locally tagcodespan.`,
  });
  const wordedLink = await createComment(citing.key, {
    body: `See [the gyroscope](dispatch://${cited.key}) now tagworded.`,
  });
  // Each comment is the row its query below finds, so each is searchable before the row types it.
  await searchable("CORE tagcodespan", "comment", codeSpan.id);
  await searchable("CORE tagworded", "comment", wordedLink.id);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openSearchFromRail(page, false);
    const box = page.getByRole("combobox", { name: "Search" });
    const dialog = page.getByRole("dialog", { name: "Search" });

    await box.fill("CORE tagcodespan");
    const code = dialog.getByRole("option", { name: /tagcodespan/ });
    await expect(code).toHaveCount(1);
    await expect.soft(code.locator("[data-dispatch-ref]")).toHaveCount(0);
    await expect.soft(code).not.toContainText(cited.title);

    await box.fill("CORE tagworded");
    const worded = dialog.getByRole("option", { name: /tagworded/ });
    await expect(worded).toHaveCount(1);
    await expect.soft(worded).not.toContainText("](");
    await expect.soft(worded).not.toContainText(cited.title);
  } finally {
    await context.close();
  }
});

// A search hit draws a cut of the body it was found in, so the `<!-- legion: … -->` footer an
// agent appends to a comment, which the body itself draws as nothing, must not come back as
// literal text in the hit's row either. The comment is short, so the hit's snippet holds the
// whole body, footer and all, and the row reads the snippet's tree.
test("a search hit of a comment that ends in Legion's footer shows the comment's words and no footer text", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Bench work" });
  const comment = await createComment(
    issue.key,
    {
      body: '**Sextant** calibration notes tagfooter\n\n<!-- legion: {"session":"s-search","phase":"implement"} -->',
    },
    searchSession
  );
  // The comment is the row `tagfooter` finds, so it is searchable before the row types it.
  await searchable("tagfooter", "comment", comment.id);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openSearchFromRail(page, false);
    const box = page.getByRole("combobox", { name: "Search" });
    const dialog = page.getByRole("dialog", { name: "Search" });

    await box.fill("tagfooter");
    const hit = dialog.getByRole("option", { name: /tagfooter/ });
    await expect(hit).toHaveCount(1);
    await expect(hit.locator("strong")).toHaveText("Sextant");
    await expect(hit).toContainText("calibration notes");
    await expect.soft(hit).not.toContainText("<!--");
    await expect.soft(hit).not.toContainText("legion:");
  } finally {
    await context.close();
  }
});

// The reference picker of a writing box lists the same comment hit of the search route, through
// the `[[` door, which searches every kind (`#` lists issues alone), and its row draws the
// comment's plain words from snippet_tree with no text of Legion's footer.
test("a reference picker row of a comment that ends in Legion's footer shows the comment's words and no footer text", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Bench work" });
  const comment = await createComment(
    issue.key,
    {
      body: '**Sextant** calibration notes pickerfooter\n\n<!-- legion: {"session":"s-search","phase":"implement"} -->',
    },
    searchSession
  );
  // `[[pickerfooter` finds the comment by its words, so it is searchable before the row types them.
  await searchable("pickerfooter", "comment", comment.id);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const list = await openRefPicker(commentField(page), "[[pickerfooter");
    const hit = list.getByRole("option", { name: /pickerfooter/ });
    await expect(hit).toHaveCount(1);
    // Wait for PlainText to project snippet_tree (the bold `**` gone), not just the fallback label.
    await expect(hit).toContainText("Sextant calibration notes pickerfooter");
    await expect.soft(hit).not.toContainText("<!--");
    await expect.soft(hit).not.toContainText("legion:");
  } finally {
    await context.close();
  }
});

// The same rule where Postgres's window cuts the text rather than trims a short one: a code span
// and a worded link each longer than the 24-word window, with the match inside them, so
// `ts_headline` starts and ends its fragment inside the construct (measured 2026-11-13:
// `eleven ... twenty <b>CORE</b>-1 one ... twelve`, the backticks and brackets both outside it).
// The server reads the fragment back out of the text it cut (`pmdoc.SearchSnippet`), so the hit
// holds the code as code and the link as its writer's words; and a short body whose headline
// lost the scheme of an address (`person/alice first`) reads the whole address again.
// SLOW(>=2s): three seeded comments and three searches.
test("a search hit cut inside a code span, a worded link or an address reads as the text it quotes", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const cited = await createIssue({ project: "CORE", title: "Gyroscope alignment" });
  const citing = await createIssue({ project: "CORE", title: "Bench work" });
  const words =
    "one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen " +
    "sixteen seventeen eighteen nineteen twenty";
  const spanComment = await createComment(citing.key, {
    body: `Before it: \`${words} ${cited.key} tagcutspan ${words}\` after it.`,
  });
  const linkComment = await createComment(citing.key, {
    body: `Before it: [${words} tagcutlink ${words}](dispatch://${cited.key}) after it.`,
  });
  const addressComment = await createComment(citing.key, {
    body: "Ask dispatch://person/alice first tagcutaddress.",
  });
  // Each comment is the row its query below finds, so each is searchable before the row types it.
  await searchable("tagcutspan", "comment", spanComment.id);
  await searchable("tagcutlink", "comment", linkComment.id);
  await searchable("tagcutaddress", "comment", addressComment.id);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openSearchFromRail(page, false);
    const box = page.getByRole("combobox", { name: "Search" });
    const dialog = page.getByRole("dialog", { name: "Search" });

    await box.fill("tagcutspan");
    const code = dialog.getByRole("option", { name: /tagcutspan/ });
    await expect(code).toHaveCount(1);
    await expect.soft(code.locator("code")).toContainText(`${cited.key} tagcutspan`);
    await expect.soft(code.locator("[data-dispatch-ref]")).toHaveCount(0);
    await expect.soft(code).not.toContainText(cited.title);

    await box.fill("tagcutlink");
    const worded = dialog.getByRole("option", { name: /tagcutlink/ });
    await expect(worded).toHaveCount(1);
    await expect
      .soft(worded.locator(`[data-dispatch-ref="dispatch://${cited.key}"]`))
      .toContainText("tagcutlink");
    await expect.soft(worded).not.toContainText("](");
    await expect.soft(worded).not.toContainText(cited.title);

    await box.fill("tagcutaddress");
    const address = dialog.getByRole("option", { name: /tagcutaddress/ });
    await expect(address).toHaveCount(1);
    await expect.soft(address).toContainText("Ask dispatch://person/alice first");
  } finally {
    await context.close();
  }
});

// The same pass, held to what the link pass links, over Postgres's own marks. A mark stays on the
// words exactly as the server sent it, and only a title drawn in place of those words is marked,
// whole: `ts_headline` marks `<b>SHA</b>-256`, `<b>UTF</b>-8`, `#<b>general</b>`, `#<b>1234</b>`,
// `<b>COVID</b>-19` and, for an issue that does not exist, `<b>CORE</b>-99`, and none of those is a
// reference that links, so each keeps the mark the server sent. The `COVID-19` body also cites an
// issue that does exist, so the link pass runs over it and its filter is what holds the mark. The
// query `CORE` marks `<b>CORE</b>-1` of that issue, which links and reads as the issue's name, and
// the name is marked whole. Each body fits the headline window, so each hit is its whole body
// (`pmdoc.SearchSnippet`), and the rows find their hit by words of it.
// SLOW(>=2s): seven seeded comments and seven searches, each answered by Postgres's headline.
test("a search mark stays as the server sent it, and a reference it falls in that links reads as its name marked whole", async ({
  browser,
}) => {
  // Each soft read that fails waits out its own 15 s, and a run against a wrong pass should name
  // every body whose marks moved, so the row has room for all twelve.
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Bench work" });
  const missing = "CORE-99";
  const bodies = [
    {
      query: "sha",
      text: "We hash every upload with SHA-256 before it reaches the bucket on the storage side.",
      marks: ["SHA"],
      refs: 0,
      shows: "SHA-256",
    },
    {
      query: "utf",
      text: "Store every name as UTF-8 throughout the pipeline so nothing is lost on the way.",
      marks: ["UTF"],
      refs: 0,
      shows: "UTF-8",
    },
    {
      query: "general",
      text: "The question was posted in #general this morning by the person who owns the board.",
      marks: ["general"],
      refs: 0,
      shows: "#general",
    },
    {
      query: "1234",
      text: "We merged the fix in PR #1234 for the patch release that shipped last week.",
      marks: ["1234"],
      refs: 0,
      shows: "#1234",
    },
    {
      query: "CORE",
      text: `The release is blocked on ${missing} until the vendor answers our question on Friday.`,
      marks: ["CORE"],
      refs: 0,
      shows: missing,
    },
    {
      query: "covid",
      text: `The COVID-19 notice that ${issue.key} tracks goes out to every office on Monday morning.`,
      marks: ["COVID"],
      refs: 1,
      shows: "COVID-19",
    },
  ];
  const commentIds = new Map<string, string>();
  for (const body of bodies) {
    commentIds.set(body.query, (await createComment(issue.key, { body: body.text })).id);
  }
  const launch = await createComment(issue.key, {
    body: `The launch is waiting on ${issue.key} until the vendor answers our question on Friday.`,
  });
  // Each comment is the row its query below finds, so each is searchable before the row types it.
  for (const [query, id] of commentIds) {
    await searchable(query, "comment", id);
  }
  await searchable("CORE", "comment", launch.id);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openSearchFromRail(page, false);
    const search = page.getByRole("combobox", { name: "Search" });
    const dialog = page.getByRole("dialog", { name: "Search" });
    for (const body of bodies) {
      await search.fill(body.query);
      const hit = dialog.getByRole("option", { name: /^comment / }).filter({ hasText: body.shows });
      await expect(hit, body.query).toHaveCount(1);
      // Soft, so a run names every body whose marks moved rather than the first alone.
      await expect.soft(hit.locator("mark"), body.query).toHaveText(body.marks);
      await expect.soft(hit.locator("[data-dispatch-ref]"), body.query).toHaveCount(body.refs);
    }
    // The query that marks a part of a real key, which the link pass links.
    await search.fill("CORE");
    const linked = dialog
      .getByRole("option", { name: /^comment / })
      .filter({ hasText: "is waiting on" });
    await expect(linked).toHaveCount(1);
    await expect(linked.locator("mark")).toHaveText([issue.key]);
    await expect(linked.locator("[data-dispatch-ref] mark")).toHaveCount(1);
  } finally {
    await context.close();
  }
});

// The same rule over references that link while the page does not yet know whether their targets
// exist. `ts_headline` marks only `CORE` of `dispatch://<b>CORE</b>-1`, `dispatch://<b>CORE</b>-99`
// and `dispatch://<b>CORE</b>-1/artifact/no-such-doc-md`, and `CORE/component/nope` whole of
// `dispatch://<b>CORE/component/nope</b>` (measured on the pod's Postgres 18, 2026-11-14); each is
// a reference the link pass links, so each link holds the server's marks. Wherever the words are
// drawn they keep those marks as sent: the issue's address while its summary is held, then the
// issue that does not exist, the document that does not exist and the component of a project with
// no architecture, which stay words with no link. Only the issue, once it answers, is marked,
// and whole: its key, after its status mark.
// SLOW(>=2s): two seeded comments, two searches, and a summary read held until the row lets go.
test("a search mark inside a reference stays on the words as the server sent it, and marks only a title whole", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Bench work" });
  const missingIssue = "dispatch://CORE-99";
  const missingDocument = `dispatch://${issue.key}/artifact/no-such-doc-md`;
  const missingComponent = "dispatch://CORE/component/nope";
  const referencing = await createComment(issue.key, {
    body: `Compare dispatch://${issue.key}, ${missingIssue} and ${missingDocument} before the quokka review.`,
  });
  const componentNote = await createComment(issue.key, { body: `See ${missingComponent} here.` });
  // Each comment is the row its query below finds, so each is searchable before the row types it.
  await searchable("CORE", "comment", referencing.id);
  await searchable("CORE/component/nope", "comment", componentNote.id);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    const summaryHeld = Promise.withResolvers<void>();
    await page.route(new RegExp(`/api/v1/issues/${issue.key}/summary$`), async (route) => {
      await summaryHeld.promise;
      await route.continue();
    });
    await openSearchFromRail(page, false);
    const search = page.getByRole("combobox", { name: "Search" });
    const dialog = page.getByRole("dialog", { name: "Search" });

    await search.fill("CORE");
    const hit = dialog.getByRole("option", { name: /^comment / }).filter({ hasText: "quokka" });
    await expect(hit).toHaveCount(1);
    // The issue's title has not come, so its address is words, marked where the server marked it.
    await expect(hit.locator(`[data-dispatch-ref="dispatch://${issue.key}"]`)).toHaveText(
      `dispatch://${issue.key}`
    );
    await expect(hit.locator("mark")).toHaveText(["CORE", "CORE", "CORE"]);

    summaryHeld.resolve();
    await expect(hit.locator("mark")).toHaveText([issue.key, "CORE", "CORE"]);
    await expectIssueReference(hit.locator(`[data-dispatch-ref="dispatch://${issue.key}"]`), issue);
    await expect(hit.locator("[data-dispatch-missing]")).toHaveText([
      missingIssue,
      missingDocument,
    ]);
    await expect(hit.locator("[data-dispatch-missing][href]")).toHaveCount(0);
    await expect(hit.locator("[data-dispatch-ref]")).toHaveCount(1);

    await search.fill("CORE/component/nope");
    const component = dialog
      .getByRole("option", { name: /^comment / })
      .filter({ hasText: missingComponent });
    await expect(component).toHaveCount(1);
    await expect(component.locator("mark")).toHaveText(["CORE/component/nope"]);
    await expect(component.locator("[data-dispatch-missing]")).toHaveText([missingComponent]);
    await expect(component.locator("[data-dispatch-missing][href]")).toHaveCount(0);
    await expect(component.locator("[data-dispatch-ref]")).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// The same rule over the link a document stores for the autolink `<dispatch://K>`,
// `[dispatch://K](dispatch://K)`. `ts_headline` marks the key in the link's words and in its
// address alike: searched for `CORE`, `See [dispatch://CORE-1](dispatch://CORE-1) since Monday.`
// answers `<b>CORE</b>-1](dispatch://<b>CORE</b>-1) since Monday`, which the server widens back
// to the whole link (`pmdoc.SearchSnippet`), and `See [the design](dispatch://CORE-1) since
// Tuesday.` answers `design](dispatch://<b>CORE</b>-1) since Tuesday`, no word of the link marked
// (measured on the pod's Postgres 18, 2026-11-14). The server keeps a mark on the words alone and
// the address as stored (`pmdoc.DisplaySnippetJSON`), so the autolink is still a reference to
// the issue and reads as its status mark and its key, the key marked whole; and the worded link
// keeps its words, unmarked, as a reference to the same issue. The palette is a `control` host, so
// neither is a live link.
// SLOW(>=2s): two seeded project documents and a search answered by Postgres's headline.
test("a search hit on a stored autolink's key reads as the issue it links to, and a worded link keeps its words", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Bench work" });
  const autolinkNotes = await createProjectDocument("CORE", {
    content: `See <dispatch://${issue.key}> since Monday.\n`,
    name: "Autolink notes",
  });
  const wordedNotes = await createProjectDocument("CORE", {
    content: `See [the design](dispatch://${issue.key}) since Tuesday.\n`,
    name: "Worded notes",
  });
  // The two documents are the rows `CORE` finds, so each is searchable before the row types it.
  await searchable("CORE", "document", autolinkNotes.artifact.id);
  await searchable("CORE", "document", wordedNotes.artifact.id);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openSearchFromRail(page, false);
    await page.getByRole("combobox", { name: "Search" }).fill("CORE");
    const dialog = page.getByRole("dialog", { name: "Search" });

    const autolink = dialog.getByRole("option", { name: /^doc / }).filter({ hasText: "Monday" });
    await expect(autolink).toHaveCount(1);
    await expectIssueReference(
      autolink.locator(`[data-dispatch-ref="dispatch://${issue.key}"]`),
      issue
    );
    await expect(autolink.locator("mark")).toHaveText([issue.key]);
    await expect(autolink.locator("[data-dispatch-ref] mark")).toHaveCount(1);
    await expect(autolink).toContainText(`See ${issue.key} since Monday.`);
    await expect(autolink).not.toContainText("dispatch://");

    const worded = dialog.getByRole("option", { name: /^doc / }).filter({ hasText: "Tuesday" });
    await expect(worded).toHaveCount(1);
    await expect(worded.locator(`[data-dispatch-ref="dispatch://${issue.key}"]`)).toHaveText(
      "the design"
    );
    await expect(worded.locator("mark")).toHaveCount(0);
    await expect(worded).toContainText("See the design since Tuesday.");
    await expect(worded).not.toContainText("](");
    await expect(worded).not.toContainText(issue.title);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a seeded project document, issue and message, and the two routes the palette's
// hits open - a Conversation turn and the document, which mounts its editor.
test("a project-document hit is grouped under the document and opens it; a message hit opens its Conversation turn", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const document = await createProjectDocument("CORE", {
    content: "# Design notes\n\nThe sextant sights the horizon.\n",
    name: "Design notes",
  });
  const issue = await createIssue({ project: "CORE", title: "Sextant work" });
  const message = await createMessage(
    issue.key,
    { body: "Sextant calibration done." },
    searchSession
  );
  // The document, the issue and the message are the rows `sextant` finds, so each is searchable
  // before the row types it.
  await searchable("sextant", "document", document.artifact.id);
  await searchable("sextant", "issue", issue.key);
  await searchable("sextant", "message", message.id);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await openSearchFromRail(page, false);
    const search = page.getByRole("combobox", { name: "Search" });
    await search.fill("sextant");

    const dialog = page.getByRole("dialog", { name: "Search" });
    await expect(dialog.getByRole("option")).toHaveCount(3);
    await expect(
      dialog.locator('[role="presentation"][aria-label="CORE: Design notes"]')
    ).toBeVisible();
    await expect(
      dialog.locator('[role="presentation"][aria-label="CORE: Design notes"]')
    ).not.toHaveAttribute("data-status");
    await expect(
      page.locator(`[role="presentation"][aria-label="${issue.key}: Sextant work"]`)
    ).toHaveAttribute("data-status", "triage");

    await dialog.getByRole("option", { name: /^message / }).click();
    await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/messages/${message.id}$`));
    await expect(page.getByRole("tab", { name: "Conversation" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await expect(
      page.getByRole("list", { name: "Conversation turns" }).locator('li[aria-current="true"]')
    ).toContainText("Sextant calibration done.");

    // The palette opens on the page the reader is already on: Ctrl+K, not another load.
    await page.keyboard.press(`${await modKey(page)}+k`);
    await page.getByRole("combobox", { name: "Search" }).fill("sextant");
    await dialog.getByRole("option", { name: /^doc / }).click();
    await expect(page).toHaveURL(
      new RegExp(`/projects/CORE/documents/${document.artifact.slug}\\?q=sextant$`)
    );
    await expect(documentEditor(page)).toContainText("sextant");
  } finally {
    await context.close();
  }
});

// A search statement that runs past the server's 15 s bound answers `503 SEARCH_TIMEOUT`, and
// sending it again on its own costs the database the bound again and finds nothing more, so the
// app never does: the query retry policy skips automatic retry for it (`isSearchTimeout`, which
// `isRetryableQueryError` exempts, web/src/api/client.ts), where it retries every other failure
// that function counts retryable twice, or `503 EVENT_HEAD_UNAVAILABLE` for as long as it lasts
// (`queryRetry`), and no focus of the tab, return of the network, interval or refresh of the live
// feed sends it either (`heldAfterSearchTimeout`, both in web/src/api/query-client.ts). A reader's
// Retry, a palette reopened and the words typed, the words typed again or a changed query is a
// new search.
//
// The route answers every search of the term itself: no seeding makes a statement run 15 s. The
// bar sends two searches of it (`useTieredSearch`): the keystroke's, which asks for the keyword
// leg alone (`keywords_only=true`, on /api/v1/search/results), and the pause's, which asks for
// meaning too (/api/v1/search). The list is the keystroke's until the pause's search has an
// answer, which it never has here, so "Search failed." and its Retry are the keystroke's, and
// the requests counted are that search's. The bar draws the failure only once the app has given
// the search up, every retry its policy makes included, so the count read beside it is settled.
test("a search answered 503 SEARCH_TIMEOUT is sent once and says Search failed. with Retry, and Retry sends it once more", async ({
  browser,
}) => {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const timedOut = {
    body: JSON.stringify({
      code: "SEARCH_TIMEOUT",
      error:
        "the search did not finish within its 15s bound, so its result is unknown: this is not an empty result; a narrower query may finish inside the bound",
    }),
    contentType: "application/json",
    status: 503,
  };
  let keystrokeSearches = 0;
  let pauseSearches = 0;
  // Set as Retry is clicked: from then on a request of the search is held until the bar has let
  // go of the first failure, so the failure read after it is the second answer's and not the
  // first one still drawn. Set no earlier, so a retry the app made on its own goes through.
  let holdingRetry = false;
  const retryHeld = Promise.withResolvers<void>();
  try {
    await page.route(searchPath, async (route) => {
      const asked = new URL(route.request().url()).searchParams;
      if (asked.get("q") !== searchTerm) return route.fallback();
      if (asked.get("keywords_only") === "true") {
        keystrokeSearches += 1;
        if (holdingRetry) await retryHeld.promise;
      } else {
        pauseSearches += 1;
      }
      await route.fulfill(timedOut);
    });
    await openSearchFromRail(page, false);
    await page.getByRole("combobox", { name: "Search" }).fill(searchTerm);

    const dialog = page.getByRole("dialog", { name: "Search" });
    const failed = dialog.getByRole("alert");
    const retry = failed.getByRole("button", { name: "Retry" });
    await expect(failed).toContainText("Search failed.");
    await expect(retry).toBeEnabled();
    expect(keystrokeSearches, "requests of the search before the bar said it failed").toBe(1);

    // Retry asks again for the search the list shows, and the bar waits on it in place of the
    // failure until it answers.
    holdingRetry = true;
    await retry.click();
    await expect.poll(() => keystrokeSearches).toBe(2);
    await expect(dialog.getByText("Searching…")).toBeVisible();
    await expect(failed).toHaveCount(0);
    retryHeld.resolve();
    await expect(failed).toContainText("Search failed.");
    await expect(retry).toBeEnabled();
    expect(keystrokeSearches, "requests of the search once Retry's had failed").toBe(2);
    // The pause's search reached this route too, so no answer of the server's took the list.
    await expect.poll(() => pauseSearches).toBeGreaterThan(0);
  } finally {
    await page.unrouteAll({ behavior: "ignoreErrors" });
    retryHeld.resolve();
    await context.close();
  }
});

// The hint names keys a touch reader does not have, and 33px of palette is 33px of hits, so it
// shows only where the primary pointer is fine (`SearchPalette.tsx`'s `pointer-fine:flex`). It
// carries `@phone` because only the phone project's pointer is coarse, so only its run reads the
// hints hidden.
test("the palette's keyboard hints show for a pointer and not for a touch reader @phone", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Conversation view" });
  // The issue is the row `conversation` finds, so it is searchable before the row types it.
  await searchable("conversation", "issue", issue.key);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    if (testInfo.project.name === "iphone") {
      // No keyboard and no rail: the drawer carries the palette's own control.
      await page.getByRole("button", { name: "Open navigation" }).click();
      await page.getByRole("button", { name: /^search/i }).click();
    } else {
      await expect(page.getByRole("button", { name: /^search/i })).toBeVisible();
      await page.locator("body").focus();
      await page.keyboard.press(`${await modKey(page)}+k`);
    }
    await page.getByRole("combobox", { name: "Search" }).fill("conversation");
    await expect(page.getByRole("option").first()).toBeVisible();

    const hints = page.getByTestId("search-keyboard-hints");
    if (testInfo.project.name === "chromium") {
      await expect(hints).toBeVisible();
      await expect(hints).toContainText("to open");
    } else {
      await expect(hints).toBeHidden();
    }
  } finally {
    await alice.close();
  }
});

// CSS Highlight Inheritance (css-pseudo-4): a `::highlight(dispatch-search)` rule on `:root` paints
// no highlight in an engine that does not inherit `::highlight()` from `:root` to descendant
// elements, as Firefox does not. Exercises the `@firefox` and `@webkit` CSS custom highlight
// inheritance clause in e2e/README.md, "The Playwright configuration".
test("a search highlight in a document paints the highlight background in light and dark @firefox @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Review the astrolabe calibration notes.",
    title: "Search highlight paint",
  });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/spec?q=${searchTerm}`);
    const editor = documentEditor(page);
    await expect(editor).toContainText(searchTerm);
    await expect(editor).toBeInViewport();
    await expect
      .poll(() =>
        page.evaluate(() => {
          // Playwright's TypeScript context lacks CSS Highlight API declarations.
          const css = CSS as unknown as { highlights?: Map<string, Highlight> };
          const highlight = css.highlights?.get("dispatch-search");
          if (highlight === undefined) return false;
          const match = [...highlight].find(
            (range): range is Range => range instanceof Range && range.toString() === "astrolabe"
          );
          if (match === undefined) return false;
          const rect = match.getBoundingClientRect();
          return rect.width >= 8 && rect.height >= 8;
        })
      )
      .toBe(true);

    const dominantColour = async (): Promise<string> => {
      const box = await page.evaluate(() => {
        // Playwright's TypeScript context lacks CSS Highlight API declarations.
        const css = CSS as unknown as { highlights?: Map<string, Highlight> };
        const highlight = css.highlights?.get("dispatch-search");
        const match = highlight
          ? [...highlight].find(
              (range): range is Range => range instanceof Range && range.toString() === "astrolabe"
            )
          : undefined;
        const rect = match?.getBoundingClientRect();
        return rect === undefined
          ? { height: 0, width: 0, x: 0, y: 0 }
          : { height: rect.height, width: rect.width, x: rect.x, y: rect.y };
      });
      const clip = {
        height: Math.max(1, Math.floor(box.height) - 2),
        width: Math.max(1, Math.floor(box.width) - 2),
        x: Math.ceil(box.x) + 1,
        y: Math.ceil(box.y) + 1,
      };
      const png = await page.screenshot({ clip });
      return page.evaluate(async (base64: string) => {
        const img = new Image();
        img.src = `data:image/png;base64,${base64}`;
        await img.decode();
        const canvas = document.createElement("canvas");
        canvas.width = img.width;
        canvas.height = img.height;
        const ctx = canvas.getContext("2d");
        if (ctx === null) return "";
        ctx.drawImage(img, 0, 0);
        const data = ctx.getImageData(0, 0, img.width, img.height).data;
        const counts = new Map<string, number>();
        for (let i = 0; i < data.length; i += 4) {
          const r = data[i] ?? 0;
          const g = data[i + 1] ?? 0;
          const b = data[i + 2] ?? 0;
          const key = `#${[r, g, b].map((v) => v.toString(16).padStart(2, "0")).join("")}`;
          counts.set(key, (counts.get(key) ?? 0) + 1);
        }
        let best = "";
        let bestCount = -1;
        for (const [colour, count] of counts) {
          if (count > bestCount) {
            best = colour;
            bestCount = count;
          }
        }
        return best;
      }, png.toString("base64"));
    };

    for (const [scheme, expected] of [
      ["light", "#fee685"],
      ["dark", "#973c00"],
    ] as const) {
      await page.emulateMedia({ colorScheme: scheme });
      await expect
        .poll(() => dominantColour(), {
          message: `dispatch-search highlight background in ${scheme} scheme`,
        })
        .toBe(expected);
    }
  } finally {
    await context.close();
  }
});
