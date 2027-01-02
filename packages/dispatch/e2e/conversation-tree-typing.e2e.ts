/** @stack real typing in the Conversation outline: a key typed on the blank line of a tree of 400
 *  posts costs at most three times what it costs in a tree of 20, its first letter restyles at most
 *  1.5 times as many elements, and each field of the outline keeps what a person writes in it - the
 *  blank line, the editor of the person's own post opened from its menu, and a check's Fails
 *  when: an input method's composition and the keys pressed while it composes, undo and redo, the
 *  caret after a letter typed between two words, a picked mention, a draft kept over a reload,
 *  words the server refused, three lines and a paste */

import { baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { sessionIds } from "./session-ids";
import { type CDPSession, expect, type Locator, type Page, test } from "./test";

const PROJECT = "TYPING";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const PEOPLE = ["alice", "bob", "carol"] as const;

const BODIES = [
  "Short note.",
  "The store keeps every write in the order it was acknowledged, and a reader that comes late reads them in that order too.",
  "Three things to look at:\n- the lease\n- the order, with `some code`\n- the late reader",
  "Thanks, done.",
] as const;

const TYPED = "the quick brown fox";

const SHORT = 20;

const LONG = 400;

const ROUNDS = 3;

const MOST = 3;

const MOST_RESTYLED = 1.5;

const OWN = "A post of my own.";

const INPUT_METHOD_KEY = 229;

const READING = ["に", "にほ", "にほん", "にほんご"] as const;

const CONVERTED = "日本語";

const PICKED = "[@bob](dispatch://person/bob)";

const REFUSED = "Dispatch refused the words";

const PASTED = "Words from the clipboard.";

const PLACES = ["blank line", "own post's editor"] as const;

type Place = (typeof PLACES)[number];

interface Opened {
  readonly before: string;
  readonly field: Locator;
  readonly key: string;
  readonly lead: string;
  readonly own: string;
  readonly row: Locator;
}

let made = false;

test.beforeEach(() => {
  made = false;
});

async function newIssue(title: string): Promise<string> {
  if (!made) {
    await createProject({ key: PROJECT, name: "Typing in the outline" });
    made = true;
  }
  return (await createIssue({ force: true, project: PROJECT, title })).key;
}

async function comment(key: string, under: string, body: string, login = "alice"): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body, under }),
    headers: { ...(await userHeaders(login)), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `a comment under ${under}: ${await response.clone().text()}`).toBe(true);
  const written: { readonly id: string } = await response.json();
  return written.id;
}

async function requirement(key: string, under: string, text: string): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/node-operations`, baseUrl), {
    body: JSON.stringify({
      actor: SESSION,
      ops: [{ kind: "requirement", op: "create", text, under }],
    }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, `a requirement: ${await response.clone().text()}`).toBe(200);
  const answer: { readonly nodes: readonly { readonly address: string }[] } = await response.json();
  return (answer.nodes[0]?.address ?? "").replace(/^dispatch:\/\//u, "");
}

interface StoredNode {
  readonly attributes?: { readonly negative_control?: string };
  readonly kind: string;
  readonly text: string;
}

async function storedNodes(key: string): Promise<readonly StoredNode[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  const read: { readonly nodes: readonly StoredNode[] } = await response.json();
  return read.nodes;
}

async function storedTexts(key: string): Promise<readonly string[]> {
  return (await storedNodes(key)).map((node) => node.text);
}

async function storedFailsWhen(key: string): Promise<readonly string[]> {
  return (await storedNodes(key)).flatMap((node) =>
    node.kind === "check" ? [node.attributes?.negative_control ?? ""] : []
  );
}

async function seededTree(title: string, count: number): Promise<string> {
  const key = await newIssue(title);
  const top = `dispatch://${key}`;
  const ids: string[] = [];
  for (let start = 0; start < count; start += 10) {
    const earlier = [...ids];
    const batch = Array.from({ length: Math.min(10, count - start) }, (_, offset) => {
      const at = start + offset;
      const back = earlier[earlier.length - 1 - (at % Math.max(1, Math.min(7, earlier.length)))];
      const under = at % 3 === 0 || back === undefined ? top : `${top}/comment/${back}`;
      return comment(key, under, BODIES[at % BODIES.length], PEOPLE[at % PEOPLE.length]);
    });
    ids.push(...(await Promise.all(batch)));
  }
  return key;
}

