/** @stack real this tree's page opens a document holding an element this build cannot read, with
 *  every request of its context pinned to one Dispatch process: it says so, offers no replace drop
 *  zone, and the stored document stays as it was */
import { setTimeout as sleep } from "node:timers/promises";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { baseUrl, createIssue, createProject, e2eAgentToken } from "./api";
import { pinnedUser } from "./document-delete-processes";
import { documentEditor } from "./editor";
import {
  type DispatchProcess,
  dispatchProcesses,
  pinnedTo,
  servesThisTree,
} from "./harness-processes";
import { settledValue } from "./settled";
import { expect, test } from "./test";
import { readStored } from "./witness/shadow";
import { processHook } from "./witness/surfaces";

/**
 * During a roll a newer build can write an element this build does not know into a document both
 * builds serve. This tree's page that opens such a document says so and offers no upload or
 * rebuild to replace it, since a replacement deletes that element. It writes nothing over the
 * document either: while the page holds it open, the stored document keeps the element and gains
 * no update.
 *
 * Each row pins every request of its context to one process (`dispatch-e2e-process`), seeds the
 * document there, and writes the element with that process's test hook
 * (`POST /api/v1/artifacts/{id}/_test/newer-content`, `docs.InjectUnknownElementForTest`). The hook
 * is called on that process's own port (`processHook`, e2e/witness/surfaces.ts), because the
 * round-robin proxy sends every `/_test/` request to both processes. B's row runs only where B is
 * this tree, its server and its page (`servesThisTree`, e2e/harness-processes.ts).
 */

/** The type name of the element the hook writes (`docs.UnknownElementForTest`). */
const NEWER_ELEMENT = "test_newer_block";

/** How long the stored document is watched once the page shows that it cannot show it: longer than
 *  a document socket's first reconnect draw, a room's write and the harness's settle delay (250 ms,
 *  e2e/run-server.sh), so a write the page made once it loaded has landed by its end. */
const WATCH_MS = 3_000;

/** The document `id` as a load reads it from the database: the head its stored updates fold to,
 *  which every write over the document moves and a compaction does not, and the tree. */
async function storedDocument(id: string): Promise<{ head: number; tree: DocumentJSON }> {
  const { head, tree } = await readStored(id);
  return { head, tree };
}

/** The status and body of the document `id`'s text read on `target`. */
async function textOn(
  id: string,
  target: DispatchProcess
): Promise<{ status: number; body: string }> {
  const answer = await fetch(new URL(`/api/v1/artifacts/${id}/text`, baseUrl), {
    headers: { Authorization: `Bearer ${e2eAgentToken}`, ...pinnedTo(target) },
  });
  return { body: await answer.text(), status: answer.status };
}

/** Requires that the document `id`'s text read on `target` is refused as newer content, naming the
 *  element the hook wrote. */
async function expectNewerContent(id: string, target: DispatchProcess): Promise<void> {
  const text = await textOn(id, target);
  expect(text.status, text.body).toBe(409);
  expect(text.body).toContain('"code":"DOC_NEWER_CONTENT"');
  expect(text.body).toContain(NEWER_ELEMENT);
}

for (const target of dispatchProcesses) {
  const name = `Dispatch ${target.toUpperCase()}`;

  // SLOW(>=2s): the stored document is watched for WATCH_MS once the page has loaded.
  test(`a document holding newer content, opened on ${name}, shows that state, offers no replace drop zone and is not written over`, async ({
    browser,
  }) => {
    test.skip(
      !servesThisTree(target),
      `${name} is not this tree (DISPATCH_E2E_BINARY_B or a DISPATCH_E2E_WEB_DIST_B of another ` +
        "build), and this row tests this tree's page against this tree's test hook"
    );
    await createProject({ key: "NEW", name: "Newer content" }, { process: target });
    const issue = await createIssue(
      { project: "NEW", spec: "Written before the newer element.\n", title: "Newer content" },
      { process: target }
    );
    const id = issue.primary_artifact_id;
    const injected = await processHook(
      target,
      "POST",
      `/api/v1/artifacts/${id}/_test/newer-content`
    );
    expect(injected.status, JSON.stringify(injected.body)).toBe(204);
    await expectNewerContent(id, target);
    await expect
      .poll(async () => (await storedDocument(id)).tree.content?.at(-1)?.type, {
        message: "the stored document ends with the element the hook wrote",
      })
      .toBe(NEWER_ELEMENT);
    // Two reads half a second apart, past the harness's settle delay, so a write the hook left in
    // flight has landed before the page opens.
    const before = await settledValue(
      "the stored document before the page opens it",
      () => storedDocument(id),
      { intervals: [500] }
    );

    const context = await pinnedUser(browser, "alice", target);
    try {
      const page = await context.newPage();
      await page.goto(`/issues/${issue.key}/spec`);
      const editor = page.getByRole("region", { name: "Document editor" });
      const newer = editor.getByRole("status").filter({
        hasText: "This document holds content this version of Dispatch cannot show yet.",
      });
      await expect(newer).toBeVisible();
      await expect(
        editor.getByText("Upload markdown to replace and repair this document.")
      ).toHaveCount(0);
      await expect(editor.getByLabel("Upload artifact")).toHaveCount(0);
      await expect(
        editor.getByRole("button", { name: "Rebuild from the latest version" })
      ).toHaveCount(0);
      await expect(documentEditor(page)).toBeHidden();

      // Nothing on the page says it wrote over the document, so the store is read again and again
      // for WATCH_MS.
      for (const deadline = Date.now() + WATCH_MS; Date.now() < deadline; ) {
        expect(
          await storedDocument(id),
          "the stored document while the page holds it open"
        ).toEqual(before);
        // No write over the document may land during the watch; a quarter second between reads keeps the load light and still sees a write within the watch.
        await sleep(250);
      }
      await expect(newer).toBeVisible();
      await expectNewerContent(id, target);
    } finally {
      await context.close();
    }
  });
}
