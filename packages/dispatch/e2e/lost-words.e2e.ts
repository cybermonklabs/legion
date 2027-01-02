/** @stack real an agent deletes a paragraph that holds a page's unsent words, through the document
 *  socket, IndexedDB and localStorage */
import { baseUrl, userHeaders } from "./api";
import {
  blockId,
  connectedDot,
  documentEditor,
  installEditorHandles,
  mountedEditorHandle,
  pickVersion,
  placeCaret,
} from "./editor";
import { pendingEditRows } from "./kept-edits";
import {
  FIRST,
  losesWords,
  lostWords,
  NEXT,
  openDocument,
  PARAGRAPH,
  PROBE,
  removedLine,
  removedPieces,
  wordsTypedBesideADeletion,
  wordsTypedWhileOffline,
} from "./lost-words-checks";
import { paragraphTexts } from "./process-hooks";
import { expect, type Locator, type Page, test } from "./test";
import { withAlice } from "./users";

// SLOW(>=2s): two agent edits that the page hears over its socket, and typing that the server stores first.
test("words typed as an agent deletes their paragraph are shown, and words that the agent had read are not", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    await wordsTypedBesideADeletion(page, await openDocument(page, "Words beside a deletion"));
  });
});

// SLOW(>=2s): three document loads with a Yjs sync each, and a severed socket.
test("words typed offline in a paragraph that an agent deletes are shown after a reload, until the person puts them back", async ({
  browser,
}) => {
  await withAlice(browser, async (page) => {
    await wordsTypedWhileOffline(page, await openDocument(page, "Words typed offline"));
  });
});

// SLOW(>=2s): two agent edits that the page hears over its socket, and typing that the server stores first.
test("on a phone the removed words take one line, their actions the next, and a finger finds Dismiss @phone @phone-only", async ({
  page,
}) => {
  await wordsTypedBesideADeletion(page, await openDocument(page, "Words on a phone"), {
    shown: /^Your words were removed: “Carry a .+…”$/u,
    typed: "Carry a second rope because the rail of the red bridge is loose on the left side.",
  });
  const notice = lostWords(page);
  const line = await removedLine(page).boundingBox();
  const dismiss = notice.getByRole("button", { name: "Dismiss" });
  const close = await dismiss.boundingBox();
  const box = await notice.boundingBox();
  if (line === null || close === null || box === null) throw new Error("the notice has no box");
  expect(line.x + line.width).toBeLessThanOrEqual(box.x + box.width);
  expect(close.y).toBeGreaterThanOrEqual(line.y + line.height);
  expect(box.height, "two lines of 44 pixels and the padding").toBeLessThanOrEqual(100);

  const centre = { x: close.x + close.width / 2, y: close.y + close.height / 2 };
  for (const [x, y] of [
    [-21, 0],
    [21, 0],
    [0, -21],
    [0, 21],
  ] as const) {
    const touched = await page.evaluate(
      (at) => document.elementFromPoint(at.x, at.y)?.closest("button")?.getAttribute("aria-label"),
      { x: centre.x + x, y: centre.y + y }
    );
    expect(touched, `${x}, ${y} from the middle`).toBe("Dismiss");
  }
  await page.touchscreen.tap(centre.x, centre.y + 21);
  await expect(notice).toHaveCount(0);
});

async function pausedEdit(artifactId: string, method: "DELETE" | "GET" | "PUT"): Promise<unknown> {
  const path = `/api/v1/artifacts/${artifactId}/_test/live-write-pauses/after-commit`;
  const answer = await fetch(new URL(method === "GET" ? `${path}?wait=15s` : path, baseUrl), {
    headers: await userHeaders("alice"),
    method,
  });
  expect(answer.ok, `${method} ${path} answered ${answer.status}`).toBe(true);
  return answer.status === 204 ? undefined : answer.json();
}

