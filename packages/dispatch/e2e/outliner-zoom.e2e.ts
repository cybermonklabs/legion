/** @stack real a block's address opens the live document zoomed to that block, the margin keeps
 * only the zoom's threads, and a peer reads what the zoomed reader types */
import {
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  listComments,
  listIssueArtifacts,
  renameArtifact,
} from "./api";
import {
  barAction,
  composer,
  connectedDot,
  documentEditor,
  marginCard,
  placeCaret,
  selectEditorQuote,
} from "./editor";
import { outlineTimingFixtures } from "./outline-timing";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const SPEC = [
  "# Harbour plan",
  "Opening words about tides",
  "## Moorings",
  "Moorings keep the boats",
  "- Outer ring\n  - Middle ring\n    - Inner buoy words\n  - Second middle\n- Far ring",
  "## Berths",
  "| Boat | Berth |\n| --- | --- |\n| Skiff | North quay |\n| Dory | South quay |",
  "# Far section",
  "Far words stay outside",
  ':::callout{kind="note"}\nCompass note\n\nSpare needle words\n:::',
].join("\n\n");

const MOORINGS = [
  "Moorings",
  "Moorings keep the boats",
  "Outer ring",
  "Middle ring",
  "Inner buoy words",
  "Second middle",
  "Far ring",
];

interface Harbour {
  readonly artifact: string;
  readonly ids: {
    readonly harbour: string;
    readonly inner: string;
    readonly middleItem: string;
    readonly moorings: string;
    readonly needle: string;
    readonly north: string;
    readonly outerItem: string;
  };
  readonly key: string;
  readonly name: string;
  readonly path: string;
}

interface Paints {
  cardTops: number[];
  lastChange: number;
  looks: number;
  outside: string[];
  outsideCards: number;
  pathLate: number;
  rowLate: number;
  rowTops: number[];
}

declare global {
  interface Window {
    __zoomPaints?: Paints;
  }
}

interface Watch {
  readonly allowed: readonly string[];
  readonly card?: string;
  readonly outsideCard?: string;
  readonly row: string;
}

function watchPaints({ allowed, card, outsideCard, row }: Watch): void {
  const paints: Paints = {
    cardTops: [],
    lastChange: performance.now(),
    looks: 0,
    outside: [],
    outsideCards: 0,
    pathLate: 0,
    rowLate: 0,
    rowTops: [],
  };
  window.__zoomPaints = paints;
  const shows = (element: Element) =>
    typeof element.checkVisibility === "function"
      ? element.checkVisibility({ visibilityProperty: true })
      : element.getClientRects().length > 0 && getComputedStyle(element).visibility !== "hidden";
  const shownTexts = (root: Element) => {
    const found: { element: Element; words: string }[] = [];
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const parent = node.parentElement;
      const words = node.textContent?.trim() ?? "";
      if (parent === null || words === "" || parent.closest('[contenteditable="false"]') !== null)
        continue;
      if (shows(parent)) found.push({ element: parent, words });
    }
    return found;
  };
  const place = (element: Element) => Math.round(element.getBoundingClientRect().top);
  const keep = (list: number[], value: number) => {
    if (list.at(-1) !== value) list.push(value);
  };
  const look = (framed = false) => {
    paints.looks += 1;
    const editor = document.querySelector('.ProseMirror[role="textbox"]');
    if (editor !== null) {
      const texts = shownTexts(editor);
      for (const { words } of texts) {
        if (!allowed.some((kept) => kept.includes(words)) && !paints.outside.includes(words)) {
          paints.outside.push(words);
        }
      }
      if (texts.length > 0) {
        const path = document.querySelector("[data-outline-crumbs]");
        if (path === null || !shows(path)) paints.pathLate += 1;
      }
      const shownRow = texts.find(({ words }) => words === row)?.element;
      const drawn = texts.length > 0 || paints.rowTops.length > 0;
      if (framed && drawn && shownRow === undefined) paints.rowLate += 1;
      if (framed && shownRow !== undefined) keep(paints.rowTops, place(shownRow));
    }
    const kept = card === undefined ? null : document.querySelector(`[data-margin-item="${card}"]`);
    if (framed && kept !== null && shows(kept)) keep(paints.cardTops, place(kept));
    const left =
      outsideCard === undefined
        ? null
        : document.querySelector(`[data-margin-item="${outsideCard}"]`);
    if (left !== null && shows(left)) paints.outsideCards += 1;
  };
  const watched = ".ProseMirror, [data-outline-crumbs], [data-margin-item]";
  new MutationObserver((records) => {
    if (
      records.some((record) => {
        const target =
          record.target instanceof Element ? record.target : record.target.parentElement;
        return target?.closest(watched) != null;
      })
    ) {
      paints.lastChange = performance.now();
    }
    look();
  }).observe(document, {
    attributes: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  const frame = () => {
    look(true);
    requestAnimationFrame(frame);
  };
  requestAnimationFrame(frame);
}

async function paintsOf(page: Page): Promise<Paints> {
  const paints = await page.evaluate(() => window.__zoomPaints);
  if (paints === undefined) throw new Error("The paint watcher did not start");
  return paints;
}

async function watchAgain(page: Page): Promise<void> {
  await page.evaluate(() => {
    const paints = window.__zoomPaints;
    if (paints === undefined) throw new Error("The paint watcher did not start");
    Object.assign(paints, {
      cardTops: [],
      lastChange: performance.now(),
      looks: 0,
      outside: [],
      outsideCards: 0,
      pathLate: 0,
      rowLate: 0,
      rowTops: [],
    });
  });
}

async function harbour(page: Page): Promise<Harbour> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: SPEC, title: "Harbour" });
  const path = `/issues/${issue.key}/spec`;
  const editor = documentEditor(page);
  const idOf = async (element: Locator) => {
    const id = await element.getAttribute("data-block-id");
    if (!id) throw new Error("A block of the harbour has no ID");
    return id;
  };
  const read = async () => {
    await page.goto(path);
    await expect(editor).toContainText("Spare needle words");
    await expect(connectedDot(page)).toHaveText("connected");
    return {
      harbour: await idOf(editor.getByRole("heading", { name: "Harbour plan" })),
      inner: await idOf(editor.locator("li p", { hasText: "Inner buoy words" })),
      middleItem: await idOf(editor.locator("li", { hasText: "Middle ring" }).last()),
      moorings: await idOf(editor.getByRole("heading", { name: "Moorings" })),
      needle: await idOf(editor.locator("p", { hasText: "Spare needle words" })),
      north: await idOf(editor.locator("td", { hasText: "North quay" })),
      outerItem: await idOf(editor.locator("li", { hasText: "Outer ring" }).first()),
    };
  };
  const first = await read();
  await expect.poll(read).toEqual(first);
  const artifacts = await listIssueArtifacts(issue.key);
  const name = artifacts.find((artifact) => artifact.id === issue.primary_artifact_id)?.name;
  if (!name) throw new Error("The harbour issue has no spec");
  return { artifact: issue.primary_artifact_id, ids: first, key: issue.key, name, path };
}

