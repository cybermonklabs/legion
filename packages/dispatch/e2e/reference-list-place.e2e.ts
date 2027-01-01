/** @stack real the lists' rows are the server's agents and issues and the commands that the live relay
 *  carries, and a document's line is a live document's */
import { listedSession, seedCommands, setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, requestApproval } from "./api";
import { pressMenuItem } from "./ask-card";
import { setDefaultFont } from "./default-font";
import { DOCUMENT_PAGES } from "./document-pages";
import { openSpec, placeCaret } from "./editor";
import { asSession } from "./inbox-threads";
import { expectClearPresses } from "./press-areas";
import { hiddenParts, highlightedRow, isKeywords, openFresh, refPicker } from "./ref-picker";
import { ANCHOR } from "./reference-surfaces";
import { resetDatabase } from "./reset";
import { searchable, searchPath } from "./search";
import { expect, type Locator, type Page, type Request, test } from "./test";
import { asUser, signIn } from "./users";

const crew = ["Ada", "Bea", "Cyd", "Dee", "Eve", "Fay", "Gus", "Hal"].map((title) => ({
  session_id: `crew-${title.toLowerCase()}`,
  title,
}));

const [ada] = crew;

const relayed = listedSession("01a2f3b4-0005-7000-8000-000000000001", "Ivy");

const isAgentList = (url: URL) => url.pathname === "/api/v1/agents";

test.beforeEach(async ({ context }) => {
  await resetDatabase();
  await signIn(context, "alice");
});

async function seedAsk(question = "Which release path?") {
  await setLiveSessions(crew);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Room for a list" });
  const ask = await createAsk(issue.key, { question }, asSession(ada));
  return { ask, issue };
}

async function answerCard(page: Page, question?: string): Promise<Locator> {
  const { ask, issue } = await seedAsk(question);
  await page.goto(`/issues/${issue.key}/conversation`);
  return page.locator("#issue-conversation-panel").getByTestId(`ask-${ask.id}`);
}

async function declineNote(page: Page): Promise<Locator> {
  await pressMenuItem(await answerCard(page), "decline");
  return page.getByRole("dialog", { name: "Decline to answer" }).getByRole("textbox");
}

async function changesReason(page: Page): Promise<Locator> {
  await seedAsk();
  const plan = await createIssue({ project: "CORE", spec: "The plan.", title: "A plan" });
  await requestApproval(plan.primary_artifact_id, {}, asSession(ada));
  await page.goto(`/issues/${plan.key}`);
  await page.getByRole("button", { exact: true, name: "Request changes" }).click();
  return page.getByRole("dialog", { name: "Request changes" }).getByLabel("Reason");
}

async function newIssueSpec(page: Page): Promise<Locator> {
  await seedAsk();
  await page.goto("/projects/CORE");
  await page
    .getByRole("complementary", { name: "Navigation" })
    .getByRole("button", { name: "New issue" })
    .click();
  return page
    .getByRole("dialog", { name: "Create issue" })
    .getByRole("textbox", { name: "Spec (optional)" });
}

const commands = ["compact", "model", "effort", "review", "usage", "help"].map((name) => ({
  description: `Runs ${name} in the session`,
  name,
  source: "builtin",
}));

async function pressUnder(row: Locator): Promise<void> {
  const box = await row.boundingBox();
  if (box === null) throw new Error("the row to press under is not drawn");
  const at = { x: box.x + box.width / 2, y: box.y + box.height + 3 };
  const under = await row
    .page()
    .evaluate(({ x, y }) => document.elementFromPoint(x, y)?.getAttribute("role"), at);
  expect(under, "what lies between two rows").toBe("listbox");
  await row.page().mouse.click(at.x, at.y);
}

const LONG_QUESTION = Array.from({ length: 40 }, (_, at) => `Reason ${at + 1}.`).join("\n\n");

const lastRow = (list: Locator) => list.getByRole("option").last();

