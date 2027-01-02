/** @stack real two editors crossing in one `/ws/doc` room */
import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { createIssue, createProject, getArtifactText, getIssue } from "./api";
import {
  connectedDot,
  documentEditor,
  documentTransport,
  indexedBlockAsk,
  placeCaret,
  selectTextIn,
} from "./editor";
import { settledState } from "./settled";
import { type Browser, type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { INPUTS_WITHOUT_A_KEY, putInAfterAnUnreadClick } from "./unread-caret";
import { asUser } from "./users";

const SPEC = 'Intro.\n\n:::ask{#a1 urgency="med" multiple="false"}\nWhich one?\n:::\n\nAfter.\n';

function askBlock(page: Page): Locator {
  return documentEditor(page).locator('[data-dispatch-ask-block="a1"]');
}

function askContent(page: Page): Locator {
  return askBlock(page).locator(":scope > [data-proof-block-content]");
}

function questionParagraph(page: Page): Locator {
  return askContent(page).locator(":scope > p").first();
}

function optionList(page: Page, index: number): Locator {
  return askContent(page).locator(":scope > ul").nth(index);
}

async function seedDecision() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: SPEC, title: "Crossed options" });
  await indexedBlockAsk(issue.key, "a1");
  return issue;
}

async function crossOptionLists(
  issueKey: string,
  context: BrowserContext,
  options: readonly string[],
  errors: string[]
): Promise<Page[]> {
  const opened = [];
  for (const option of options) {
    const page = await context.newPage();
    page.on("pageerror", (error) => errors.push(error.message));
    await page.clock.install();
    const transport = await documentTransport(page);
    await page.goto(`/issues/${issueKey}`);
    opened.push({ option, page, transport });
  }
  for (const { page } of opened) {
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(askBlock(page)).toContainText("Which one?");
  }
  for (const { transport } of opened) {
    transport.hold();
    await transport.sever();
  }
  await Promise.all(
    opened.map(async ({ option, page }) => {
      await placeCaret(page, "after", "Which one?");
      await page.keyboard.press("Enter");
      await page.keyboard.insertText(option);
      await page.keyboard.press("Home");
      await page.keyboard.type("- ");
      await expect(askBlock(page).getByRole("listitem")).toHaveText(option);
    })
  );
  await Promise.all(opened.map(({ transport }) => transport.release()));
  await Promise.all(opened.map(({ page }) => page.clock.runFor(RECONNECT_SPREAD_MS)));
  return opened.map(({ page }) => page);
}

async function expectWordsKept(
  pages: readonly Page[],
  artifactId: string,
  words: readonly string[]
): Promise<void> {
  for (const page of pages) {
    for (const word of words) {
      await expect(askBlock(page)).toContainText(word);
    }
  }
  await expect
    .poll(async () => {
      const { markdown } = await getArtifactText(artifactId);
      return words.filter((word) => !markdown.includes(word));
    })
    .toEqual([]);
}

// SLOW(>=2s): the crossing itself - two editor mounts, a severed transport each and the
test("two editors that each add an option list to an ask while their edits cross keep the question and both options", async ({
  browser,
}) => {
  const issue = await seedDecision();
  const alice = await asUser(browser, "alice");
  const errors: string[] = [];
  try {
    const pages = await crossOptionLists(issue.key, alice, ["Option A", "Option B"], errors);
    await expectWordsKept(pages, issue.primary_artifact_id, ["Which one?", "Option A", "Option B"]);

    for (const page of pages) {
      await expect(askBlock(page)).toHaveAttribute("data-dispatch-ask-malformed", "true");
    }
    expect(((await getIssue(issue.key)).open_asks ?? []).map((ask) => ask.block_id)).toContain(
      "a1"
    );

    const [alicePage] = pages;
    const second = await settledState("the second option list", [
      ["Option B", optionList(alicePage, 1).filter({ hasText: "Option B" })],
      ["Option A", optionList(alicePage, 1).filter({ hasText: "Option A" })],
    ]);
    await placeCaret(alicePage, "before", second, askContent(alicePage));
    await alicePage.keyboard.press("Backspace");
    for (const page of pages) {
      await expect(askBlock(page)).not.toHaveAttribute("data-dispatch-ask-malformed");
    }
    await expect
      .poll(async () =>
        ((await getIssue(issue.key)).open_asks ?? [])
          .find((ask) => ask.block_id === "a1")
          ?.options?.map(({ label }) => label)
          .sort()
      )
      .toEqual(["Option A", "Option B"]);
    expect(errors).toEqual([]);
  } finally {
    await alice.close();
  }
});