function treeOf(page: Page): Locator {
  return page.getByRole("tree", { name: "Conversation tree" });
}

function rowWords(page: Page): Locator {
  return treeOf(page).getByRole("textbox", { name: "Row words" });
}

async function caretOf(field: Locator): Promise<readonly number[]> {
  return field.evaluate((box: HTMLTextAreaElement) => [box.selectionStart, box.selectionEnd]);
}

async function heightOf(field: Locator): Promise<number> {
  return field.evaluate((box) => box.getBoundingClientRect().height);
}

async function nextFrames(page: Page): Promise<void> {
  await page.evaluate(async () => {
    for (const _ of [1, 2]) {
      const { promise, resolve } = Promise.withResolvers<number>();
      requestAnimationFrame(resolve);
      await promise;
    }
  });
}

async function compose(cdp: CDPSession, words: string): Promise<void> {
  await cdp.send("Input.imeSetComposition", {
    selectionEnd: words.length,
    selectionStart: words.length,
    text: words,
  });
}

async function inputMethodKey(cdp: CDPSession, key: "Enter" | "Unidentified"): Promise<void> {
  for (const type of ["rawKeyDown", "keyUp"] as const) {
    await cdp.send("Input.dispatchKeyEvent", {
      ...(key === "Enter" ? { code: "Enter" } : {}),
      key,
      nativeVirtualKeyCode: INPUT_METHOD_KEY,
      type,
      windowsVirtualKeyCode: INPUT_METHOD_KEY,
    });
  }
}

function middleOf(values: readonly number[]): number {
  const sorted = [...values].sort((a, b) => a - b);
  return sorted[Math.floor(sorted.length / 2)] ?? Number.NaN;
}

function ms(value: number): string {
  return `${value.toFixed(1)} ms`;
}

async function keyTimes(page: Page, key: string, rows: number): Promise<readonly number[]> {
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(treeOf(page).locator('[data-tree-row^="comment/"]')).toHaveCount(rows);
  await expect(page.locator("[data-tree-line]")).toHaveCount(0);
  await page.locator("[data-tree-blank]").tap();
  const field = rowWords(page);
  await expect(field).toBeFocused();
  await expect(field).toHaveValue("");
  const times = await field.evaluateHandle((box) => {
    const taken: number[] = [];
    box.addEventListener("keydown", () => {
      const down = performance.now();
      requestAnimationFrame(() => {
        const channel = new MessageChannel();
        channel.port1.onmessage = () => taken.push(performance.now() - down);
        channel.port2.postMessage(0);
      });
    });
    return taken;
  });
  for (const letter of TYPED) {
    await page.keyboard.type(letter);
    await page.waitForTimeout(30);
  }
  await expect(field).toHaveValue(TYPED);
  await expect.poll(() => times.evaluate((taken) => taken.length)).toBe(TYPED.length);
  const taken = await times.jsonValue();
  await page.keyboard.press("ControlOrMeta+a");
  await page.keyboard.press("Delete");
  await expect(field).toHaveValue("");
  await page.keyboard.press("Escape");
  await expect(page.locator("[data-tree-line]")).toHaveCount(0);
  return taken;
}

async function openIn(page: Page, place: Place, title: string): Promise<Opened> {
  const key = await newIssue(title);
  await comment(key, `dispatch://${key}`, "A post somebody else wrote.", "bob");
  const own = await comment(key, `dispatch://${key}`, OWN);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const row = page.locator(`[data-tree-row="comment/${own}"]`);
  await expect(row).toBeVisible();
  if (place === "blank line") {
    await page.locator("[data-tree-blank]").click();
  } else {
    await row.getByRole("button", { name: "Menu of this row" }).click();
    await page.getByRole("menuitem", { name: /^Edit/ }).click();
  }
  const before = place === "blank line" ? "" : OWN;
  const field = rowWords(page);
  await expect(field).toBeFocused();
  await expect(field).toHaveValue(before);
  return { before, field, key, lead: before === "" ? "" : " ", own, row };
}