async function textsOfTheRoom(artifactId: string): Promise<string[]> {
  const answer = await fetch(new URL(`/api/v1/artifacts/${artifactId}/_test/yjs-state`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  const { live } = (await answer.json()) as { live: string | null };
  return live === null ? [] : paragraphTexts(Uint8Array.from(Buffer.from(live, "base64")));
}

// SLOW(>=2s): an agent edit that stands between its commit and its publish while the page types.
test("words that reach the server between an edit's commit and its publish are shown", async ({
  page,
}) => {
  const document = await openDocument(page, "Words before a publish");
  await pausedEdit(document.artifactId, "PUT");
  const edit = document.agentDeletes(document.paragraph);
  try {
    expect(await pausedEdit(document.artifactId, "GET")).toMatchObject({ parked: true });
    await placeCaret(page, "after", PARAGRAPH);
    await page.keyboard.type(" Carry a rope.");
    await expect
      .poll(() => textsOfTheRoom(document.artifactId), PROBE)
      .toContain(`${PARAGRAPH} Carry a rope.`);
  } finally {
    await pausedEdit(document.artifactId, "DELETE");
  }
  await edit;

  await expect(documentEditor(page)).not.toContainText(PARAGRAPH);
  await expect(removedLine(page)).toHaveText("Your words were removed: “Carry a rope.”");
});

async function boxOf(shown: Locator) {
  const box = await shown.boundingBox();
  if (box === null) throw new Error("the element has no box");
  return { bottom: box.y + box.height, left: box.x, right: box.x + box.width, top: box.y };
}

async function expectClearOfTheButtons(page: Page, text: Locator): Promise<void> {
  const notice = lostWords(page);
  const shown = await boxOf(text);
  expect(shown.right).toBeLessThanOrEqual((await boxOf(notice)).right);
  for (const name of ["Copy", "Put back", "Dismiss"]) {
    const button = await boxOf(notice.getByRole("button", { exact: true, name }));
    const apart =
      shown.right <= button.left ||
      button.right <= shown.left ||
      shown.bottom <= button.top ||
      button.bottom <= shown.top;
    expect(apart, `${JSON.stringify(shown)} beside ${name} at ${JSON.stringify(button)}`).toBe(
      true
    );
  }
}

// SLOW(>=2s): an agent edit that the page hears over its socket, and typing of a long address.
test("an address wider than the line is cut inside it, and wraps once it is opened @phone @webkit", async ({
  page,
}) => {
  const address = `https://example.com/${"path-".repeat(50)}end`;
  await losesWords(page, await openDocument(page, "A removed address"), [[address, PARAGRAPH]]);

  await expect(removedLine(page)).toHaveText(/^Your words were removed: “https:[a-z./-]*…”$/u);
  await expectClearOfTheButtons(page, removedLine(page));

  await removedLine(page).click();
  const whole = lostWords(page).getByText(address, { exact: true });
  await expect(whole).toBeVisible();
  await expectClearOfTheButtons(page, whole);
  expect(await whole.evaluate((text) => text.scrollWidth - text.clientWidth)).toBeLessThanOrEqual(
    0
  );
});

// SLOW(>=2s): an agent edit that the page hears over its socket, and forty key presses in a long document.
test("the notice never covers the line in which the person moves and types @phone @webkit", async ({
  page,
}) => {
  await installEditorHandles(page);
  const lines = Array.from({ length: 60 }, (_, index) => `Line ${index} of the document.`);
  const document = await openDocument(
    page,
    "A notice over a long document",
    `${[...lines, PARAGRAPH, NEXT].join("\n\n")}\n`
  );
  await losesWords(page, document, [["Carry a rope.", PARAGRAPH]]);
  const handle = await mountedEditorHandle(page);
  const notice = await lostWords(page).elementHandle();
  const belowTheNotice = () =>
    handle.evaluate(async ({ view }, line) => {
      for (let frame = 0; frame < 2; frame += 1) {
        await new Promise((resolve) => requestAnimationFrame(resolve));
      }
      const caret = view.coordsAtPos(view.state.selection.head);
      return Math.round(caret.top - (line?.getBoundingClientRect().bottom ?? 0));
    }, notice);

  await placeCaret(page, "after", "Line 45 of the document.");
  await page.keyboard.press("ArrowUp");
  const start = await page.evaluate(() => scrollY);
  const gaps: number[] = [];
  for (let press = 0; press < 40; press += 1) {
    await page.keyboard.press("ArrowUp");
    gaps.push(await belowTheNotice());
  }
  expect(await page.evaluate(() => scrollY), "the presses scroll the page").toBeLessThan(start);
  expect(Math.min(...gaps), `the caret under the notice: ${gaps}`).toBeGreaterThanOrEqual(0);

  const room = await belowTheNotice();
  await page.evaluate((by) => scrollBy(0, by), room + 20);
  expect(await belowTheNotice(), "the line is scrolled under the notice").toBeLessThan(0);
  await page.keyboard.type("x");
  await expect.poll(belowTheNotice, PROBE).toBeGreaterThanOrEqual(0);
});

// SLOW(>=2s): two document loads with a Yjs sync each, a severed socket and four agent-deleted blocks.
test("words typed offline in four neighbouring blocks, the last first, come back in the document's order", async ({
  page,
}) => {
  const list = "- Bread.\n- Salt.";
  const blocks = ["Bring water.", "Bring a lamp.", list, "Bring a map."];
  const document = await openDocument(
    page,
    "Four blocks",
    `${[FIRST, ...blocks, PARAGRAPH, NEXT].join("\n\n")}\n`
  );
  const ids = await Promise.all(blocks.map((block) => blockId(document.artifactId, block)));
  document.transport.hold();
  await document.transport.sever();
  const typed = [
    ["five", "Bring a map."],
    ["four", "Salt."],
    ["three", "Bread."],
    ["two", "Bring a lamp."],
    ["one", "Bring water."],
  ] as const;
  for (const [word, behind] of typed) {
    await placeCaret(page, "after", behind);
    await page.keyboard.type(` ${word}`);
  }
  const letters = typed.reduce((sum, [word]) => sum + word.length + 1, 0);
  await expect
    .poll(async () => (await pendingEditRows(page, document.artifactId)).length, PROBE)
    .toBeGreaterThanOrEqual(letters);
  await document.agentDeletes(ids);
  await page.reload();
  await document.transport.release();

  const notice = lostWords(page);
  await notice.getByRole("button", { name: "4 pieces of your text were removed" }).click();
  await expect(removedPieces(page).locator("p:first-child")).toHaveText([
    "one",
    "two",
    "three\nfour",
    "five",
  ]);
  await expect(connectedDot(page)).toHaveText("connected");

  const putBack = notice.getByRole("button", { name: "Put back" });
  await putBack.nth(2).click();
  for (const left of [3, 2]) {
    await expect(removedPieces(page)).toHaveCount(left);
    await putBack.first().click();
  }
  await putBack.click();
  await expect(notice).toHaveCount(0);
  await expect
    .poll(() => document.markdown(), PROBE)
    .toBe(`${[FIRST, "one", "two", "three", "four", "five", PARAGRAPH, NEXT].join("\n\n")}\n`);
});

// SLOW(>=2s): an agent edit that the page hears over its socket, and typing in three paragraphs.
test("a double click or a double tap answers one of three pieces @phone @webkit", async ({
  isMobile,
  page,
}) => {
  const three = ["Bring water.", "Bring a lamp.", "Bring a map."];
  const document = await openDocument(
    page,
    "A double click",
    `${[FIRST, ...three, PARAGRAPH, NEXT].join("\n\n")}\n`
  );
  await losesWords(page, document, [
    ["one", "Bring water."],
    ["two", "Bring a lamp."],
    ["three", "Bring a map."],
  ]);
  const notice = lostWords(page);
  await notice.getByRole("button", { name: "3 pieces of your text were removed" }).click();
  await expect(removedPieces(page)).toHaveCount(3);

  const dismiss = await boxOf(notice.getByRole("button", { name: "Dismiss" }).first());
  const [x, y] = [(dismiss.left + dismiss.right) / 2, (dismiss.top + dismiss.bottom) / 2];
  if (isMobile) {
    await page.touchscreen.tap(x, y);
    await page.touchscreen.tap(x, y);
  } else {
    await page.mouse.dblclick(x, y);
  }

  await expect(removedPieces(page).locator("p:first-child")).toHaveText(["two", "three"]);
});

// SLOW(>=2s): an agent edit that the page hears over its socket, in a long document.
test("Put back shows the words where they went, with the caret behind them @phone @webkit", async ({
  page,
}) => {
  const lines = Array.from({ length: 60 }, (_, index) => `Line ${index} of the document.`);
  const document = await openDocument(
    page,
    "Put back far away",
    `${[...lines, PARAGRAPH, NEXT].join("\n\n")}\n`
  );
  await losesWords(page, document, [["Carry a rope.", PARAGRAPH]]);
  await placeCaret(page, "after", "Line 0 of the document.");
  await page.evaluate(() => scrollTo(0, 0));
  const words = documentEditor(page).getByText("Carry a rope.");

  await lostWords(page).getByRole("button", { name: "Put back" }).click();

  await expect(lostWords(page)).toHaveCount(0);
  await expect(words).toBeInViewport({ ratio: 1 });
  await page.keyboard.type(" Now.");
  await expect(words).toHaveText("Carry a rope. Now.");
});

// SLOW(>=2s): an agent edit that the page hears over its socket, and a load of an older version.
test("an older version on the screen offers no Put back, and the current one offers it again", async ({
  page,
}) => {
  await losesWords(page, await openDocument(page, "An older version"), [
    ["Carry a rope.", PARAGRAPH],
  ]);
  const notice = lostWords(page);
  const putBack = notice.getByRole("button", { name: "Put back" });
  await expect(putBack).toBeVisible();

  await pickVersion(page, 1);

  await expect(putBack).toHaveCount(0);
  await expect(notice.getByRole("button", { name: "Copy" })).toBeVisible();
  await expect(notice.getByRole("button", { name: "Dismiss" })).toBeVisible();

  await pickVersion(page, null);
  await expect(putBack).toBeVisible();
});
