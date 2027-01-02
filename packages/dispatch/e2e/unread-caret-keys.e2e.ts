/** @stack real document editing over `/ws/doc`, with and without a second reader */

import { placeCaret } from "./editor";
import { devices, expect, type Page, test } from "./test";
import {
  endSelectionHold,
  expectStored,
  freshDocument,
  holdSelectionReads,
  INPUTS_WITHOUT_A_KEY,
  keepDocumentView,
  labelAt,
  openAs,
  paragraph,
  putInAfterAnUnreadClick,
  readCarets,
} from "./unread-caret";

const cases = [
  {
    name: "A",
    title:
      "End, ArrowLeft and Backspace from a paragraph's start delete the character before the caret",
    start: "before",
    quote: "abcdef",
    moves: ["End", "ArrowLeft"],
    moved: 5,
    key: "Backspace",
    stored: ["abcdef", "abcdf", "abcdef"],
  },
  {
    name: "B",
    title: "End, ArrowLeft and Enter from a paragraph's start split the paragraph at the caret",
    start: "before",
    quote: "abcdef",
    moves: ["End", "ArrowLeft"],
    moved: 5,
    key: "Enter",
    stored: ["abcdef", "abcde", "f", "abcdef"],
  },
  {
    name: "C",
    title: "ArrowLeft and Backspace in a paragraph's middle delete the character before the caret",
    start: "after",
    quote: "abcd",
    moves: ["ArrowLeft"],
    moved: 3,
    key: "Backspace",
    stored: ["abcdef", "abdef", "abcdef"],
  },
] as const;

const caseB = cases[1] satisfies { readonly name: "B" };

interface Platform {
  userAgent: string;
  vendor: string;
}

const phones = [
  {
    name: "Pixel 7",
    device: { descriptor: devices["Pixel 7"] },
    expectPlatform: ({ userAgent }: Platform) => {
      expect(userAgent, "the user agent of an Android").toMatch(/Android \d/);
      expect(userAgent, "the user agent of a Chrome").toMatch(/Chrome\/(\d+)/);
    },
  },
  {
    name: "iPhone 14",
    device: { descriptor: devices["iPhone 14"], vendor: "Apple Computer, Inc." },
    expectPlatform: ({ userAgent, vendor }: Platform) => {
      expect(vendor, "the vendor of a Safari").toMatch(/Apple Computer/);
      expect(userAgent, "the user agent of a mobile device").toMatch(/Mobile\/\w+/);
    },
  },
] as const;

async function pressAfterUnreadMoves(page: Page, run: (typeof cases)[number]): Promise<void> {
  await placeCaret(page, run.start, run.quote, paragraph(page, 2));
  await keepDocumentView(page);
  await holdSelectionReads(page);
  for (const move of run.moves) await page.keyboard.press(move);
  const carets = await readCarets(paragraph(page, 2));
  test.info().annotations.push({
    description: `case ${run.name}: ${JSON.stringify(carets)}`,
    type: "carets before the last key",
  });
  expect(carets.browser, "the browser's caret in paragraph 2").toBe(run.moved);
  expect(carets.proseMirror, "ProseMirror's selection is not the browser's").not.toBe(run.moved);
  await page.keyboard.press(run.key);
  await endSelectionHold(page);
}

for (const run of cases) {
  // SLOW(>=2s): a document opened in a signed-in editor, and the stored text read back once the
  test(`${run.title}, before the editor read the moves (case ${run.name})`, async ({ browser }) => {
    const { artifactId, key } = await freshDocument();
    const alice = await openAs(browser, "alice", key);
    try {
      await pressAfterUnreadMoves(alice.page, run);
      await expectStored(alice.page, artifactId, run.stored);
    } finally {
      await alice.context.close();
    }
  });

  // SLOW(>=2s): two signed-in readers are two browser contexts with an editor each, and the row
  test(`${run.title}, before the editor read the moves, with a second reader's caret in the paragraph (case ${run.name})`, async ({
    browser,
  }) => {
    const { artifactId, key } = await freshDocument();
    const [alice, bob] = await Promise.all([
      openAs(browser, "alice", key),
      openAs(browser, "bob", key),
    ]);
    try {
      await placeCaret(bob.page, "after", "abc", paragraph(bob.page, 2));
      await expect.poll(() => labelAt(alice.page, 2, "bob")).toBe(3);
      await pressAfterUnreadMoves(alice.page, run);
      await expectStored(alice.page, artifactId, run.stored);
      await alice.page.keyboard.press("End");
      await expect.poll(() => labelAt(alice.page, 2, "bob")).not.toBeNull();
    } finally {
      await bob.context.close();
      await alice.context.close();
    }
  });
}

for (const [how, put] of Object.entries(INPUTS_WITHOUT_A_KEY)) {
  // SLOW(>=2s): a document opened in a signed-in editor, and the stored text read back.
  test(`text that ${how} right after a click stands at the click, and the whole document that was selected before it stays`, async ({
    browser,
  }) => {
    const { artifactId, key } = await freshDocument();
    const alice = await openAs(browser, "alice", key);
    try {
      await placeCaret(alice.page, "after", "abcdef", paragraph(alice.page, 1));
      await alice.page.keyboard.press("ControlOrMeta+a");
      await putInAfterAnUnreadClick(alice.page, paragraph(alice.page, 2), () =>
        put(alice.page, "かな")
      );
      await expectStored(alice.page, artifactId, ["abcdef", "abcdefかな", "abcdef"]);
    } finally {
      await alice.context.close();
    }
  });
}

// SLOW(>=2s): a document opened in a signed-in editor, and the stored text read back.
test("Enter from an input method right after a click splits the clicked paragraph, and the paragraphs that were selected before it stay", async ({
  browser,
}) => {
  const { artifactId, key } = await freshDocument();
  const alice = await openAs(browser, "alice", key);
  try {
    await placeCaret(alice.page, "after", "abcdef", paragraph(alice.page, 3));
    await alice.page.keyboard.press("Shift+ArrowUp");
    await putInAfterAnUnreadClick(alice.page, paragraph(alice.page, 1), async () => {
      const cdp = await alice.page.context().newCDPSession(alice.page);
      await cdp.send("Input.dispatchKeyEvent", {
        commands: ["insertNewline"],
        key: "Enter",
        type: "rawKeyDown",
        windowsVirtualKeyCode: 229,
      });
      await cdp.detach();
    });
    await expectStored(alice.page, artifactId, ["abcdef", "", "abcdef", "abcdef"]);
  } finally {
    await alice.context.close();
  }
});

for (const phone of phones) {
  // SLOW(>=2s): a document opened in a signed-in editor, and the stored text read back once the
  test(`${caseB.title}, before the editor read the moves, in a page Playwright makes for the ${phone.name} (case F)`, async ({
    browser,
  }) => {
    const { artifactId, key } = await freshDocument();
    const alice = await openAs(browser, "alice", key, phone.device);
    try {
      phone.expectPlatform(
        await alice.page.evaluate(() => ({
          userAgent: navigator.userAgent,
          vendor: navigator.vendor,
        }))
      );
      await pressAfterUnreadMoves(alice.page, caseB);
      await expectStored(alice.page, artifactId, caseB.stored);
    } finally {
      await alice.context.close();
    }
  });
}