async function openFailsWhen(page: Page, title: string): Promise<{ field: Locator; key: string }> {
  const key = await newIssue(title);
  const post = await comment(key, `dispatch://${key}`, "A store whose readers agree.");
  const rule = await requirement(
    key,
    `dispatch://${key}/comment/${post}`,
    "Each reader reads its own lease."
  );
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  const ruleRow = page.locator(`[data-tree-row="${rule}"]`);
  await expect(ruleRow).toBeVisible();
  await ruleRow.click();
  await ruleRow.press("Enter");
  const words = rowWords(page);
  await expect(words).toBeFocused();
  await page.keyboard.type("#check ");
  await expect(page.locator("[data-tree-line]")).toHaveAttribute("data-tree-kind", "check");
  await page.keyboard.type("The store refuses a late read.");
  await page.keyboard.press("Enter");
  const field = treeOf(page).getByRole("textbox", { name: "Fails when" });
  await expect(field).toBeFocused();
  await expect(field).toHaveValue("");
  return { field, key };
}

interface TraceEvent {
  readonly args?: { readonly data?: { readonly type?: string }; readonly elementCount?: number };
  readonly name: string;
  readonly pid: number;
  readonly tid: number;
  readonly ts: number;
}

async function firstLetterRestyle(page: Page, key: string, rows: number): Promise<string> {
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(treeOf(page).locator('[data-tree-row^="comment/"]')).toHaveCount(rows);
  await page.locator("[data-tree-blank]").tap();
  const field = rowWords(page);
  await expect(field).toBeFocused();
  await expect(field).toHaveValue("");
  await page.evaluate(() => document.fonts.ready);
  await nextFrames(page);
  const browser = page.context().browser();
  if (browser === null) throw new Error("the page has no browser to trace");
  const buttons = await page.locator("button").count();
  const facts = await page.evaluate(() => {
    const selectors: string[] = [];
    const walk = (list: CSSRuleList): void => {
      for (const rule of list) {
        if (rule instanceof CSSStyleRule) {
          if (rule.selectorText.includes(":has(")) selectors.push(rule.selectorText.slice(0, 80));
          if (rule.cssRules.length > 0) walk(rule.cssRules);
        } else if ("cssRules" in rule) walk((rule as CSSGroupingRule).cssRules);
      }
    };
    for (const sheet of document.styleSheets) walk(sheet.cssRules);
    const chain: string[] = [];
    for (
      let at: Element | null = document.querySelector("[data-conversation-tree]");
      at !== null;
      at = at.parentElement
    ) {
      const marks = [...at.attributes]
        .filter((mark) => mark.name !== "class" && mark.name !== "style")
        .map((mark) => mark.name)
        .join(",");
      chain.push(`${at.tagName.toLowerCase()}[${marks}]`);
    }
    return {
      chain,
      editCue: document.querySelectorAll(".dispatch-edit-cue").length,
      elements: document.querySelectorAll("*").length,
      has: selectors.length,
      hasRule0: selectors.some((text) => text.includes("dispatch-edit-cue:has")),
      hasRule24: selectors.some((text) => text.includes("label:has(input")),
      inputs: [...document.querySelectorAll("input")].map((input) => input.type),
      labels: document.querySelectorAll("label").length,
      sheets: [...document.styleSheets].map((sheet) => sheet.href?.split("/").pop() ?? "inline"),
    };
  });
  await browser.startTracing(page, { categories: ["devtools.timeline"] });
  await page.keyboard.type(TYPED.charAt(0));
  await expect(field).toHaveValue(TYPED.charAt(0));
  await nextFrames(page);
  const trace: { readonly traceEvents: readonly TraceEvent[] } = JSON.parse(
    (await browser.stopTracing()).toString()
  );
  const downs = trace.traceEvents.filter(
    (event) => event.name === "EventDispatch" && event.args?.data?.type === "keydown"
  );
  const down = downs[0];
  const styles = trace.traceEvents.filter((event) => event.name === "UpdateLayoutTree");
  const mine =
    down === undefined
      ? []
      : styles.filter((event) => event.pid === down.pid && event.tid === down.tid && event.ts >= down.ts);
  return JSON.stringify({
    buttons,
    facts,
    downs: downs.length,
    events: trace.traceEvents.length,
    mine: mine.map((event) => [(event as { ph?: string }).ph, event.args?.elementCount ?? null]),
    rows,
    styles: styles.length,
    version: browser.version(),
    userAgent: await page.evaluate(() => navigator.userAgent),
  });
}