async function withTwoLists(
  browser: Browser,
  act: (input: {
    alicePage: Page;
    artifactId: string;
    first: string;
    pages: Page[];
    second: string;
  }) => Promise<readonly string[]>
): Promise<void> {
  const issue = await seedDecision();
  const alice = await asUser(browser, "alice");
  const errors: string[] = [];
  try {
    const pages = await crossOptionLists(issue.key, alice, ["Option A", "Option B"], errors);
    for (const page of pages) {
      await expect(askBlock(page)).toHaveAttribute("data-dispatch-ask-malformed", "true");
    }
    const [alicePage] = pages;
    await expect(askContent(alicePage).locator(":scope > ul")).toHaveCount(2);
    const first = await settledState("the first option list", [
      ["Option A", optionList(alicePage, 0).filter({ hasText: "Option A" })],
      ["Option B", optionList(alicePage, 0).filter({ hasText: "Option B" })],
    ]);
    const second = first === "Option A" ? "Option B" : "Option A";
    await expect(optionList(alicePage, 1)).toContainText(second);

    const words = await act({
      alicePage,
      artifactId: issue.primary_artifact_id,
      first,
      pages,
      second,
    });
    expect(errors).toEqual([]);
    await expectWordsKept(pages, issue.primary_artifact_id, words);
    for (const page of pages) {
      await expect(askBlock(page)).toBeVisible();
    }
    expect(((await getIssue(issue.key)).open_asks ?? []).map((ask) => ask.block_id)).toContain(
      "a1"
    );
    expect(errors).toEqual([]);
  } finally {
    await alice.close();
  }
}

async function addOptionToFirstList(page: Page, first: string): Promise<void> {
  await placeCaret(page, "after", first, optionList(page, 0));
  await page.keyboard.press("Enter");
  await page.keyboard.insertText("Option C");
  await expect(optionList(page, 0).getByRole("listitem")).toContainText([first, "Option C"]);
}

// SLOW(>=2s): the two-list fixture below - two editor mounts, a severed transport each and the
test("Enter in the question of an ask holding two lists keeps every word", async ({ browser }) => {
  await withTwoLists(browser, async ({ alicePage, artifactId, pages }) => {
    await placeCaret(alicePage, "after", "Which one?", questionParagraph(alicePage));
    await alicePage.keyboard.press("Enter");
    await alicePage.keyboard.type("More");
    for (const page of pages) {
      await expect(questionParagraph(page)).toContainText("More");
      await expect(optionList(page, 0)).not.toContainText("More");
      await expect(optionList(page, 1)).not.toContainText("More");
    }
    await expect
      .poll(async () =>
        (await getArtifactText(artifactId)).markdown
          .split("\n")
          .filter((line) => line.includes("More"))
      )
      .toEqual(["Which one?More"]);
    return ["Which one?", "More", "Option A", "Option B"];
  });
});

// SLOW(>=2s): the two-list fixture below - two editor mounts, a severed transport each and the
test("Enter twice at the end of the second list of an ask holding two lists keeps every word", async ({
  browser,
}) => {
  await withTwoLists(browser, async ({ alicePage, second }) => {
    await placeCaret(alicePage, "after", second, optionList(alicePage, 1));
    await alicePage.keyboard.press("Enter");
    await alicePage.keyboard.press("Enter");
    return ["Which one?", "Option A", "Option B"];
  });
});

// SLOW(>=2s): the two-list fixture below - two editor mounts, a severed transport each and the
test("Backspace at the start of the first list of an ask holding two lists keeps every word", async ({
  browser,
}) => {
  await withTwoLists(browser, async ({ alicePage, first }) => {
    await addOptionToFirstList(alicePage, first);
    await placeCaret(alicePage, "before", first, optionList(alicePage, 0));
    await alicePage.keyboard.press("Backspace");
    return ["Which one?", "Option A", "Option B", "Option C"];
  });
});

