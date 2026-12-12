/** @stack real pages of one document pinned to two Dispatch processes on one Postgres, whose edits
 *  cross over their own `/ws/doc` sockets, an agent's whole-document upload and delete by block ID
 *  on the second process, and the Markdown each process stores and serves after each merge */
import {
  agentDeleteBesideWord,
  ITEM_KINDS,
  nodeSelectionKept,
  orderedListsDrawn,
  secondParagraphWord,
  selectedRuleDeleted,
  TWO_PROCESSES,
  thirdPageWord,
  uploadKeepsEditorMarks,
} from "./list-delete-stays";
import { test } from "./test";

// The rows of e2e/list-delete-stays.e2e.ts, whose bodies are e2e/list-delete-stays.ts's, with
// each page pinned to one of two Dispatch processes (`TWO_PROCESSES`): page A on Dispatch A, page
// B on Dispatch B, so every crossing is between two processes. It runs in two-process mode
// alone (`bun run e2e:multiprocess`, DISPATCH_E2E_PROCESSES=2), as every `*.multiprocess.e2e.ts`
// does (e2e/playwright.config.ts).

for (const kind of ITEM_KINDS) {
  // SLOW(>=2s): three editor mounts, a held socket each and the merge, then a fresh reader and
  // three reloads read every surface of both processes.
  test(`a third page's word typed into the nested list survives two pages deleting the item's paragraphs (${kind})`, async ({
    browser,
  }) => {
    await thirdPageWord(browser, TWO_PROCESSES, kind);
  });
}

for (const kind of ITEM_KINDS) {
  // SLOW(>=2s): two editor mounts, a held socket each and the merge, then a fresh reader and two
  // reloads read every surface of both processes.
  test(`a word typed into the item's second paragraph while another page deletes the first survives (${kind})`, async ({
    browser,
  }) => {
    await secondParagraphWord(browser, TWO_PROCESSES, kind);
  });
}

// SLOW(>=2s): two editor mounts, a held socket each and the merge, then a fresh reader and two
// reloads read every surface of both processes.
test("a page whose selected rule another page deletes takes the deletion and sends the rule nowhere", async ({
  browser,
}) => {
  await selectedRuleDeleted(browser, TWO_PROCESSES);
});

// SLOW(>=2s): two editor mounts, and a typed edit carried from one process to the other.
test("a page keeps its node selection when another page edits beside the node", async ({
  browser,
}) => {
  await nodeSelectionKept(browser, TWO_PROCESSES);
});

// SLOW(>=2s): two editor mounts, four typed edits stored on both processes, and twelve element
// screenshots.
test("ordered lists draw as before another page's edit", async ({ browser }, testInfo) => {
  await orderedListsDrawn(browser, TWO_PROCESSES, testInfo);
});

for (const kind of ITEM_KINDS) {
  // SLOW(>=2s): an editor mount, a stored edit, a held socket, the agent's upload on the other
  // process and the merge, then a fresh reader and a reload read every surface.
  test(`an agent's Markdown write that drops an item's first paragraph beside an ordered list keeps the word a page types into the second (${kind})`, async ({
    browser,
  }) => {
    await agentDeleteBesideWord(browser, TWO_PROCESSES, kind, "markdown");
  });
}

for (const kind of ITEM_KINDS) {
  // SLOW(>=2s): an editor mount, a stored edit, a held socket, the agent's delete on the other
  // process and the merge, then a fresh reader and a reload read every surface.
  test(`an agent's delete by block ID of an item's first paragraph beside an ordered list keeps the word a page types into the second (${kind})`, async ({
    browser,
  }) => {
    await agentDeleteBesideWord(browser, TWO_PROCESSES, kind, "block");
  });
}

// SLOW(>=2s): two editor mounts, four typed edits stored on both processes, two uploads on the
// other process, three fresh loads of the reader and a reload of the writer.
test("an upload keeps the editor's marks on the blocks that it leaves unchanged", async ({
  browser,
}) => {
  await uploadKeepsEditorMarks(browser, TWO_PROCESSES);
});
