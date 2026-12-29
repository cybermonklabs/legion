import { mkdir } from "node:fs/promises";
import { baseUrl, createIssue, createIssueArtifact, createProject, userHeaders } from "./api";
import { runDispatch } from "./dispatch-cli";
import { pinnedUser } from "./document-delete-processes";
import { documentEditor, typeAtEnd } from "./editor";
import { pinnedTo } from "./harness-processes";
import { restoreProcesses, stopProcess } from "./process-control";
import { setDocumentDeleteFlag, storedText } from "./safe-delete";
import { expect, test, type Browser, type TestInfo } from "./test";
import { watchDocumentSockets } from "./witness/doc-wire";
import { expectDocumentSocket, expectTypingRefused, onA } from "./cross-build-document-admission";
import { savedEditText } from "./cross-build-test-helpers";
import { documentRead, expectDeletedRead } from "./cross-build-delete-rollback";

export async function releaseSmokeDocument(name: string) {
  await createProject({ key: "SMOKE", name: "Safe delete smoke" }, onA);
  const issue = await createIssue({ project: "SMOKE", title: name }, onA);
  const { artifact } = await createIssueArtifact(
    issue.key,
    { content: `# ${name}\n\n${savedEditText}\n`, name },
    onA
  );
  return {
    document: {
      id: artifact.id,
      path: `/issues/${issue.key}/artifacts/${artifact.slug}`,
      shows: savedEditText,
    },
    issue: issue.key,
    name: artifact.name,
    slug: artifact.slug,
  };
}

export async function smokePageDeleteRestore({ browser }: { browser: Browser }): Promise<void> {
  test.setTimeout(40_000);
  await setDocumentDeleteFlag("a", "on");
  try {
    const { document, name } = await releaseSmokeDocument("Page smoke notes");
    const context = await pinnedUser(browser, "alice", "a");
    try {
      const page = await context.newPage();
      const sockets = watchDocumentSockets(page, document.id);
      const writable = await expectDocumentSocket(
        document,
        sockets,
        "a",
        "a",
        "before delete",
        () => page.goto(document.path)
      );
      await expect(documentEditor(page)).toContainText(document.shows);
      const line = "The page wrote this line before the delete.";
      if (writable) {
        await typeAtEnd(page, line);
        await expect.poll(() => storedText(document.id)).toContain(line);
      } else {
        await expectTypingRefused(page, document, line);
      }
      await page
        .getByTestId("artifact-header")
        .getByRole("button", { exact: true, name: "Delete" })
        .click();
      const dialog = page.getByRole("dialog", { name: `Delete ${name}?` });
      const before = await documentRead(document.id, "a");
      expect(before.status).toBe(200);
      expect(await before.json()).toMatchObject({ document_delete: true });
      await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
      const deleted = page.getByTestId("deleted-document");
      await expect(deleted).toBeVisible();
      await expectDeletedRead(await documentRead(document.id, "a"));
      await expectDocumentSocket(document, sockets, "a", "a", "after restore", () =>
        deleted.getByRole("button", { exact: true, name: "Restore" }).click()
      );
      const restoredText = writable ? line : document.shows;
      await expect(documentEditor(page)).toContainText(restoredText);
      const live = await documentRead(document.id, "a");
      expect(live.status).toBe(200);
      expect(await live.json()).toMatchObject({
        delete_count: 1,
        markdown: expect.stringContaining(restoredText),
      });
    } finally {
      await context.close();
    }
  } finally {
    await setDocumentDeleteFlag("a", "off");
  }
}

export async function smokeCliDeleteRestore(
  { browser }: { browser: Browser },
  info: TestInfo
): Promise<void> {
  test.setTimeout(40_000);
  await setDocumentDeleteFlag("a", "on");
  try {
    const { document, issue, slug } = await releaseSmokeDocument("CLI smoke notes");
    const context = await pinnedUser(browser, "alice", "a");
    try {
      const page = await context.newPage();
      const sockets = watchDocumentSockets(page, document.id);
      const writable = await expectDocumentSocket(
        document,
        sockets,
        "a",
        "a",
        "before CLI delete",
        () => page.goto(document.path)
      );
      if (!writable) await expectTypingRefused(page, document, "CLI smoke read-only input");
      await expect(documentEditor(page)).toContainText(document.shows);
    } finally {
      await context.close();
    }
    await stopProcess("b");
    const home = info.outputPath("dispatch-home");
    await mkdir(home, { recursive: true });
    const headers = { ...(await userHeaders("alice", "a")), ...pinnedTo("a") };
    const minted = await fetch(new URL("/api/v1/me/agent-tokens", baseUrl), {
      body: JSON.stringify({ name: "CLI delete smoke", scopes: ["person"] }),
      headers: { ...headers, "Content-Type": "application/json" },
      method: "POST",
    });
    expect(minted.status, "the CLI smoke minted a personal token").toBe(201);
    const { id, token } = (await minted.json()) as { id: string; token: string };
    try {
      const call = async (command: string, exit: number) => {
        const result = await runDispatch([command, "--issue", issue, "--artifact", slug], home, {
          token,
        });
        const output = result.stdout + result.stderr;
        expect(result.code, `${command} exit: ${output}`).toBe(exit);
        return output;
      };
      await call("artifact-delete", 0);
      expect(await call("doc-read", 1)).toContain("ARTIFACT_DELETED");
      await expectDeletedRead(await documentRead(document.id, "a", token));
      await call("artifact-restore", 0);
      const restored = await call("doc-read", 0);
      expect(restored).toContain(document.shows);
      expect(restored).toContain("Delete count: 1");
    } finally {
      const revoked = await fetch(new URL(`/api/v1/me/agent-tokens/${id}`, baseUrl), {
        headers,
        method: "DELETE",
      });
      expect(revoked.status, "the CLI smoke revoked its personal token").toBe(204);
    }
  } finally {
    await restoreProcesses();
    await setDocumentDeleteFlag("a", "off");
  }
}
