/** @stack real the Go server answers a page that comes back with what it missed, and stores what
 * the page's editor makes of it
 */

import { createIssue, createProject, editArtifact, getArtifactText } from "./api";
import type { DocumentFrame } from "./document-frames";
import {
  AGENTS_BLOCKS,
  AGENTS_LAST_LINE,
  carries,
  deletedByThePageItself,
  givePageHighYjsClient,
  newsToThePage,
  writtenByThePage,
} from "./document-pieces";
import { connectedDot, documentEditor, documentTransport, openSpec, typeAtEnd } from "./editor";
import { storedRows } from "./kept-edits";
import { expect, test } from "./test";
import { asUser } from "./users";

const FIRST_JOIN_FRAME_BYTES = 64 * 1024;

for (const { name, offline, online } of [
  { name: "sends no edit", offline: "", online: "" },
  { name: "sends only what was typed during the break", offline: "Typed away.", online: "" },
  {
    name: "sends only what was typed before and after its new connection opened",
    offline: "Typed ",
    online: "away.",
  },
]) {
  const during = offline + online;
  // SLOW(>=2s): the page's connection is cut, and its provider waits before it connects again.
  test(`a page that comes back to a document an agent changed ${name}, and every block and mark stays`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: "**Word** rest.\n\nMiddle.\n\nLast line.\n",
      title: "Back after a break",
    });
    const document = issue.primary_artifact_id;
    const agentEdits = (find: string, replacement: string) =>
      editArtifact(
        document,
        { ops: [{ find, op: "replace", with: replacement }] },
        { as: "agent" }
      );
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const transport = await documentTransport(page);
      const sent = () => transport.clientFrames().filter(carries);
      const count = (kind: DocumentFrame["sync"]) =>
        transport.clientFrames().filter(({ sync }) => sync === kind).length;
      await openSpec(page, issue.key, "Last line.");
      expect(sent()).toEqual([]);

      const connections = count("step1");
      transport.hold();
      transport.holdOpenings();
      await transport.sever();
      if (offline) await typeAtEnd(page, offline);
      transport.releaseOpenings();
      if (online) {
        await expect
          .poll(() => count("step1"), "the new connection opens")
          .toBeGreaterThan(connections);
        await page.keyboard.type(online);
        await expect.poll(() => sent().length, "the page sends what is typed").toBeGreaterThan(0);
        expect(
          sent()[0]?.clocks[0]?.from,
          "the letters typed on the new connection go out before the earlier ones"
        ).toBeGreaterThan(0);
      }
      await agentEdits("**Word** rest.", "`Word` rest.");
      await agentEdits("`Word` rest.", "**Word** rest.");
      await editArtifact(
        document,
        { ops: [{ after: "Middle.", markdown: AGENTS_BLOCKS, op: "insert" }] },
        { as: "agent" }
      );
      const before = await getArtifactText(document);

      const cut = transport.serverFrames().length;
      const answers = count("step2");
      transport.holdServerFrames();
      await transport.release();
      await expect(documentEditor(page)).toContainText(AGENTS_LAST_LINE);
      if (online) {
        await expect
          .poll(() => count("step2"), "the room asks again for what it had set aside")
          .toBeGreaterThan(answers + 1);
      }
      expect(deletedByThePageItself(transport)).toEqual([]);
      if (during) {
        const writers = sent().flatMap(({ clocks }) => clocks.map(({ client }) => client));
        expect(new Set(writers).size).toBe(1);
      } else {
        expect(sent()).toEqual([]);
        expect(await storedRows(page, document)).toEqual([]);
        expect((await getArtifactText(document)).token).toBe(before.token);
      }
      const answer = newsToThePage(transport, cut);
      expect(answer.map(({ sync }) => sync)).toEqual(["step2"]);
      expect(answer[0]?.message.length).toBeGreaterThan(FIRST_JOIN_FRAME_BYTES);
      await transport.releaseServerFrames();

      if (!during) await typeAtEnd(page, "Typed after.");
      await expect
        .poll(async () => (await getArtifactText(document)).markdown)
        .toBe(`${before.markdown}\n${during || "Typed after."}\n`);
      await expect(documentEditor(page).locator("strong", { hasText: "Word" })).toHaveCount(1);
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): the page's connection is cut twice, and its provider waits before it connects again.
test("a page whose line breaks again right behind the answer that it missed sends no edit, and every block and mark stays", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "**Word** rest.\n\nMiddle.\n\nLast line.\n",
    title: "Back after two breaks",
  });
  const document = issue.primary_artifact_id;
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const transport = await documentTransport(page);
    await openSpec(page, issue.key, "Last line.");
    transport.hold();
    await transport.sever();
    await editArtifact(
      document,
      {
        ops: [
          { find: "**Word** rest.", op: "replace", with: "`Word` rest." },
          { after: "Middle.", markdown: AGENTS_BLOCKS, op: "insert" },
        ],
      },
      { as: "agent" }
    );
    await editArtifact(
      document,
      { ops: [{ find: "`Word` rest.", op: "replace", with: "**Word** rest." }] },
      { as: "agent" }
    );
    const before = await getArtifactText(document);

    transport.severAfter(carries);
    await transport.release();
    await expect.poll(() => transport.closes().filter(({ by }) => by === "sever").length).toBe(2);
    await expect(documentEditor(page)).toContainText(AGENTS_LAST_LINE);
    await expect(connectedDot(page)).toHaveText("connected");
    expect(transport.clientFrames().flatMap(({ clocks }) => clocks)).toEqual([]);
    expect(deletedByThePageItself(transport)).toEqual([]);
    expect(await storedRows(page, document)).toEqual([]);
    expect((await getArtifactText(document)).token).toBe(before.token);

    await typeAtEnd(page, "Typed after.");
    await expect
      .poll(async () => (await getArtifactText(document)).markdown)
      .toBe(`${before.markdown}\nTyped after.\n`);
    expect(deletedByThePageItself(transport)).toEqual([]);
    await expect(documentEditor(page).locator("strong", { hasText: "Word" })).toHaveCount(1);
  } finally {
    await context.close();
  }
});