const topOf = (box: Locator) =>
  box.evaluate((node) => Math.round(node.getBoundingClientRect().top));

async function whereItRests(box: Locator): Promise<number> {
  let last = await topOf(box);
  await expect
    .poll(async () => {
      const before = last;
      last = await topOf(box);
      return last === before;
    })
    .toBe(true);
  return last;
}

function seenOfTheField(field: Locator): Promise<{ lastLine: boolean; whole: boolean }> {
  return field.evaluate((node: HTMLTextAreaElement) => {
    const { bottom, left, right, top } = node.getBoundingClientRect();
    const style = getComputedStyle(node);
    const lines = node.value.split("\n").length;
    const line = Number.parseFloat(style.lineHeight);
    const first = top + node.clientTop + Number.parseFloat(style.paddingTop) - node.scrollTop;
    const seen = (y: number) => document.elementFromPoint((left + right) / 2, y) === node;
    return {
      lastLine: seen(first + (lines - 0.8) * line) && seen(first + (lines - 0.2) * line),
      whole: seen(top + 1) && seen(bottom - 1),
    };
  });
}

for (const { open, place, sizes } of [
  {
    open: declineNote,
    place: "Decline to answer, which scrolls by itself",
    sizes: [
      { font: 16, height: 390, whole: true, width: 844 },
      { font: 24, height: 700, whole: true, width: 1280 },
      { font: 32, height: 700, whole: false, width: 1280 },
      { font: 32, height: 844, whole: false, width: 390 },
    ],
  },
  {
    open: newIssueSpec,
    place: "New issue, which scrolls by itself",
    sizes: [
      { font: 16, height: 390, whole: true, width: 844 },
      { font: 32, height: 844, whole: true, width: 390 },
      { font: 16, height: 380, whole: true, width: 1280 },
      { font: 32, height: 700, whole: true, width: 1280 },
    ],
  },
  {
    open: changesReason,
    place: "Request changes, which scrolls by itself",
    sizes: [
      { font: 16, height: 390, whole: true, width: 844 },
      { font: 24, height: 700, whole: true, width: 1280 },
      { font: 32, height: 700, whole: true, width: 1280 },
      { font: 32, height: 844, whole: true, width: 390 },
    ],
  },
  {
    open: async (page: Page) => (await answerCard(page)).getByLabel("Reply or answer"),
    place: "an answer box, over which the Comment form stays at the top of the page",
    sizes: [
      { font: 16, height: 390, whole: false, width: 844 },
      { font: 32, height: 700, whole: false, width: 1280 },
    ],
  },
]) {
  // SLOW(>=2s): the place is opened once, and its list three times in each of its windows.
  test(`in ${place}, the list is whole in the window and leaves the line being typed in sight, first and last in the box`, async ({
    page,
  }) => {
    const field = await open(page);
    await expect(field).toBeVisible();
    await page.mouse.move(1, 1);
    for (const { font, height, whole, width } of sizes) {
      const where = `${width}x${height}, ${font} px`;
      await page.setViewportSize({ height, width });
      await setDefaultFont(page, font);
      for (const text of ["@", "one\ntwo\n@", `${"more\n".repeat(9)}@`]) {
        const list = await openFresh(field, text);
        await expect(list.getByRole("option", { name: "Hal" }), where).toBeAttached();
        await expect
          .poll(() => seenOfTheField(field), { message: `${where}, ${JSON.stringify(text)}` })
          .toMatchObject(whole ? { lastLine: true, whole } : { lastLine: true });
        await expect(list, `${where}, ${JSON.stringify(text)}`).toBeInViewport({ ratio: 0.99 });
        await field.press("ArrowUp");
        await expect(lastRow(list), where).toHaveAttribute("aria-selected", "true");
        await expect(highlightedRow(list), where).toBeInViewport({ ratio: 0.99 });
        await field.fill("");
      }
    }
  });
}