async function selectQuestionIntoFirstList(
  page: Page,
  first: string,
  second: string
): Promise<string[]> {
  await addOptionToFirstList(page, first);
  await selectTextIn(page, askContent(page), "one?Opt");
  return ["Which ", first.slice("Opt".length), "Option C", second];
}

// SLOW(>=2s): the two-list fixture below - two editor mounts, a severed transport each and the
test("Backspace over a selection from the question into the first list of an ask holding two lists keeps the words outside it", async ({
  browser,
}) => {
  await withTwoLists(browser, async ({ alicePage, first, second }) => {
    const words = await selectQuestionIntoFirstList(alicePage, first, second);
    await alicePage.keyboard.press("Backspace");
    return words;
  });
});

// SLOW(>=2s): the two-list fixture below - two editor mounts, a severed transport each and the
test("typing over a selection from the question into the first list of an ask holding two lists keeps the words outside it", async ({
  browser,
}) => {
  await withTwoLists(browser, async ({ alicePage, first, second }) => {
    const words = await selectQuestionIntoFirstList(alicePage, first, second);
    await alicePage.keyboard.type("x");
    return words;
  });
});

// SLOW(>=2s): the two-list fixture below - two editor mounts, a severed transport each and the
test("cutting a selection from the question into the first list of an ask holding two lists keeps the words outside it", async ({
  browser,
}) => {
  await withTwoLists(browser, async ({ alicePage, first, second }) => {
    const words = await selectQuestionIntoFirstList(alicePage, first, second);
    await alicePage.keyboard.press("ControlOrMeta+X");
    return words;
  });
});

// SLOW(>=2s): the two-list fixture below - two editor mounts, a severed transport each and the
test("text input without a keypress over a selection from the question into the first list of an ask holding two lists keeps the words outside it", async ({
  browser,
}) => {
  await withTwoLists(browser, async ({ alicePage, first, second }) => {
    const words = await selectQuestionIntoFirstList(alicePage, first, second);
    await alicePage.keyboard.insertText("x");
    return words;
  });
});

// SLOW(>=2s): the two-list fixture below - two editor mounts, a severed transport each and the
test("an input method composing over a selection from the question into the first list of an ask holding two lists keeps the words outside it", async ({
  browser,
}) => {
  await withTwoLists(browser, async ({ alicePage, first, second }) => {
    const words = await selectQuestionIntoFirstList(alicePage, first, second);
    const cdp = await alicePage.context().newCDPSession(alicePage);
    await cdp.send("Input.imeSetComposition", { selectionEnd: 1, selectionStart: 1, text: "x" });
    await cdp.send("Input.insertText", { text: "x" });
    return words;
  });
});

for (const [how, put] of Object.entries(INPUTS_WITHOUT_A_KEY)) {
  // SLOW(>=2s): two editor mounts with a severed transport each, and the stored text read back.
  test(`text that ${how} right after a click stands at the click, not at a selection from an ask holding two lists into the paragraph behind it`, async ({
    browser,
  }) => {
    await withTwoLists(browser, async ({ alicePage, artifactId, first, second }) => {
      const editor = documentEditor(alicePage);
      await selectTextIn(alicePage, editor, `${second}Af`);
      await putInAfterAnUnreadClick(alicePage, editor.locator(":scope > p").first(), () =>
        put(alicePage, "かな")
      );
      await expect
        .poll(async () => {
          const lines = (await getArtifactText(artifactId)).markdown.split("\n");
          return lines.filter((line) => /Intro|After|[かな]/.test(line));
        })
        .toEqual(["Intro.かな", "After."]);
      return ["Which one?", first, second];
    });
  });
}

// SLOW(>=2s): the two-list fixture below - two editor mounts, a severed transport each and the
test("dragging a selection from the question into the first list of an ask holding two lists to its second list keeps every word", async ({
  browser,
}) => {
  await withTwoLists(browser, async ({ alicePage, first, second }) => {
    await selectQuestionIntoFirstList(alicePage, first, second);
    const from = await alicePage.evaluate(() => {
      const box = window.getSelection()?.getRangeAt(0).getBoundingClientRect();
      return box && { x: box.x + box.width / 2, y: box.y + box.height / 2 };
    });
    const option = optionList(alicePage, 1).getByText(second);
    await expect(option).toBeVisible();
    const to = await option.boundingBox();
    if (!from || !to) throw new Error("the selection or the second list's option has no box");
    await alicePage.mouse.move(from.x, from.y);
    await alicePage.mouse.down();
    await alicePage.mouse.move(from.x + 5, from.y + 5, { steps: 3 });
    await alicePage.mouse.move(to.x + to.width - 2, to.y + to.height / 2, { steps: 10 });
    await alicePage.mouse.up();
    return ["Which one?", first.slice("Opt".length), "Option C", second];
  });
});

