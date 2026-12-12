/** @stack real pages of one document whose edits cross over their own `/ws/doc` sockets to one
 *  Dispatch room, an agent's whole-document upload and delete by block ID merged into that room,
 *  and the Markdown the server stores and serves after each merge */
import {
  agentDeleteBesideWord,
  ITEM_KINDS,
  nodeSelectionKept,
  ONE_PROCESS,
  orderedListsDrawn,
  secondParagraphWord,
  selectedRuleDeleted,
  thirdPageWord,
  uploadKeepsEditorMarks,
} from "./list-delete-stays";
import { test } from "./test";

// The rows' bodies are e2e/list-delete-stays.ts's, which e2e/list-delete-stays.multiprocess.e2e.ts
// runs with each page pinned to one of two Dispatch processes. Here one process serves them all.

for (const kind of ITEM_KINDS) {
  // SLOW(>=2s): three editor mounts, a held socket each and the merge, then a fresh reader and
  // three reloads read every surface.
  test(`a third page's word typed into the nested list survives two pages deleting the item's paragraphs (${kind})`, async ({
    browser,
  }) => {
    await thirdPageWord(browser, ONE_PROCESS, kind);
  });
}

for (const kind of ITEM_KINDS) {
  // SLOW(>=2s): two editor mounts, a held socket each and the merge, then a fresh reader and two
  // reloads read every surface.
  test(`a word typed into the item's second paragraph while another page deletes the first survives (${kind})`, async ({
    browser,
  }) => {
    await secondParagraphWord(browser, ONE_PROCESS, kind);
  });
}

// SLOW(>=2s): two editor mounts, a held socket each and the merge, then a fresh reader and two
// reloads read every surface.
test("a page whose selected rule another page deletes takes the deletion and sends the rule nowhere", async ({
  browser,
}) => {
  await selectedRuleDeleted(browser, ONE_PROCESS);
});

// SLOW(>=2s): two editor mounts, and a typed edit carried from one to the other.
test("a page keeps its node selection when another page edits beside the node", async ({
  browser,
}) => {
  await nodeSelectionKept(browser, ONE_PROCESS);
});

// SLOW(>=2s): two editor mounts, four typed edits stored, and twelve element screenshots.
test("ordered lists draw as before another page's edit", async ({ browser }, testInfo) => {
  await orderedListsDrawn(browser, ONE_PROCESS, testInfo);
});

for (const kind of ITEM_KINDS) {
  // SLOW(>=2s): an editor mount, a stored edit, a held socket, the agent's upload and the merge,
  // then a fresh reader and a reload read every surface.
  test(`an agent's Markdown write that drops an item's first paragraph beside an ordered list keeps the word a page types into the second (${kind})`, async ({
    browser,
  }) => {
    await agentDeleteBesideWord(browser, ONE_PROCESS, kind, "markdown");
  });
}

for (const kind of ITEM_KINDS) {
  // SLOW(>=2s): an editor mount, a stored edit, a held socket, the agent's delete and the merge,
  // then a fresh reader and a reload read every surface.
  test(`an agent's delete by block ID of an item's first paragraph beside an ordered list keeps the word a page types into the second (${kind})`, async ({
    browser,
  }) => {
    await agentDeleteBesideWord(browser, ONE_PROCESS, kind, "block");
  });
}

// SLOW(>=2s): two editor mounts, four typed edits stored, two uploads, three fresh loads of the
// reader and a reload of the writer.
test("an upload keeps the editor's marks on the blocks that it leaves unchanged", async ({
  browser,
}) => {
  await uploadKeepsEditorMarks(browser, ONE_PROCESS);
});
