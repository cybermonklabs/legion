/** @stack real this tree's page opens a document holding an element this build cannot read, with
 *  every request of its context pinned to one Dispatch process: it says so, offers no replace drop
 *  zone, and the stored document stays as it was */
import { setTimeout as sleep } from "node:timers/promises";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { baseUrl, createIssue, createProject, e2eAgentToken } from "./api";
import { measureBrowserLoad } from "./browser-consumption";
import { pinnedUser } from "./document-delete-processes";
import { documentEditor } from "./editor";
import {
  type DispatchProcess,
  dispatchProcesses,
  pinnedTo,
  servesThisTree,
  webDistOf,
} from "./harness-processes";
import { settledValue } from "./settled";
import { expect, test } from "./test";
import { readDist } from "./two-builds-pair";
import { readStored } from "./witness/shadow";
import { processHook } from "./witness/surfaces";

const NEWER_ELEMENT = "test_newer_block";

const WATCH_MS = 3_000;

async function storedDocument(id: string): Promise<{ head: number; tree: DocumentJSON }> {
  const { head, tree } = await readStored(id);
  return { head, tree };
}

async function textOn(
  id: string,
  target: DispatchProcess
): Promise<{ status: number; body: string }> {
  const answer = await fetch(new URL(`/api/v1/artifacts/${id}/text`, baseUrl), {
    headers: { Authorization: `Bearer ${e2eAgentToken}`, ...pinnedTo(target) },
  });
  return { body: await answer.text(), status: answer.status };
}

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
    const before = await settledValue(
      "the stored document before the page opens it",
      () => storedDocument(id),
      { intervals: [500] }
    );

    const context = await pinnedUser(browser, "alice", target);
    try {
      const page = await context.newPage();
      await measureBrowserLoad(
        page,
        {
          apiProcess: target,
          assetProcess: target,
          dist: readDist(webDistOf(target)),
          origin: baseUrl,
          pageProcess: target,
          runtimeRum: true,
          side: `${target} page / ${target} API`,
        },
        test.info(),
        () => page.goto(`/issues/${issue.key}/spec`)
      );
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

      for (const deadline = Date.now() + WATCH_MS; Date.now() < deadline; ) {
        expect(
          await storedDocument(id),
          "the stored document while the page holds it open"
        ).toEqual(before);
        await sleep(250);
      }
      await expect(newer).toBeVisible();
      await expectNewerContent(id, target);
    } finally {
      await context.close();
    }
  });
}