for (const [command, value] of [
  ["insertText", "x"],
  ["delete", undefined],
] as const) {
  // SLOW(>=2s): the two-list fixture below - two editor mounts, a severed transport each and the
  test(`document.execCommand("${command}") over a selection from the question into the first list of an ask holding two lists keeps the words outside it`, async ({
    browser,
  }) => {
    await withTwoLists(browser, async ({ alicePage, first, second }) => {
      const words = await selectQuestionIntoFirstList(alicePage, first, second);
      await alicePage.evaluate(([name, text]) => document.execCommand(name, false, text), [
        command,
        value,
      ] as const);
      return words;
    });
  });
}

// SLOW(>=2s): the two-list fixture below - two editor mounts, a severed transport each and the
test(`document.execCommand("insertText") over a selection from the question into the first list of an ask holding two lists keeps a second list whose text another option holds`, async ({
  browser,
}) => {
  await withTwoLists(browser, async ({ alicePage, artifactId, first, pages, second }) => {
    const later = `${second} later`;
    await placeCaret(alicePage, "after", first, optionList(alicePage, 0));
    await alicePage.keyboard.press("Enter");
    await alicePage.keyboard.insertText(later);
    await expect(optionList(alicePage, 0).getByRole("listitem")).toContainText([first, later]);
    await selectTextIn(alicePage, askContent(alicePage), "one?Opt");
    await alicePage.evaluate(() => document.execCommand("insertText", false, "x"));
    for (const page of pages) {
      const items = optionList(page, 1).getByRole("listitem");
      await expect(items).toHaveCount(1);
      await expect(items).toContainText(second);
      await expect(items).not.toContainText("later");
      await expect(askBlock(page)).toHaveAttribute("data-dispatch-ask-malformed", "true");
    }
    await expect
      .poll(async () => (await getArtifactText(artifactId)).markdown.split("\n"))
      .toContain(`* ${second}`);
    return ["Which ", first.slice("Opt".length), later, second];
  });
});

function secondListText(page: Page): Promise<string> {
  return optionList(page, 1).evaluate((list) => {
    const copy = list.cloneNode(true) as Element;
    for (const label of copy.querySelectorAll('[contenteditable="false"]')) label.remove();
    return copy.textContent ?? "";
  });
}

// SLOW(>=2s): the two-list fixture below - two editor mounts, a severed transport each and the
test("Ctrl+Z and Ctrl+Shift+Z with the caret in the question undo and redo a letter typed in the second list of an ask holding two lists", async ({
  browser,
}) => {
  await withTwoLists(browser, async ({ alicePage, artifactId, first, pages, second }) => {
    const typed = `${second.slice(0, -1)}x${second.slice(-1)}`;
    const storedLines = async () => (await getArtifactText(artifactId)).markdown.split("\n");
    const expectSecondList = async (text: string) => {
      for (const page of pages) await expect.poll(() => secondListText(page)).toBe(text);
      await expect.poll(storedLines).toContain(`* ${text}`);
    };
    await alicePage.clock.fastForward(600);
    await placeCaret(alicePage, "after", second, optionList(alicePage, 1));
    await alicePage.keyboard.press("ArrowLeft");
    await alicePage.keyboard.type("x");
    await expectSecondList(typed);

    await placeCaret(alicePage, "after", "Which", questionParagraph(alicePage));
    await alicePage.keyboard.press("ControlOrMeta+Z");
    await expectSecondList(second);

    await placeCaret(alicePage, "after", "Which", questionParagraph(alicePage));
    await alicePage.keyboard.press("ControlOrMeta+Shift+Z");
    await expectSecondList(typed);
    return ["Which one?", first];
  });
});