for (const { name, typed } of [
  { name: "sends no edit", typed: "" },
  { name: "sends only what was typed before the answer came", typed: "Typed first." },
]) {
  // SLOW(>=2s): the page's connection is cut, and its provider waits before it connects again.
  test(`a page that comes back to a document that was empty as it opened it ${name}, and every block stays`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Empty at first" });
    const document = issue.primary_artifact_id;
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.addInitScript(givePageHighYjsClient);
      const transport = await documentTransport(page);
      await page.goto(`/issues/${issue.key}/spec`);
      await expect(documentEditor(page)).toBeVisible();
      await expect(connectedDot(page)).toHaveText("connected");
      expect(transport.clientFrames().filter(carries)).toEqual([]);

      transport.hold();
      await transport.sever();
      await editArtifact(
        document,
        { ops: [{ after: "end", markdown: AGENTS_BLOCKS, op: "insert" }] },
        { as: "agent" }
      );
      const before = await getArtifactText(document);
      const answers = () => transport.serverFrames().slice(cut).filter(carries);
      const cut = transport.serverFrames().length;
      transport.holdServerFrames(carries);
      await transport.release();
      await expect.poll(() => answers().length).toBeGreaterThan(0);
      if (typed) {
        await documentEditor(page).click();
        await page.keyboard.type(typed);
      }
      await transport.releaseServerFrames();
      await expect(documentEditor(page)).toContainText(AGENTS_LAST_LINE);
      if (typed) {
        await expect
          .poll(() => deletedByThePageItself(transport).length, "the page moves its own words")
          .toBeGreaterThan(0);
      } else {
        expect(transport.clientFrames().filter(carries)).toEqual([]);
        expect(await storedRows(page, document)).toEqual([]);
        expect((await getArtifactText(document)).token).toBe(before.token);
        await typeAtEnd(page, "Typed after.");
      }
      await expect
        .poll(async () => (await getArtifactText(document)).markdown)
        .toBe(
          typed ? `${before.markdown.trimEnd()}${typed}\n` : `${before.markdown}\nTyped after.\n`
        );
      const writer = transport.clientFrames().find(carries)?.clocks[0]?.client;
      expect(
        deletedByThePageItself(transport).filter((item) => !item.startsWith(`${writer}:`)),
        "what the page deleted of others' words"
      ).toEqual([]);
      if (typed) {
        expect(
          writtenByThePage(transport).replaceAll(typed, ""),
          "what the page sent beside the typed words and their move"
        ).toBe("");
      }
    } finally {
      await context.close();
    }
  });
}