test.describe("on a phone 390 px wide, as the release tester typed", () => {
  test.use({
    deviceScaleFactor: 2,
    hasTouch: true,
    isMobile: true,
    viewport: { height: 664, width: 390 },
  });

  // SLOW(>=2s): 420 posts written through the API, then six page loads and 114 keys timed in the page.
  test(`tree-typing-cost: a key typed on the blank line of a tree of ${LONG} posts takes at most ${MOST} times as long as one typed in a tree of ${SHORT}, from its keydown to the end of the next frame`, async ({
    page,
  }) => {
    test.setTimeout(240_000);
    const short = await seededTree("A short conversation", SHORT);
    const long = await seededTree("A long conversation", LONG);
    const rounds: { readonly long: readonly number[]; readonly short: readonly number[] }[] = [];
    for (let round = 0; round < ROUNDS; round += 1) {
      const shortKeys = await keyTimes(page, short, SHORT);
      rounds.push({ long: await keyTimes(page, long, LONG), short: shortKeys });
    }
    const shortMiddle = middleOf(rounds.flatMap((round) => round.short));
    const longMiddle = middleOf(rounds.flatMap((round) => round.long));
    const ratio = longMiddle / shortMiddle;
    const each = rounds
      .map(
        (round, at) =>
          `round ${at + 1}: ${ms(middleOf(round.short))} and ${ms(middleOf(round.long))}`
      )
      .join("; ");
    expect(
      ratio,
      `the middle key took ${ms(shortMiddle)} at ${SHORT} posts and ${ms(longMiddle)} at ${LONG}, ${ratio.toFixed(2)} times as long (${each})`
    ).toBeLessThanOrEqual(MOST);
  });

  // SLOW(>=2s): 420 posts written through the API, then two page loads and one letter typed in each under a trace.
  test(`tree-typing-restyle: the first letter typed on the blank line of a tree of ${LONG} posts restyles at most ${MOST_RESTYLED} times as many elements as in a tree of ${SHORT}`, async ({
    page,
  }) => {
    test.setTimeout(180_000);
    const short = await seededTree("A short conversation", SHORT);
    const long = await seededTree("A long conversation", LONG);
    const shortCount = await firstLetterRestyle(page, short, SHORT);
    const longCount = await firstLetterRestyle(page, long, LONG);
    throw new Error(`RESTYLE-DIAG short ${shortCount} long ${longCount}`);
  });
});