async function openAddress(page: Page, address: string): Promise<void> {
  await page.goto("about:blank");
  await page.goto(address);
}

function crumbs(page: Page): Locator {
  return page.locator("[data-outline-crumbs] a:not([hidden])");
}

function press(target: Locator) {
  return test.info().project.use.hasTouch === true ? target.tap() : target.click();
}

async function atMost800(page: Page): Promise<void> {
  if ((page.viewportSize()?.width ?? 0) > 800)
    await page.setViewportSize({ height: 900, width: 800 });
}

async function expectShown(page: Page, shown: readonly string[], hidden: readonly string[]) {
  const editor = documentEditor(page);
  for (const words of shown) await expect(editor.getByText(words, { exact: true })).toBeVisible();
  for (const words of hidden) await expect(editor.getByText(words, { exact: true })).toBeHidden();
}

async function expectNothingMoved(page: Page, { margin = false } = {}) {
  await expect(connectedDot(page)).toHaveText("connected");
  await expect
    .poll(
      () =>
        page.evaluate(() => performance.now() - (window.__zoomPaints?.lastChange ?? Number.NaN)),
      { message: "the document and its margin stay still for 600 ms" }
    )
    .toBeGreaterThan(600);
  const paints = await paintsOf(page);
  expect(paints.looks, "the watcher saw the page").toBeGreaterThan(0);
  expect(paints.rowTops.length, "the zoomed row was painted").toBeGreaterThan(0);
  expect(paints.outside, "words outside the zoom painted").toEqual([]);
  expect(paints.pathLate, "paints of the row before its path").toBe(0);
  expect(paints.rowLate, "frames of the zoom without its row").toBe(0);
  expect(paints.rowTops, "the row's place after the first paint").toHaveLength(1);
  if (margin) {
    expect(paints.cardTops, "the kept thread's place after its first paint").toHaveLength(1);
    expect(paints.outsideCards, "paints of the thread outside the zoom").toBe(0);
  }
}

async function expectOneLine(page: Page) {
  const path = page.locator("[data-outline-crumbs]");
  await expect(path).toBeVisible();
  const { height, line } = await path.evaluate((element) => ({
    height: element.getBoundingClientRect().height,
    line: Number.parseFloat(getComputedStyle(element).lineHeight),
  }));
  expect(height).toBeLessThan(line * 1.5);
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= document.documentElement.clientWidth
    )
  ).toBe(true);
}

interface Sight {
  readonly hidden: readonly string[];
  readonly nearest?: string;
  readonly shown: readonly string[];
  readonly zoomedTo: string | null;
}

