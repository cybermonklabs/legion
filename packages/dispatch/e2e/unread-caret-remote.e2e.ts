/** @stack real document editing over `/ws/doc` by a person, another reader and an agent */
import { createIssue, createProject, editArtifact, getArtifactText } from "./api";
import { carriesClocks } from "./document-frames";
import { connectedDot, documentTransport, placeCaret, selectTextIn } from "./editor";
import { expect, type Page, test } from "./test";
import {
  endSelectionHold,
  expectStored,
  freshDocument,
  holdSelectionReads,
  keepDocumentView,
  labelAt,
  openAs,
  paragraph,
  readCarets,
  recordRemoteDispatches,
  remoteDispatches,
  shownParagraphs,
} from "./unread-caret";
import { asUser } from "./users";

interface Case {
  name: string;
  title: string;
  secondReaderAt: number;
  start: "before" | "after";
  moves: readonly string[];
  act(other: { bob: Page; artifactId: string }): Promise<unknown>;
  drawn(alice: Page): Promise<void>;
  editFirst: boolean;
  stored: readonly string[];
}

const cases: Case[] = [
  {
    act: ({ artifactId }) =>
      editArtifact(artifactId, {
        ops: [{ find: "abcdef", occurrence: 2, op: "replace", with: "abcdefZ" }],
      }),
    drawn: (alice) =>
      expect.poll(() => shownParagraphs(alice)).toEqual(["abcdef", "abcdef", "abcdefZ"]),
    editFirst: true,
    moves: ["ArrowLeft"],
    name: "D",
    secondReaderAt: 1,
    start: "after",
    stored: ["abcdef", "abcdeXf", "abcdefZ"],
    title: "an agent's edit through the document edit route after the person's ArrowLeft",
  },
  {
    act: ({ bob }) => placeCaret(bob, "after", "abcd", paragraph(bob, 3)),
    drawn: (alice) => expect.poll(() => labelAt(alice, 3, "bob")).toBe(4),
    editFirst: false,
    moves: ["End", "ArrowLeft"],
    name: "E",
    secondReaderAt: 3,
    start: "before",
    stored: ["abcdef", "abcdeXf", "abcdef"],
    title: "the other reader's caret move after the person's End and ArrowLeft",
  },
];

for (const run of cases) {
  // SLOW(>=2s): two signed-in readers are two browser contexts with an editor each, and the row
  test(`${run.title}, before the editor read the caret move, keeps the person's caret (case ${run.name})`, async ({
    browser,
  }) => {
    const { artifactId, key } = await freshDocument();
    const [alice, bob] = await Promise.all([
      openAs(browser, "alice", key),
      openAs(browser, "bob", key),
    ]);
    try {
      await placeCaret(bob.page, "after", "a", paragraph(bob.page, run.secondReaderAt));
      await expect.poll(() => labelAt(alice.page, run.secondReaderAt, "bob")).toBe(1);
      await placeCaret(alice.page, run.start, "abcdef", paragraph(alice.page, 2));
      await keepDocumentView(alice.page);
      await holdSelectionReads(alice.page);
      for (const move of run.moves) await alice.page.keyboard.press(move);
      await recordRemoteDispatches(alice.page);
      const carets = await readCarets(paragraph(alice.page, 2));
      test.info().annotations.push({
        description: `case ${run.name}: ${JSON.stringify(carets)}`,
        type: "carets before the other party's act",
      });
      expect(carets.browser, "the browser's caret in paragraph 2, before f").toBe(5);
      expect(carets.proseMirror, "ProseMirror's selection is not the browser's").not.toBe(5);
      await run.act({ artifactId, bob: bob.page });
      await run.drawn(alice.page);
      if (run.editFirst) {
        const dispatched = await remoteDispatches(alice.page);
        test.info().annotations.push({
          description: `case ${run.name}: ${JSON.stringify(dispatched)}`,
          type: "dispatches from the person's last move until the edit was drawn",
        });
        expect(dispatched[0], "the first dispatch for the other party's act").toBe("remote change");
      }
      await endSelectionHold(alice.page);
      await alice.page.keyboard.type("X");
      await expectStored(alice.page, artifactId, run.stored);
    } finally {
      await bob.context.close();
      await alice.context.close();
    }
  });
}

// SLOW(>=2s): two signed-in readers open one document.
test("a caret at the start of a line stays there while somebody else types in front of its words", async ({
  browser,
}) => {
  const { artifactId, key } = await freshDocument();
  const [alice, bob] = await Promise.all([
    openAs(browser, "alice", key),
    openAs(browser, "bob", key),
  ]);
  try {
    for (const { page } of [alice, bob]) {
      await placeCaret(page, "before", "abcdef", paragraph(page, 2));
    }
    await bob.page.keyboard.type("Bobby ", { delay: 40 });
    await expect
      .poll(async () => (await shownParagraphs(alice.page))[1], "the other's words")
      .toBe("Bobby abcdef");
    await alice.page.keyboard.type("Alice ");
    await expectStored(alice.page, artifactId, ["abcdef", "Alice Bobby abcdef", "abcdef"]);
  } finally {
    await bob.context.close();
    await alice.context.close();
  }
});