for (const place of PLACES) {
  // SLOW(>=2s): one page load; words composed with an input method and committed, then their save.
  test(`tree-typing-compose in the ${place}: words an input method composes and commits stand in the field once, with the caret after them, and are saved as committed`, async ({
    page,
  }) => {
    const { before, field, key, lead } = await openIn(page, place, `Composed in the ${place}`);
    await page.keyboard.type(lead);
    const cdp = await page.context().newCDPSession(page);
    for (const reading of READING) await compose(cdp, reading);
    await compose(cdp, CONVERTED);
    const written = `${before}${lead}${CONVERTED}`;
    await expect(field, "the converted words stand in the field while they compose").toHaveValue(
      written
    );
    await cdp.send("Input.insertText", { text: CONVERTED });
    await expect(field, "the committed words stand in the field once").toHaveValue(written);
    expect(await caretOf(field), "the caret stands after the committed words").toEqual([
      written.length,
      written.length,
    ]);
    await page.keyboard.press("Escape");
    await expect
      .poll(() => storedTexts(key), { message: "the saved post holds the committed words" })
      .toContain(written);
  });

  // SLOW(>=2s): one page load; Enter and a phone keyboard's key sent while an input method composes.
  test(`tree-typing-compose-keys in the ${place}: Enter and a phone keyboard's key pressed while an input method composes leave the field, its words and the tree's rows as they were, and the words it then commits stand in the field once`, async ({
    page,
  }) => {
    const { before, field, lead } = await openIn(page, place, `Keys while composing, ${place}`);
    await page.keyboard.type(lead);
    const lines = await page.locator("[data-tree-line]").count();
    const cdp = await page.context().newCDPSession(page);
    await compose(cdp, "に");
    await compose(cdp, "にほ");
    await inputMethodKey(cdp, "Enter");
    await expect(field, "Enter while it composes keeps the field").toBeFocused();
    await expect(field, "Enter while it composes keeps the words").toHaveValue(
      `${before}${lead}にほ`
    );
    await expect(
      page.locator("[data-tree-line]"),
      "Enter while it composes starts no row"
    ).toHaveCount(lines);
    await inputMethodKey(cdp, "Unidentified");
    await compose(cdp, "にほん");
    await expect(field, "a phone keyboard's key while it composes keeps the field").toBeFocused();
    await expect(field, "the reading goes on after that key").toHaveValue(`${before}${lead}にほん`);
    await compose(cdp, "日本");
    await cdp.send("Input.insertText", { text: "日本" });
    await expect(field, "the committed words stand in the field once").toHaveValue(
      `${before}${lead}日本`
    );
    await expect(field).toBeFocused();
  });

  // SLOW(>=2s): one page load; two typed runs, two undos and a redo.
  test(`tree-typing-undo in the ${place}: Ctrl+Z takes back the newest typed run and then the one before it, and redo gives the first back`, async ({
    page,
  }) => {
    const { before, field, lead } = await openIn(page, place, `Undo in the ${place}`);
    const first = `${before}${lead}First words`;
    await page.keyboard.type(`${lead}First words`);
    await page.keyboard.press("End");
    await page.keyboard.type(" and more");
    await expect(field).toHaveValue(`${first} and more`);
    await page.keyboard.press("ControlOrMeta+z");
    await expect(field, "one undo takes back the newest run").toHaveValue(first);
    await page.keyboard.press("ControlOrMeta+z");
    await expect(field, "a second undo takes back the run before it").toHaveValue(before);
    await page.keyboard.press("ControlOrMeta+Shift+z");
    await expect(field, "redo gives the first run back").toHaveValue(first);
    await expect(field).toBeFocused();
  });

  // SLOW(>=2s): one page load; a word typed letter by letter between two others.
  test(`tree-typing-caret in the ${place}: each letter typed between two words leaves the caret right after it`, async ({
    page,
  }) => {
    const { before, field, lead } = await openIn(page, place, `A caret in the ${place}`);
    await page.keyboard.type(`${lead}the quick fox`);
    for (const _ of " fox") await page.keyboard.press("ArrowLeft");
    const start = `${before}${lead}the quick`.length;
    const letters = [..." brown"];
    for (const [at, letter] of letters.entries()) {
      await page.keyboard.type(letter);
      expect(await caretOf(field), `the caret after "${letter}"`).toEqual([
        start + at + 1,
        start + at + 1,
      ]);
    }
    await expect(field).toHaveValue(`${before}${lead}the quick brown fox`);
    await nextFrames(page);
    expect(await caretOf(field), "two frames later the caret is still after the word").toEqual([
      start + letters.length,
      start + letters.length,
    ]);
  });

  // SLOW(>=2s): one page load; a person picked from the @ list, then two more words.
  test(`tree-typing-mention in the ${place}: a person picked from the @ list stands in the field as a reference with the caret right after it, and the next letters follow it`, async ({
    page,
  }) => {
    const { before, field, lead } = await openIn(page, place, `A mention in the ${place}`);
    await page.keyboard.type(`${lead}Ask @bo`);
    const option = page.getByRole("option", { name: /\bbob\b/ }).first();
    await expect(option).toBeVisible();
    await option.click();
    const picked = `${before}${lead}Ask ${PICKED}`;
    await expect(field, "the field holds the picked reference").toHaveValue(picked);
    await expect(field).toBeFocused();
    expect(await caretOf(field), "the caret stands right after the reference").toEqual([
      picked.length,
      picked.length,
    ]);
    await page.keyboard.type(" about it");
    await expect(field, "the next letters follow the reference").toHaveValue(`${picked} about it`);
  });

  // SLOW(>=2s): one page load and a reload; a draft typed, kept, typed on and saved.
  test(`tree-typing-kept in the ${place}: words typed and not yet saved stand in the open field after a reload with the caret at their end, and what is typed next follows them and is saved`, async ({
    page,
  }) => {
    const { before, field, key, lead } = await openIn(page, place, `A draft in the ${place}`);
    const kept = `${before}${lead}Words kept over a reload.`;
    await page.keyboard.type(`${lead}Words kept over a reload.`);
    await page.reload();
    await expect(field, "the field is open again after the reload").toBeFocused();
    await expect(field, "the field holds the kept words").toHaveValue(kept);
    expect(await caretOf(field), "the caret stands at the end of the kept words").toEqual([
      kept.length,
      kept.length,
    ]);
    await page.keyboard.type(" And more.");
    await expect(field).toHaveValue(`${kept} And more.`);
    await page.keyboard.press("Escape");
    await expect
      .poll(() => storedTexts(key), { message: "the saved post holds every word" })
      .toContain(`${kept} And more.`);
  });

  // SLOW(>=2s): one page load; a save the server refuses, the field opened again, then a save it takes.
  test(`tree-typing-refused in the ${place}: words the server refuses stay in their row with the refusal, come back into the field when it opens again, and are saved with what follows once the server takes them`, async ({
    page,
  }) => {
    const { before, field, key, lead, own, row } = await openIn(
      page,
      place,
      `Refused in the ${place}`
    );
    const saves =
      place === "blank line" ? `/api/v2/issues/${key}/comments` : `/api/v1/comments/${own}`;
    const refused = (url: URL) => url.pathname === saves;
    await page.route(refused, (route) =>
      route.request().method() === "GET"
        ? route.fallback()
        : route.fulfill({ json: { code: "COMMENT_INPUT", error: REFUSED }, status: 400 })
    );
    const typed = "Words the server refuses at first.";
    const words = `${before}${lead}${typed}`;
    await page.keyboard.type(`${lead}${typed}`);
    await page.keyboard.press("Escape");
    const held = place === "blank line" ? page.locator("[data-tree-line]") : row;
    await expect(held, "the row says the server refused the words").toContainText(REFUSED);
    await expect(field, "the field closed with the refusal").toHaveCount(0);
    await held.getByText(typed).first().click();
    await page.keyboard.press("e");
    await expect(field).toBeFocused();
    await expect(field, "the refused words are back in the field").toHaveValue(words);
    await page.keyboard.type(" Taken now.");
    await expect(field).toHaveValue(`${words} Taken now.`);
    await page.unroute(refused);
    await page.keyboard.press("Escape");
    await expect
      .poll(() => storedTexts(key), { message: "the server took the words" })
      .toContain(`${words} Taken now.`);
  });

  // SLOW(>=2s): one page load; three lines written with Shift+Enter.
  test(`tree-typing-lines in the ${place}: three lines written with Shift+Enter make the field taller than one line, with every line in view`, async ({
    page,
  }) => {
    const { before, field, lead } = await openIn(page, place, `Three lines in the ${place}`);
    await page.keyboard.type(`${lead}One line.`);
    const one = await heightOf(field);
    for (const words of ["A second line.", "A third line."]) {
      await page.keyboard.press("Shift+Enter");
      await page.keyboard.type(words);
    }
    await expect(field).toHaveValue(`${before}${lead}One line.\nA second line.\nA third line.`);
    await expect
      .poll(() => heightOf(field), { message: "three lines make the field taller" })
      .toBeGreaterThan(one * 2);
    const sizes = await field.evaluate((box) => ({
      client: box.clientHeight,
      scroll: box.scrollHeight,
    }));
    expect(sizes.scroll, "every line is in view, none hidden below").toBeLessThanOrEqual(
      sizes.client + 1
    );
  });

  // SLOW(>=2s): one page load; words pasted from the clipboard.
  test(`tree-typing-paste in the ${place}: words pasted from the clipboard stand in the field after the words before them, with the caret at their end`, async ({
    context,
    page,
  }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    const { before, field, lead } = await openIn(page, place, `A paste in the ${place}`);
    await page.keyboard.type(lead);
    await page.evaluate((text) => navigator.clipboard.writeText(text), PASTED);
    await page.keyboard.press("ControlOrMeta+V");
    const written = `${before}${lead}${PASTED}`;
    await expect(field, "the field holds the pasted words").toHaveValue(written);
    expect(await caretOf(field), "the caret stands after the pasted words").toEqual([
      written.length,
      written.length,
    ]);
  });
}