async function timedAct(page: Page, sight: Sight, act: () => Promise<unknown>) {
  const observation = await page.evaluateHandle(({ hidden, nearest, shown, zoomedTo }) => {
    let actedAt: number | null = null;
    const visible = (element: Element) =>
      typeof element.checkVisibility === "function"
        ? element.checkVisibility({ visibilityProperty: true })
        : element.getClientRects().length > 0 && getComputedStyle(element).visibility !== "hidden";
    const wordsOf = (element: Element) => {
      const copy = element.cloneNode(true);
      if (!(copy instanceof Element)) return "";
      for (const chrome of copy.querySelectorAll('[contenteditable="false"]')) chrome.remove();
      return copy.textContent?.trim() ?? "";
    };
    const sees = () => {
      const editor = document.querySelector('.ProseMirror[role="textbox"]');
      if (editor === null) return false;
      const zoomed = editor.hasAttribute("data-outline-zoomed")
        ? (editor.querySelector("[data-outline-zoom-row]")?.getAttribute("data-block-id") ?? "")
        : null;
      if (zoomed !== zoomedTo) return false;
      const before = editor.previousElementSibling;
      const path = before?.matches("[data-outline-crumbs]") ? before : null;
      if ((zoomedTo !== null) !== (path !== null && visible(path))) return false;
      if (nearest !== undefined) {
        const links = path === null ? [] : [...path.querySelectorAll("a")].filter(visible);
        if (links.at(-1)?.textContent !== nearest) return false;
      }
      const blocks = [...editor.querySelectorAll("p, h1, h2, h3, h4, h5, h6, th, td")];
      const showing = (words: string) =>
        blocks.some((block) => wordsOf(block) === words && visible(block));
      return shown.every(showing) && !hidden.some(showing);
    };
    const { promise: result, resolve } = Promise.withResolvers<number | null>();
    const types = ["pointerdown", "mousedown", "touchstart", "keydown", "click", "popstate"];
    let done = false;
    let painting = false;
    const finish = (ms: number | null) => {
      if (done) return;
      done = true;
      observer.disconnect();
      clearTimeout(timeout);
      for (const type of types) window.removeEventListener(type, acted, { capture: true });
      resolve(ms);
    };
    const check = () => {
      if (done || painting || actedAt === null || !sees()) return;
      painting = true;
      const from = actedAt;
      requestAnimationFrame(() => {
        if (done || !sees()) {
          painting = false;
          return;
        }
        requestAnimationFrame(() => {
          painting = false;
          if (!done && sees()) finish(performance.now() - from);
        });
      });
    };
    const observer = new MutationObserver(check);
    observer.observe(document.body, {
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
    const frame = () => {
      check();
      if (!done) requestAnimationFrame(frame);
    };
    const acted = (event: Event) => {
      if (actedAt !== null) return;
      actedAt = event.timeStamp;
      requestAnimationFrame(frame);
    };
    const timeout = setTimeout(() => finish(null), 3_000);
    for (const type of types) window.addEventListener(type, acted, { capture: true });
    return { result };
  }, sight);
  let ms: number | null;
  try {
    await act();
    ms = await observation.evaluate(({ result }) => result);
  } finally {
    await observation.dispose();
  }
  expect(ms, `the act showed ${JSON.stringify(sight)}`).not.toBeNull();
  expect(ms ?? Number.POSITIVE_INFINITY, "act-to-paint latency (ms)").toBeLessThan(200);
  test.info().annotations.push({ description: `${Math.round(ms ?? 0)}`, type: "zoom-paint-ms" });
}

async function setReviewPanel(page: Page, open: boolean): Promise<void> {
  const sheet = page.getByTestId("margin-sheet");
  const toggle = page.getByRole("button", {
    name: open ? /^Open review panel/ : /^Close review panel/,
  });
  await toggle.click();
  await expect(sheet).toHaveAttribute("data-expanded", String(open));
}

async function selectRow(page: Page, words: string): Promise<void> {
  await placeCaret(page, "after", words);
  await page.keyboard.press("Escape");
  await expect(documentEditor(page).locator("[data-outline-selected]")).toHaveCount(1);
  await expect(documentEditor(page).locator("[data-outline-selected]")).toContainText(words);
}

// SLOW(>=2s): Opens a real live document once for its block IDs, then again at a heading's address.
test("the zoom of a heading's address draws only its section and its path from the first paint @phone", async ({
  page,
}) => {
  await atMost800(page);
  const { ids, name, path } = await harbour(page);
  await page.addInitScript(watchPaints, { allowed: MOORINGS, row: "Moorings keep the boats" });
  await openAddress(page, `${path}#b-${ids.moorings}`);
  await expectShown(
    page,
    ["Moorings", "Moorings keep the boats", "Inner buoy words", "Far ring"],
    ["Harbour plan", "Opening words about tides", "Berths", "Skiff", "Far words stay outside"]
  );
  await expect(crumbs(page)).toHaveText([name, "Harbour plan"]);
  await expect(crumbs(page).first()).toHaveAttribute("href", path);
  await expect(crumbs(page).last()).toHaveAttribute("href", `${path}#b-${ids.harbour}`);
  await expect(documentEditor(page)).toHaveAttribute("data-outline-zoomed", "");
  await expect(page).toHaveURL(`${path}#b-${ids.moorings}`);
  await expectOneLine(page);
  await expectNothingMoved(page);
});

// SLOW(>=2s): Opens a real live document at the address of words deep in a nested list.
test("the zoom of a nested item's address draws the item at depth 0 under the path of its parents @phone", async ({
  page,
}) => {
  await atMost800(page);
  const { ids, name, path } = await harbour(page);
  const outer = documentEditor(page).getByText("Outer ring", { exact: true });
  const topLeft = await outer.evaluate((words) => {
    const list = words.closest("ul");
    const indent = list === null ? 0 : Number.parseFloat(getComputedStyle(list).marginLeft);
    return words.getBoundingClientRect().left - indent;
  });
  await page.addInitScript(watchPaints, { allowed: ["Inner buoy words"], row: "Inner buoy words" });
  await openAddress(page, `${path}#b-${ids.inner}`);
  await expectShown(
    page,
    ["Inner buoy words"],
    ["Outer ring", "Middle ring", "Second middle", "Far ring", "Moorings keep the boats"]
  );
  await expect(crumbs(page)).toHaveText([
    name,
    "Harbour plan",
    "Moorings",
    "Outer ring",
    "Middle ring",
  ]);
  const inner = documentEditor(page).getByText("Inner buoy words", { exact: true });
  const zoomedLeft = await inner.evaluate((words) => words.getBoundingClientRect().left);
  expect(Math.abs(zoomedLeft - topLeft)).toBeLessThan(2);
  await expectOneLine(page);
  await expectNothingMoved(page);
});

// SLOW(>=2s): Opens a real live document at the address of one cell of a table.
test("the zoom of a table cell's address draws its whole table @phone", async ({ page }) => {
  await atMost800(page);
  const { ids, name, path } = await harbour(page);
  await page.addInitScript(watchPaints, {
    allowed: ["Boat", "Berth", "Skiff", "North quay", "Dory", "South quay"],
    row: "North quay",
  });
  await openAddress(page, `${path}#b-${ids.north}`);
  await expectShown(
    page,
    ["Skiff", "North quay", "Dory", "South quay"],
    ["Berths", "Moorings keep the boats", "Opening words about tides", "Far words stay outside"]
  );
  await expect(crumbs(page)).toHaveText([name, "Harbour plan", "Berths"]);
  await expectNothingMoved(page);
});

const LEDGER_ROWS = Array.from({ length: 60 }, (_, index) => [
  `Berth ${index + 1}`,
  `Keeper ${index + 1}`,
]);

const LEDGER = [
  "# Quay ledger",
  "Words before the long table",
  [
    "| Berth | Keeper |",
    "| --- | --- |",
    ...LEDGER_ROWS.map(([berth, keeper]) => `| ${berth} | ${keeper} |`),
  ].join("\n"),
  "# Later part",
  "Words after the long table",
].join("\n\n");

// SLOW(>=2s): Opens a real live document at the address of a cell in row 57 of a 60-row table, pages the table and comes Back from another tab.
test("the zoom of the address of a cell past a table's first 50 rows draws the whole table with that row shown, and again on Back after the reader paged the table @phone", async ({
  page,
}) => {
  await atMost800(page);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: LEDGER, title: "Quay ledger" });
  const path = `/issues/${issue.key}/spec`;
  await page.goto(path);
  await expect(documentEditor(page)).toContainText("Words after the long table");
  await expect(connectedDot(page)).toHaveText("connected");
  const cell = documentEditor(page).locator("td", { hasText: /^Keeper 57$/ });
  await expect(cell).toHaveCount(1);
  const id = await cell.getAttribute("data-block-id");
  if (!id) throw new Error("The cell in row 57 has no ID");
  await page.addInitScript(watchPaints, {
    allowed: ["Berth", "Keeper", ...LEDGER_ROWS.flat()],
    row: "Keeper 57",
  });
  await openAddress(page, `${path}#b-${id}`);
  const inside = ["Keeper 57", "Berth 1", "Keeper 60"];
  const outside = ["Words before the long table", "Later part", "Words after the long table"];
  await expectShown(page, inside, outside);
  await expect(crumbs(page)).toHaveCount(2);
  await expect(crumbs(page).nth(1)).toHaveText("Quay ledger");
  await expectNothingMoved(page);

  await press(page.getByRole("button", { exact: true, name: "Read by page" }));
  await expect(cell).toBeHidden();
  await press(page.getByRole("tab", { exact: true, name: "Activity" }));
  await expect(page).toHaveURL(`/issues/${issue.key}/activity`);
  await watchAgain(page);
  await page.goBack();
  await expect(page).toHaveURL(`${path}#b-${id}`);
  await expectShown(page, inside, outside);
  await expectNothingMoved(page);
});