// SLOW(>=2s): two signed-in readers, and each waits for what the other did.
test("after an Undo of a deletion of a word and its space the next key leaves whole what somebody else types there", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Alpha big Omega\n\nAnother line.\n",
    title: "An Undo beside somebody else's word",
  });
  const [alice, bob] = await Promise.all([
    openAs(browser, "alice", issue.key),
    openAs(browser, "bob", issue.key),
  ]);
  const bothShow = async (line: string) => {
    for (const { page } of [alice, bob]) {
      await expect.poll(() => shownParagraphs(page)).toEqual([line, "Another line."]);
    }
  };
  try {
    await selectTextIn(alice.page, paragraph(alice.page, 1), " big");
    await alice.page.keyboard.press("Backspace");
    await bothShow("Alpha Omega");
    await placeCaret(bob.page, "after", "Alpha", paragraph(bob.page, 1));
    await bob.page.keyboard.type("his");
    await bothShow("Alphahis Omega");
    await alice.page.keyboard.press("ControlOrMeta+z");
    await bothShow("Alpha bighis Omega");
    await alice.page.keyboard.type("Q");
    await bothShow("AlphaQhis Omega");
    await bob.page.keyboard.type("tory");
    await expectStored(alice.page, issue.primary_artifact_id, [
      "AlphaQhistory Omega",
      "Another line.",
    ]);
  } finally {
    await bob.context.close();
    await alice.context.close();
  }
});

const LINES = 20;

// SLOW(>=2s): two signed-in readers type at once into each of twenty lines, a key every 40 ms.
test("two who type at the same moment at the end of one line write whole words, in each of twenty lines", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const lines = Array.from({ length: LINES }, (_, index) => `Line ${index}:`);
  const issue = await createIssue({
    project: "CORE",
    spec: `${lines.join("\n\n")}\n`,
    title: "Two at the end of one line",
  });
  const [alice, bob] = await Promise.all([
    openAs(browser, "alice", issue.key),
    openAs(browser, "bob", issue.key),
  ]);
  try {
    const words = [" first", " other"] as const;
    for (const [index, line] of lines.entries()) {
      await Promise.all(
        [alice, bob].map(({ page }) => placeCaret(page, "after", line, paragraph(page, index + 1)))
      );
      await Promise.all([
        alice.page.keyboard.type(words[0], { delay: 40 }),
        bob.page.keyboard.type(words[1], { delay: 40 }),
      ]);
    }
    const typed = lines.join("").length + LINES * words.join("").length;
    const storedLines = async () =>
      (await getArtifactText(issue.primary_artifact_id)).markdown.trimEnd().split("\n\n");
    await expect.poll(async () => (await storedLines()).join("").length).toBe(typed);
    const stored = await storedLines();
    const torn = stored.filter((line, index) => {
      const whole = [words.join(""), [...words].reverse().join("")];
      return !whole.map((both) => `${lines[index]}${both}`).includes(line);
    });
    expect(torn, "the lines in which a word is torn").toEqual([]);
    for (const { page } of [alice, bob]) {
      await expect.poll(() => shownParagraphs(page)).toEqual(stored);
    }
  } finally {
    await bob.context.close();
    await alice.context.close();
  }
});

for (const { each, words } of [
  { each: "a space and a word", words: [" first", " other"] },
  { each: "a word and a space", words: ["first ", "other "] },
] as const) {
  // SLOW(>=2s): two signed-in readers, and each waits for the other's letter before the next key.
  test(`two who type in front of a space, each ${each}, write whole words, when each key crosses and when whole words do`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const starts = ["Each key", "Whole words"];
    const issue = await createIssue({
      project: "CORE",
      spec: `${starts.map((start) => `${start} crossed.`).join("\n\n")}\n`,
      title: "Two in front of a space",
    });
    const contexts = await Promise.all(["alice", "bob"].map((login) => asUser(browser, login)));
    try {
      const people = await Promise.all(
        contexts.map(async (context) => {
          const page = await context.newPage();
          const transport = await documentTransport(page);
          await page.goto(`/issues/${issue.key}/spec`);
          await expect(connectedDot(page)).toHaveText("connected");
          return { page, transport };
        })
      );
      const letters = [...words[0]].map((letter, index) => [letter, words[1].charAt(index)]);
      for (const [index, crossing] of [letters, [words]].entries()) {
        for (const { page } of people) {
          await placeCaret(page, "after", starts[index] ?? "", paragraph(page, index + 1));
        }
        let length = `${starts[index]} crossed.`.length;
        for (const typed of crossing) {
          for (const { transport } of people) {
            transport.holdServerFrames(({ sync }) => sync === "update");
          }
          await Promise.all(
            people.map(({ page }, person) => page.keyboard.type(typed[person] ?? ""))
          );
          for (const { transport } of people) await transport.releaseServerFrames();
          length += typed.join("").length;
          for (const { page } of people) {
            await expect
              .poll(async () => (await shownParagraphs(page))[index]?.length, "both typed")
              .toBe(length);
          }
        }
      }
      const shown = await Promise.all(people.map(({ page }) => shownParagraphs(page)));
      expect(shown[1], "the other page").toEqual(shown[0]);
      const both = [words.join(""), [...words].reverse().join("")];
      for (const [index, start] of starts.entries()) {
        expect(both.map((whole) => `${start}${whole} crossed.`)).toContain(shown[0]?.[index]);
      }
      await expect
        .poll(async () => (await getArtifactText(issue.primary_artifact_id)).markdown)
        .toBe(`${shown[0]?.join("\n\n")}\n`);
    } finally {
      for (const context of contexts) await context.close();
    }
  });
}