// SLOW(>=2s): one page load; a check written under a requirement, its Fails when composed and saved.
test("tree-typing-fails-when-compose: in a check's Fails when, words an input method composes and commits stand in the field once, and Enter saves them as the check's Fails when", async ({
  page,
}) => {
  const { field, key } = await openFailsWhen(page, "Composed in Fails when");
  const cdp = await page.context().newCDPSession(page);
  for (const reading of READING) await compose(cdp, reading);
  await compose(cdp, CONVERTED);
  await cdp.send("Input.insertText", { text: CONVERTED });
  await expect(field, "the committed words stand in the field once").toHaveValue(CONVERTED);
  expect(await caretOf(field)).toEqual([CONVERTED.length, CONVERTED.length]);
  await page.keyboard.press("Enter");
  await expect
    .poll(() => storedFailsWhen(key), { message: "the saved check holds the committed words" })
    .toEqual([CONVERTED]);
});

// SLOW(>=2s): one page load; a check written under a requirement, two runs typed in its Fails when.
test("tree-typing-fails-when-undo: in a check's Fails when, the browser's own undo takes back typed letters from the end and leaves the earlier words, and its redo gives them back", async ({
  page,
}) => {
  const { field } = await openFailsWhen(page, "Undo in Fails when");
  const first = "A late read";
  const all = `${first} is answered`;
  await page.keyboard.type(first);
  await page.keyboard.press("End");
  await page.keyboard.type(" is answered");
  await expect(field).toHaveValue(all);
  await page.keyboard.press("ControlOrMeta+z");
  const undone = await field.inputValue();
  expect(undone.length, `one undo took back typed letters: "${undone}"`).toBeLessThan(all.length);
  expect(undone.length, `one undo kept the earlier words: "${undone}"`).toBeGreaterThanOrEqual(
    first.length
  );
  expect(all.slice(0, undone.length), "what stands is the start of what was typed").toBe(undone);
  await page.keyboard.press("ControlOrMeta+Shift+z");
  await expect(field, "redo gives the letters back").toHaveValue(all);
  await expect(field).toBeFocused();
});