// SLOW(>=2s): Opens the 4,392-block document once for the ID of a block near its end, then cold at that block's address.
test("the zoom of the address of a block near the end of a 4,392-block document draws that block in the first frame, and nothing moves after it @phone", async ({
  page,
}) => {
  await atMost800(page);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${outlineTimingFixtures[0].body}\n\nTyping perch`,
    title: "Long samples",
  });
  const path = `/issues/${issue.key}/spec`;
  await page.goto(path);
  const block = documentEditor(page).locator("p", { hasText: /^Sample 4380$/ });
  await expect(block).toHaveCount(1);
  await expect(connectedDot(page)).toHaveText("connected");
  const id = await block.getAttribute("data-block-id");
  if (!id) throw new Error("Sample 4380 has no ID");
  await page.addInitScript(watchPaints, { allowed: ["Sample 4380"], row: "Sample 4380" });
  await openAddress(page, `${path}#b-${id}`);
  await expectShown(
    page,
    ["Sample 4380"],
    ["Sample 1", "Sample 2", "Sample 4379", "Sample 4381", "Typing perch"]
  );
  await expect(crumbs(page)).toHaveCount(1);
  await expect(page).toHaveURL(`${path}#b-${id}`);
  await expectNothingMoved(page);
});

// SLOW(>=2s): Opens a real live document at the address of a callout's second paragraph.
test("the zoom of the address of a callout's second paragraph draws the whole callout @phone", async ({
  page,
}) => {
  await atMost800(page);
  const { ids, name, path } = await harbour(page);
  await page.addInitScript(watchPaints, {
    allowed: ["Compass note", "Spare needle words"],
    row: "Spare needle words",
  });
  await openAddress(page, `${path}#b-${ids.needle}`);
  await expectShown(
    page,
    ["Compass note", "Spare needle words"],
    ["Far words stay outside", "Far section", "Moorings keep the boats"]
  );
  await expect(crumbs(page)).toHaveText([name, "Far section"]);
  await expect(page).toHaveURL(`${path}#b-${ids.needle}`);
  await expectNothingMoved(page);
});