// SLOW(>=2s): two pages are drawn with large letters, and the list of each stays open while the window grows.
test("an open list takes the room that a taller window gives, in an answer box and over an agent's composer, which shows its last row in a lower one", async ({
  page,
}) => {
  const card = await answerCard(page);
  await setDefaultFont(page, 32);
  for (const [where, open] of [
    ["the answer box", async () => card.getByLabel("Reply or answer")],
    [
      "an agent's composer",
      async () => {
        await page.goto(`/agents/${ada.session_id}/live`);
        return page.getByTestId("agent-composer").locator("textarea");
      },
    ],
  ] as const) {
    await page.setViewportSize({ height: 600, width: 1280 });
    const list = await openFresh(await open(), "@");
    await expect(list.getByRole("option", { name: "Hal" }), where).toBeAttached();
    const most = await list.evaluate((node) => (node.matches(".absolute") ? 18 * 32 : 13 * 32));
    const tall = () => list.evaluate((node) => Math.round(node.getBoundingClientRect().height));
    expect(await tall(), where).toBeLessThan(most);
    await page.setViewportSize({ height: 1100, width: 1280 });
    await expect.poll(tall, { message: where }).toBe(most);
    await expect.poll(() => hiddenParts(list), { message: where }).toEqual([]);
  }
  const list = refPicker(page);
  await expect(list.getByRole("option", { name: /^bob\b/ })).toBeAttached();
  const opened = await list.evaluate((node) => node.clientHeight);
  const chosen = () => lastRow(list).getAttribute("aria-selected");
  if ((await chosen()) !== "true") await page.keyboard.press("ArrowUp");
  await expect.poll(chosen).toBe("true");
  await page.setViewportSize({ height: 600, width: 1280 });
  await expect.poll(() => list.evaluate((node) => node.clientHeight)).toBeLessThan(opened);
  await expect(highlightedRow(list)).toBeInViewport({ ratio: 0.99 });
});

// SLOW(>=2s): a live view is opened on the session's replay, and its list twice, the second time with
// large letters.
test("the list of slash commands has rows 28 px high, stays whole over an agent's composer with large letters, and takes no focus from Shift+Tab", async ({
  page,
}) => {
  await seedCommands(relayed, commands, crew);
  await page.setViewportSize({ height: 600, width: 1280 });
  await page.goto(`/agents/${relayed.session_id}/live`);
  const field = page.getByTestId("agent-composer").locator("textarea");
  const list = page.getByRole("listbox", { name: "Slash commands" });
  await field.fill("/");
  const mode = list.getByRole("option", { name: /^Aside/ });
  await expect(mode).toBeVisible();
  expect.soft((await mode.boundingBox())?.height).toBe(28);

  await field.fill("");
  await setDefaultFont(page, 32);
  await field.fill("/");
  await expect(list.getByRole("option", { name: /^\/help/ })).toBeAttached();
  await expect.poll(() => hiddenParts(list)).toEqual([]);
  await field.press("ArrowUp");
  await expect(lastRow(list)).toHaveAttribute("aria-selected", "true");
  await expect(lastRow(list)).toBeInViewport({ ratio: 0.99 });

  await field.press("Shift+Tab");
  await expect(field).not.toBeFocused();
  expect(
    await page.evaluate(() => {
      const at = document.activeElement;
      return { lost: at === document.body, onTheList: at?.closest('[role="listbox"]') != null };
    })
  ).toEqual({ lost: false, onTheList: false });
});

// SLOW(>=2s): a live view and a page with an answer box are loaded, and the list is opened in each.
test("the chosen row of the references looks the same over an agent's box and under an answer box", async ({
  page,
}) => {
  const list = refPicker(page);
  const look = () =>
    highlightedRow(list).evaluate((row) => {
      const { backgroundColor, borderRadius, boxShadow, cursor, padding } = getComputedStyle(row);
      return { backgroundColor, borderRadius, boxShadow, cursor, padding };
    });
  await seedCommands(relayed, commands, crew);
  await page.goto(`/agents/${relayed.session_id}/live`);
  await page.getByTestId("agent-composer").locator("textarea").fill("@");
  await expect(list.getByRole("option", { name: "Hal" })).toBeAttached();
  const overTheAgentsBox = await look();
  const card = await answerCard(page, "Which release path?");
  await openFresh(card.getByLabel("Reply or answer"), "@");
  await expect(list.getByRole("option", { name: "Hal" })).toBeAttached();
  expect(await look()).toEqual(overTheAgentsBox);
});