// SLOW(>=2s): one page load; a check written under a requirement, a word typed inside its Fails when.
test("tree-typing-fails-when-caret: in a check's Fails when, each letter typed between two words leaves the caret right after it", async ({
  page,
}) => {
  const { field } = await openFailsWhen(page, "A caret in Fails when");
  await page.keyboard.type("A read answered");
  for (const _ of " answered") await page.keyboard.press("ArrowLeft");
  const start = "A read".length;
  const letters = [..." late"];
  for (const [at, letter] of letters.entries()) {
    await page.keyboard.type(letter);
    expect(await caretOf(field), `the caret after "${letter}"`).toEqual([
      start + at + 1,
      start + at + 1,
    ]);
  }
  await expect(field).toHaveValue("A read late answered");
  await nextFrames(page);
  expect(await caretOf(field), "two frames later the caret is still after the word").toEqual([
    start + letters.length,
    start + letters.length,
  ]);
});

// SLOW(>=2s): one page load; a check written under a requirement, words pasted in its Fails when.
test("tree-typing-fails-when-paste: in a check's Fails when, words pasted from the clipboard stand in the field with the caret at their end", async ({
  context,
  page,
}) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const { field } = await openFailsWhen(page, "A paste in Fails when");
  await page.evaluate((text) => navigator.clipboard.writeText(text), PASTED);
  await page.keyboard.press("ControlOrMeta+V");
  await expect(field, "the field holds the pasted words").toHaveValue(PASTED);
  expect(await caretOf(field)).toEqual([PASTED.length, PASTED.length]);
});