// SLOW(>=2s): two signed-in readers, and each waits for the other's letter before it goes on.
test("two who begin at once in a line that Enter has just made write each word once", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "Stays.\n", title: "A new empty line" });
  const contexts = await Promise.all(["alice", "bob"].map((login) => asUser(browser, login)));
  try {
    const people = await Promise.all(
      contexts.map(async (context, index) => {
        const page = await context.newPage();
        const transport = await documentTransport(page);
        await page.goto(`/issues/${issue.key}/spec`);
        await expect(connectedDot(page)).toHaveText("connected");
        return { page, transport, word: ["Alice", "Bobby"][index] ?? "" };
      })
    );
    const [alice, bob] = people.map(({ page }) => page) as [Page, Page];
    await placeCaret(alice, "after", "Stays.", paragraph(alice, 1));
    await alice.keyboard.press("Enter");
    await expect.poll(() => shownParagraphs(bob)).toEqual(["Stays.", ""]);
    await placeCaret(bob, "after", "Stays.", paragraph(bob, 1));
    await bob.keyboard.press("ArrowDown");

    const hold = () => {
      for (const { transport } of people) {
        transport.holdServerFrames(({ sync }) => sync === "update");
      }
    };
    hold();
    const sentBefore = people.map(({ transport }) => transport.clientFrames().length);
    await Promise.all(people.map(({ page, word }) => page.keyboard.type(word.slice(0, 1))));
    for (const [index, { transport }] of people.entries()) {
      const typed = () =>
        transport
          .clientFrames()
          .slice(sentBefore[index])
          .flatMap(({ clocks }) => clocks);
      const other = people[1 - index]?.transport;
      await expect
        .poll(() =>
          typed().some((range) =>
            other?.serverFrames().some((frame) => carriesClocks(frame, range))
          )
        )
        .toBe(true);
    }
    for (const { transport } of people) void transport.releaseServerFrames();
    hold();
    for (const { page } of people) {
      await expect.poll(async () => (await shownParagraphs(page))[1]?.length).toBe(2);
    }
    await Promise.all(people.map(({ page, word }) => page.keyboard.type(word.slice(1))));
    for (const { transport } of people) await transport.releaseServerFrames();

    const stored = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    await expect.poll(stored).toMatch(/^Stays\.\n\n(AliceBobby|BobbyAlice)\n$/);
    for (const page of [alice, bob]) {
      await expect
        .poll(async () => (await shownParagraphs(page)).join("\n\n"))
        .toBe((await stored()).trimEnd());
    }
  } finally {
    for (const context of contexts) await context.close();
  }
});

// SLOW(>=2s): two signed-in readers, and the provider waits before it connects one of them again.
test("two who write at the end of one line through a break, and go on after it, keep their words whole", async ({
  browser,
}) => {
  const { artifactId, key } = await freshDocument();
  const context = await asUser(browser, "alice");
  const alice = await context.newPage();
  const transport = await documentTransport(alice);
  await alice.goto(`/issues/${key}/spec`);
  await expect(connectedDot(alice)).toHaveText("connected");
  const bob = await openAs(browser, "bob", key);
  try {
    for (const page of [alice, bob.page]) {
      await placeCaret(page, "after", "abcdef", paragraph(page, 2));
    }
    transport.hold();
    await transport.sever();
    await alice.keyboard.type(" Alice");
    await bob.page.keyboard.type(" Bobby");
    await transport.release();
    const line = async (page: Page) => (await shownParagraphs(page))[1];
    await expect.poll(() => line(alice), "the other's words after the break").toContain(" Bobby");
    await expect.poll(() => line(bob.page), "the words of the break").toContain(" Alice");

    await Promise.all([alice.keyboard.type(" goes on"), bob.page.keyboard.type(" as well")]);
    const stored = async () => (await getArtifactText(artifactId)).markdown.split("\n\n")[1];
    await expect
      .poll(async () => (await stored())?.length)
      .toBe("abcdef Alice goes on Bobby as well".length);
    expect(["abcdef Alice goes on Bobby as well", "abcdef Bobby as well Alice goes on"]).toContain(
      await stored()
    );
  } finally {
    await bob.context.close();
    await context.close();
  }
});