// SLOW(>=2s): Writes two real anchored comments, opens the document zoomed beside its margin, then comments inside the zoom.
test("the margin of the zoom keeps the comment on words inside it in place, takes a new one there at 390 px, and never draws one outside it @phone", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice", { viewport: { height: 1000, width: 1440 } });
  try {
    const page = await alice.newPage();
    const { ids, key, path } = await harbour(page);
    const inside = await createComment(key, {
      anchor: { artifact: "spec", quote: "keep the boats" },
      body: "Which boats stay?",
    });
    const outside = await createComment(key, {
      anchor: { artifact: "spec", quote: "stay outside" },
      body: "Why outside?",
    });
    if (inside.anchor === null) throw new Error("The comment inside has no anchor");
    await page.addInitScript(watchPaints, {
      allowed: MOORINGS,
      card: inside.id,
      outsideCard: outside.id,
      row: "Inner buoy words",
    });
    await openAddress(page, `${path}#b-${ids.moorings}`);
    const card = marginCard(page, inside.id);
    await expect(card).toBeVisible();
    await expect(marginCard(page, outside.id)).toHaveCount(0);
    const words = documentEditor(page).locator(`[data-id="${inside.anchor.mark_id}"]`);
    await expect(words).toHaveText("keep the boats");
    await expect
      .poll(async () => {
        const [cardTop, wordsTop] = await Promise.all([
          card.evaluate((element) => element.getBoundingClientRect().top),
          words.evaluate((element) => element.getBoundingClientRect().top),
        ]);
        return Math.abs(cardTop - wordsTop) < 8;
      })
      .toBe(true);
    await expectNothingMoved(page, { margin: true });

    for (const width of [800, 390]) {
      await page.setViewportSize({ height: 900, width });
      await setReviewPanel(page, true);
      await expect(marginCard(page, inside.id)).toBeVisible();
      await expect(marginCard(page, outside.id)).toHaveCount(0);
      await setReviewPanel(page, false);
    }

    await selectEditorQuote(page, "buoy");
    await barAction(page, "Comment");
    const draft = composer(page);
    await draft.getByLabel("Comment").fill("Which buoy is this?");
    await draft.getByRole("button", { exact: true, name: "Send" }).click();
    await expect
      .poll(async () =>
        (await listComments(key))
          .filter((comment) => comment.body === "Which buoy is this?")
          .map((comment) => comment.anchor?.quote)
      )
      .toEqual(["buoy"]);
    const added = (await listComments(key)).find(
      (comment) => comment.body === "Which buoy is this?"
    );
    if (added?.anchor == null) throw new Error("The new comment has no anchor");
    await setReviewPanel(page, true);
    await expect(marginCard(page, added.id)).toBeVisible();
    await expect(
      documentEditor(page, { behindDialog: true }).locator(`[data-id="${added.anchor.mark_id}"]`)
    ).toHaveText("buoy");
    await expect(page.locator(".ProseMirror[data-outline-zoomed]")).toBeVisible();
    await expect(marginCard(page, outside.id)).toHaveCount(0);
    await setReviewPanel(page, false);

    expect((await paintsOf(page)).outsideCards, "paints of the thread outside the zoom").toBe(0);
    await crumbs(page).first().click();
    await expect(page).toHaveURL(path);
    await setReviewPanel(page, true);
    await expect(marginCard(page, outside.id)).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): Two real readers share the live room; one types inside a zoom.
test("what a zoomed reader types shows within 200 ms and reaches a second reader who sees the whole document", async ({
  page,
  browser,
}) => {
  await atMost800(page);
  const { ids, key, path } = await harbour(page);
  await openAddress(page, `${path}#b-${ids.moorings}`);
  await expect(connectedDot(page)).toHaveText("connected");
  await expectShown(page, ["Moorings keep the boats"], ["Far words stay outside"]);
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    await other.goto(`/issues/${key}/spec`);
    await expect(connectedDot(other)).toHaveText("connected");
    await placeCaret(page, "after", "Moorings keep the boats");
    await page.keyboard.type(" at night");
    await timedAct(
      page,
      {
        hidden: ["Far words stay outside"],
        shown: ["Moorings keep the boats at night!"],
        zoomedTo: ids.moorings,
      },
      () => page.keyboard.press("!")
    );
    await expect(
      documentEditor(other).locator("p", { hasText: "Moorings keep the boats at night!" })
    ).toBeVisible();
    await expect(
      documentEditor(other).getByText("Far words stay outside", { exact: true })
    ).toBeVisible();
    await expect(documentEditor(other)).not.toHaveAttribute("data-outline-zoomed", "");
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): Two real readers share the live room; one deletes the row the other is zoomed into.
test("when a peer deletes the zoomed row the reader goes to the row above it, and the address follows", async ({
  page,
  browser,
}) => {
  await atMost800(page);
  const { ids, key, name, path } = await harbour(page);
  await openAddress(page, `${path}#b-${ids.inner}`);
  await expect(connectedDot(page)).toHaveText("connected");
  await expectShown(page, ["Inner buoy words"], ["Middle ring"]);
  const steps = await page.evaluate(() => history.length);
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    await other.goto(`/issues/${key}/spec`);
    await expect(connectedDot(other)).toHaveText("connected");
    await selectRow(other, "Inner buoy words");
    await other.keyboard.press("Delete");
    await expect(documentEditor(other).getByText("Inner buoy words")).toHaveCount(0);
    await expect(page).toHaveURL(`${path}#b-${ids.middleItem}`);
    await expectShown(page, ["Middle ring"], ["Outer ring", "Second middle", "Far ring"]);
    await expect(documentEditor(page).getByText("Inner buoy words")).toHaveCount(0);
    await expect(crumbs(page)).toHaveText([name, "Harbour plan", "Moorings", "Outer ring"]);
    expect(await page.evaluate(() => history.length), "the address was replaced").toBe(steps);
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): Renames a real project document while a reader is zoomed into it.
test("the first crumb shows the document's new name after a rename", async ({ page }) => {
  await atMost800(page);
  await createProject({ key: "CORE", name: "Core" });
  const { artifact } = await createProjectDocument("CORE", {
    content:
      "# Chart room\n\nTide tables\n\n## Inner room\n\nInner words\n\n# Other room\n\nOther words",
    name: "Harbour charts.md",
  });
  const path = `/projects/CORE/documents/${artifact.slug}`;
  await page.goto(path);
  const inner = documentEditor(page).getByRole("heading", { name: "Inner room" });
  const id = await inner.getAttribute("data-block-id");
  if (id === null) throw new Error("The inner heading has no ID");
  await openAddress(page, `${path}#b-${id}`);
  await expectShown(page, ["Inner words"], ["Tide tables", "Other words"]);
  await expect(crumbs(page)).toHaveText([artifact.name, "Chart room"]);
  const renamed = await renameArtifact(artifact.id, { name: "Tide charts.md" });
  expect(renamed.name).not.toBe(artifact.name);
  await expect(crumbs(page)).toHaveText([renamed.name, "Chart room"]);
  await expectShown(page, ["Inner words"], ["Tide tables", "Other words"]);
});

// SLOW(>=2s): Presses two crumbs, then walks the history back, reloads and walks it forward.
test("the zoom follows each crumb, Back and Forward within 200 ms, and reload keeps each level @phone", async ({
  page,
}) => {
  await atMost800(page);
  const { ids, path } = await harbour(page);
  await page.goto(`${path}#b-${ids.inner}`);
  await expectShown(page, ["Inner buoy words"], ["Moorings keep the boats"]);
  const moorings: Sight = {
    hidden: ["Far words stay outside", "Skiff"],
    shown: ["Moorings keep the boats", "Inner buoy words"],
    zoomedTo: ids.moorings,
  };
  const innerItem = await documentEditor(page)
    .locator("[data-outline-zoom-row]")
    .getAttribute("data-block-id");
  if (innerItem === null) throw new Error("The zoomed row has no ID");
  const inner: Sight = {
    hidden: ["Moorings keep the boats", "Middle ring"],
    shown: ["Inner buoy words"],
    zoomedTo: innerItem,
  };
  const whole: Sight = {
    hidden: [],
    shown: ["Opening words about tides", "Far words stay outside"],
    zoomedTo: null,
  };
  await timedAct(page, moorings, () =>
    crumbs(page)
      .filter({ hasText: /^Moorings$/ })
      .click()
  );
  await expect(page).toHaveURL(`${path}#b-${ids.moorings}`);
  await timedAct(page, whole, () => crumbs(page).first().click());
  await expect(page).toHaveURL(path);
  await expect(page.locator("[data-outline-crumbs]")).toBeHidden();

  await timedAct(page, moorings, () => page.goBack());
  await expect(page).toHaveURL(`${path}#b-${ids.moorings}`);
  await timedAct(page, inner, () => page.goBack());
  await expect(page).toHaveURL(`${path}#b-${ids.inner}`);
  await page.reload();
  await expectShown(page, ["Inner buoy words"], ["Moorings keep the boats"]);
  await expect(crumbs(page).last()).toHaveText("Middle ring");
  await timedAct(page, moorings, () => page.goForward());
  await expect(page).toHaveURL(`${path}#b-${ids.moorings}`);
  await timedAct(page, whole, () => page.goForward());
  await expect(page).toHaveURL(path);
});

// SLOW(>=2s): Opens a real live document at an address that names no block of it.
test("an address whose block the document does not hold opens the whole document", async ({
  page,
}) => {
  await atMost800(page);
  const { path } = await harbour(page);
  await openAddress(page, `${path}#b-00000000-0000-4000-8000-000000000000`);
  await expect(connectedDot(page)).toHaveText("connected");
  await expectShown(
    page,
    ["Harbour plan", "Moorings keep the boats", "Far words stay outside"],
    []
  );
  await expect(documentEditor(page)).not.toHaveAttribute("data-outline-zoomed", "");
  await expect(page.locator("[data-outline-crumbs]")).toBeHidden();
});

// SLOW(>=2s): Selects a row with the keyboard in a real live document, then presses the zoom keys and a crumb.
test("on a selected row . zooms into it, a crumb pressed from the keyboard and , zoom out, each within 200 ms, and the row keeps the focus", async ({
  page,
}) => {
  await atMost800(page);
  const { ids, name, path } = await harbour(page);
  await openAddress(page, path);
  await expect(connectedDot(page)).toHaveText("connected");
  await selectRow(page, "Middle ring");
  await timedAct(
    page,
    {
      hidden: ["Outer ring", "Second middle"],
      shown: ["Middle ring", "Inner buoy words"],
      zoomedTo: ids.middleItem,
    },
    () => page.keyboard.press(".")
  );
  await expect(page).toHaveURL(`${path}#b-${ids.middleItem}`);
  await expect(crumbs(page)).toHaveText([name, "Harbour plan", "Moorings", "Outer ring"]);
  await crumbs(page).last().focus();
  await timedAct(
    page,
    {
      hidden: ["Far ring", "Moorings keep the boats"],
      nearest: "Moorings",
      shown: ["Outer ring", "Middle ring", "Second middle"],
      zoomedTo: ids.outerItem,
    },
    () => page.keyboard.press("Enter")
  );
  await expect(page).toHaveURL(`${path}#b-${ids.outerItem}`);
  await expect(documentEditor(page)).toBeFocused();
  const selected = documentEditor(page).locator("[data-outline-selected]");
  await expect(selected).toHaveCount(1);
  await expect(selected).toContainText("Outer ring");
  await timedAct(
    page,
    { hidden: ["Skiff"], nearest: "Harbour plan", shown: MOORINGS, zoomedTo: ids.moorings },
    () => page.keyboard.press(",")
  );
  await timedAct(
    page,
    {
      hidden: ["Far words stay outside"],
      shown: ["Opening words about tides"],
      zoomedTo: ids.harbour,
    },
    () => page.keyboard.press(",")
  );
  await timedAct(page, { hidden: [], shown: ["Far words stay outside"], zoomedTo: null }, () =>
    page.keyboard.press(",")
  );
  await expect(page).toHaveURL(path);
});

// SLOW(>=2s): Folds a row with the keyboard, zooms into it and out again.
test("a zoom into a folded row shows its children, and the row is folded again after the zoom out", async ({
  page,
}) => {
  await atMost800(page);
  const { ids, path } = await harbour(page);
  await openAddress(page, path);
  await expect(connectedDot(page)).toHaveText("connected");
  await selectRow(page, "Middle ring");
  await page.keyboard.press("ArrowLeft");
  await expectShown(page, ["Middle ring", "Second middle"], ["Inner buoy words"]);
  await timedAct(
    page,
    {
      hidden: ["Outer ring"],
      shown: ["Middle ring", "Inner buoy words"],
      zoomedTo: ids.middleItem,
    },
    () => page.keyboard.press(".")
  );
  await timedAct(
    page,
    {
      hidden: ["Inner buoy words", "Far ring"],
      shown: ["Outer ring", "Middle ring", "Second middle"],
      zoomedTo: ids.outerItem,
    },
    () => page.keyboard.press(",")
  );
  await page.reload();
  await expect(connectedDot(page)).toHaveText("connected");
  await expectShown(page, ["Middle ring"], ["Inner buoy words", "Far ring"]);
});

const DEEP = [
  "# Top words",
  Array.from({ length: 20 }, (_, level) => `${"  ".repeat(level)}- Level ${level + 1} words`).join(
    "\n"
  ),
].join("\n\n");

// SLOW(>=2s): Opens a real live document zoomed twenty rows deep, then walks up its path one crumb at a time.
test("the zoom path at 390 px stays one line, folds its middle when it must, and its nearest crumb reaches each level within 200 ms @phone", async ({
  page,
}) => {
  if ((page.viewportSize()?.width ?? 0) > 390)
    await page.setViewportSize({ height: 844, width: 390 });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: DEEP, title: "Deep list" });
  const path = `/issues/${issue.key}/spec`;
  await page.goto(path);
  await expect(documentEditor(page)).toContainText("Level 20 words");
  const idOf = async (row: Locator, words: string) => {
    const id = await row.getAttribute("data-block-id");
    if (id === null) throw new Error(`The row ${words} has no ID`);
    return id;
  };
  const deepest = await idOf(
    documentEditor(page).locator("li p", { hasText: /^Level 20 words$/ }),
    "Level 20 words"
  );
  const names = [
    "Top words",
    ...Array.from({ length: 19 }, (_, level) => `Level ${level + 1} words`),
  ];
  const rowIds = [
    await idOf(documentEditor(page).getByRole("heading", { name: "Top words" }), "Top words"),
  ];
  for (const words of names.slice(1)) {
    const row = documentEditor(page)
      .locator("li > p", { hasText: new RegExp(`^${words}$`) })
      .locator("xpath=..");
    rowIds.push(await idOf(row, words));
  }
  const hrefOf = (level: number) => `${path}#b-${rowIds[level]}`;
  const sightOf = (level: number): Sight => ({
    hidden: [],
    nearest: level === 0 ? undefined : names[level - 1],
    shown: [names[level]],
    zoomedTo: rowIds[level],
  });
  const address = `${path}#b-${deepest}`;
  const expectPathFits = async (nearest: number) => {
    await expectOneLine(page);
    const line = await page.locator("[data-outline-crumbs]").boundingBox();
    if (line === null) throw new Error("The path has no box");
    const shown = await crumbs(page).evaluateAll((links) =>
      links.map((link) => {
        const box = link.getBoundingClientRect();
        return {
          href: link.getAttribute("href"),
          left: box.left,
          right: box.right,
          title: link.getAttribute("title"),
          words: link.textContent,
        };
      })
    );
    for (const crumb of shown) {
      expect(crumb.left, `${crumb.words} starts inside the line`).toBeGreaterThanOrEqual(
        line.x - 1
      );
      expect(crumb.right, `${crumb.words} ends inside the line`).toBeLessThanOrEqual(
        line.x + line.width + 1
      );
    }
    expect(shown[0]?.href, "the first crumb is the document's").toBe(path);
    expect(shown.at(-1)?.title, "the nearest crumb names its row in full").toBe(names[nearest]);
    expect(shown.at(-1)?.href).toBe(hrefOf(nearest));
    const folded = await page
      .locator("[data-outline-crumbs] a[hidden]")
      .evaluateAll((links) =>
        links
          .filter((link) => link.textContent !== "…")
          .map((link) => ({ href: link.getAttribute("href"), title: link.getAttribute("title") }))
      );
    const more = shown.find((crumb) => crumb.words === "…");
    expect(
      folded.map(({ title }) => title),
      "the crumbs nearest the document fold first"
    ).toEqual(names.slice(0, folded.length));
    expect(
      shown.slice(1).flatMap(({ title, words }) => (words === "…" ? [] : [title])),
      "the crumbs after the fold are the rest of the path in order"
    ).toEqual(names.slice(folded.length, nearest + 1));
    if (folded.length === 0) expect(more).toBeUndefined();
    else {
      expect(more?.title).toBe(folded.map(({ title }) => title).join(" › "));
      expect(more?.href).toBe(folded.at(-1)?.href);
    }
    return folded;
  };
  await openAddress(page, address);
  const folded = await expectPathFits(19);
  expect(folded.length, "twenty crumbs fold at 390 px").toBeGreaterThan(0);
  const deepestFolded = names.indexOf(folded.at(-1)?.title ?? "");
  if (deepestFolded < 0) throw new Error("The fold's deepest crumb names no row");
  await timedAct(page, sightOf(deepestFolded), () => press(crumbs(page).filter({ hasText: "…" })));
  await expect(page).toHaveURL(hrefOf(deepestFolded));
  await page.goBack();
  await expect(page).toHaveURL(address);
  for (let level = 19; level >= 0; level--) {
    await expectPathFits(level);
    await timedAct(page, sightOf(level), () => press(crumbs(page).last()));
    await expect(page).toHaveURL(hrefOf(level));
  }
  await expect(crumbs(page)).toHaveCount(1);
  await timedAct(page, { hidden: [], shown: ["Top words", "Level 1 words"], zoomedTo: null }, () =>
    press(crumbs(page).first())
  );
  await expect(page).toHaveURL(path);
});