// SLOW(>=2s): three lists are opened over an agent's composer at each of four widths, and every press
// of their rows is read, then the mouse is pressed between two rows.
test("by touch each row of the lists over an agent's composer takes a 44 px press that reaches over no neighbour, and a press between two rows leaves the typing in the box", async ({
  browser,
}) => {
  const { issue } = await seedAsk();
  await createIssue({ project: "CORE", title: "Room for a second list" });
  await searchable("room", "issue", issue.key);
  await seedCommands(relayed, commands, crew);
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    for (const width of [390, 820, 1024, 1280]) {
      await page.setViewportSize({ height: 900, width });
      await page.goto(`/agents/${relayed.session_id}/live`);
      const field = page.getByTestId("agent-composer").locator("textarea");
      for (const { last, text } of [
        { last: /^\/help/, text: "/" },
        { last: "Hal", text: "@" },
        { last: /^Room for a second list/, text: "#room" },
      ]) {
        await field.fill(text);
        const list = page.getByRole("listbox");
        await expect(list.getByRole("option", { name: last })).toBeAttached();
        await expectClearPresses(list.getByRole("option"), `under ${text} at ${width} px`);
        await field.fill("");
        await expect(page.locator('[role="listbox"]'), "what a closed list leaves").toHaveCount(0);
      }
      await field.fill("/");
      await pressUnder(page.getByRole("listbox").getByRole("option", { name: /^\/compact/ }));
      await page.keyboard.type("he");
      await expect(field, `typed after a press between two rows at ${width} px`).toHaveValue("/he");
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the agents and a search are held back, and the list grows after the reader has scrolled.
test("rows that come late bring the longer list into the window, but not once the reader has scrolled away from it", async ({
  page,
}) => {
  const held: { readonly go: () => void; readonly request: Request }[] = [];
  await page.route(
    (url) => isAgentList(url) || searchPath(url),
    async (route) => {
      const { promise, resolve } = Promise.withResolvers<void>();
      held.push({ go: resolve, request: route.request() });
      await promise;
      await route.continue().catch(() => undefined);
    }
  );
  const card = await answerCard(page, LONG_QUESTION);
  const lamps = await createIssue({ project: "CORE", title: "Quayside lamps" });
  await searchable("quayside", "issue", lamps.key);
  await page.setViewportSize({ height: 700, width: 1280 });
  const field = card.getByLabel("Reply or answer");
  for (const { asks, away, late, text } of [
    { asks: isAgentList, away: false, late: "Hal", text: "@" },
    { asks: isAgentList, away: true, late: "Hal", text: "@" },
    {
      asks: (url: URL) => isKeywords(url.href, "quayside"),
      away: true,
      late: lamps.title,
      text: "#quayside",
    },
  ]) {
    await page.reload();
    const asked = page.waitForRequest((request) => asks(new URL(request.url())));
    const list = await openFresh(field, text);
    await expect(list.getByRole("option", { name: late })).toHaveCount(0);
    const opened = await topOf(field);
    if (away) {
      await page.mouse.move(640, 200);
      await page.mouse.wheel(0, -500);
      await expect.poll(() => topOf(field)).toBeGreaterThan(opened + 400);
      await expect(list).not.toBeInViewport();
    }
    const rests = await whereItRests(field);
    // The list's read reaches the route a moment after the list opens: let go only once it is held.
    const read = await asked;
    await expect.poll(() => held.some(({ request }) => request === read)).toBe(true);
    for (const { go } of held.splice(0)) go();
    await expect(list.getByRole("option", { name: late })).toBeAttached();
    if (away) expect(await topOf(field), text).toBe(rests);
    else await expect(list).toBeInViewport({ ratio: 0.99 });
  }
});

// SLOW(>=2s): a question longer than the window is drawn, and two of the page's reads are held back.
test("rows that come together with a read of the conversation bring the longer list into the window", async ({
  page,
}) => {
  await page.addInitScript(() => {
    const held: (() => void)[] = [];
    let together = false;
    const plain = window.fetch;
    const fetchHeld = async (input: RequestInfo | URL, init?: RequestInit) => {
      const answer = await plain(input, init);
      const { pathname, searchParams } = new URL(answer.url);
      const newest = pathname.endsWith("/events") && searchParams.get("order") === "desc";
      if (together || !(newest || pathname === "/api/v1/agents")) return answer;
      const text = await answer.text();
      const { headers, status } = answer;
      await new Promise<void>((tell) => held.push(tell));
      return Object.assign(new Response(text, { headers, status }), {
        json: async () => JSON.parse(text),
        text: async () => text,
      });
    };
    Object.assign(window, {
      fetch: fetchHeld,
      heldReads: () => held.length,
      tellTogether: () => {
        together = true;
        for (const tell of held) tell();
      },
    });
  });
  const card = await answerCard(page, LONG_QUESTION);
  await page.setViewportSize({ height: 700, width: 1280 });
  const field = card.getByLabel("Reply or answer");
  const list = await openFresh(field, "@");
  await expect.poll(() => page.evaluate("heldReads()")).toBeGreaterThanOrEqual(2);
  await expect(list.getByRole("option", { name: "Hal" })).toHaveCount(0);
  await whereItRests(field);
  await page.evaluate("tellTogether()");
  await expect(list.getByRole("option", { name: "Hal" })).toBeAttached();
  await expect(list).toBeInViewport({ ratio: 0.99 });
});

// SLOW(>=2s): in each of two windows the list is opened twice, and scrolled out of the window each time.
test("an arrow key brings the chosen row of an answer box's list back into sight once the reader has scrolled it out of the window, where the Comment form stays at the top", async ({
  page,
}) => {
  const { issue } = await seedAsk(LONG_QUESTION);
  const ask = await createAsk(issue.key, { question: "Which release path?" }, asSession(ada));
  await createAsk(issue.key, { question: LONG_QUESTION }, asSession(ada));
  await page.goto(`/issues/${issue.key}/conversation`);
  const field = page
    .locator("#issue-conversation-panel")
    .getByTestId(`ask-${ask.id}`)
    .getByLabel("Reply or answer");
  await expect(field).toBeVisible();
  const chosen = highlightedRow(refPicker(page));
  const hidden = () => hiddenParts(chosen);
  for (const { font, height, width } of [
    { font: 16, height: 390, width: 844 },
    { font: 32, height: 700, width: 1280 },
  ]) {
    await page.setViewportSize({ height, width });
    await setDefaultFont(page, font);
    await page.mouse.move(width / 2, 20);
    for (const { by, to } of [
      { by: -700, to: "below the window" },
      { by: 700, to: "above the window" },
    ]) {
      const where = `${width}x${height}, ${font} px, ${to}`;
      const list = await openFresh(field, "@");
      await expect(list.getByRole("option", { name: "Hal" }), where).toBeAttached();
      await expect.poll(hidden, { message: where }).toEqual([]);
      await page.mouse.wheel(0, by);
      await expect.poll(hidden, { message: where }).toEqual(["foot", "head", "middle"]);
      await whereItRests(field);
      for (const key of ["ArrowDown", "ArrowUp"]) {
        await page.keyboard.press(key);
        await expect.poll(hidden, { message: `${where}, ${key}` }).toEqual([]);
      }
    }
  }
});

for (const line of ["in the middle", "at the foot"] as const) {
  // SLOW(>=2s): a live document is opened, and its list three times in one line.
  test(`in a window of 280 px the list of a document's line ${line} of it is whole in the window at the start, the middle and the end of the line, and so is each row an arrow goes to @webkit @firefox`, async ({
    page,
  }) => {
    const lines = Array.from({ length: 30 }, (_, at) => `Line ${at + 1}.`);
    const document = await DOCUMENT_PAGES[0].seed(`${ANCHOR}\n\n${lines.join("\n\n")}\n`);
    await setLiveSessions(crew);
    await page.setViewportSize({ height: 700, width: 280 });
    await openSpec(page, document.owner.issue, ANCHOR);
    const list = refPicker(page);
    const stand: ScrollLogicalPosition = line === "at the foot" ? "end" : "center";
    for (const [at, letters] of [
      ["the start", ""],
      ["the middle", `${"n".repeat(9)} `],
      ["the end", `${"n".repeat(18)} `],
    ]) {
      await placeCaret(page, "after", line === "at the foot" ? "Line 20." : ANCHOR);
      await page.keyboard.press("Enter");
      await page.keyboard.type(letters);
      await page.evaluate((block) => {
        const { anchorNode } = window.getSelection() ?? {};
        const box = anchorNode instanceof Element ? anchorNode : anchorNode?.parentElement;
        box?.scrollIntoView({ block });
      }, stand);
      await page.keyboard.type("@");
      await expect(list.getByRole("option", { name: "Hal" }), at).toBeAttached();
      await expect(list, at).toBeInViewport({ ratio: 1 });
      await expect(highlightedRow(list), at).toBeInViewport({ ratio: 1 });
      await page.keyboard.press("ArrowUp");
      await expect(highlightedRow(list), at).not.toContainText("Ada");
      await expect(highlightedRow(list), at).toBeInViewport({ ratio: 1 });
      await expect(list, at).toBeInViewport({ ratio: 1 });
      await page.keyboard.press("Escape");
      await expect(list, at).toHaveCount(0);
    }
  });
}

// SLOW(>=2s): a live document is opened, and its list read at two lengths.
test("a document's list over its line stays over it as its rows narrow to fit under it", async ({
  page,
}) => {
  const lines = Array.from({ length: 30 }, (_, at) => `Line ${at + 1}.`);
  const document = await DOCUMENT_PAGES[0].seed(`${ANCHOR}\n\n${lines.join("\n\n")}\n`);
  await setLiveSessions(crew);
  await page.setViewportSize({ height: 600, width: 1280 });
  await openSpec(page, document.owner.issue, ANCHOR);
  await placeCaret(page, "after", "Line 20.");
  await page.keyboard.press("Enter");
  await page.evaluate(() => {
    const { anchorNode } = window.getSelection() ?? {};
    const box = anchorNode instanceof Element ? anchorNode : anchorNode?.parentElement;
    box?.scrollIntoView({ block: "end" });
  });
  await page.setViewportSize({ height: 720, width: 1280 });
  const list = refPicker(page);
  const foot = () => list.evaluate((node) => Math.round(node.getBoundingClientRect().bottom));
  await page.keyboard.type("@");
  await expect(list.getByRole("option", { name: "Hal" })).toBeAttached();
  const line = await page.evaluate(() => {
    const { anchorNode } = window.getSelection() ?? {};
    const box = anchorNode instanceof Element ? anchorNode : anchorNode?.parentElement;
    if (!box) throw new Error("no line holds the caret");
    const { bottom, top } = box.getBoundingClientRect();
    return { room: window.innerHeight - bottom, top };
  });
  const over = await foot();
  expect(over).toBeLessThanOrEqual(line.top + 4);
  await page.keyboard.type("Hal");
  await expect(list.getByRole("option")).toHaveCount(1);
  const height = await list.evaluate((node) => node.getBoundingClientRect().height);
  expect(height + 12).toBeLessThan(line.room);
  expect(await foot()).toBe(over);
});
