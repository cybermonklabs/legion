/** @stack real the read-only admission is decided at socket open */
import type { Actor } from "../web/src/api/types";
import { createIssue, createProject, patchIssue } from "./api";
import { connectedDot, countDocumentSockets, documentEditor, reconnectedSockets } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

const reopener = {
  actor: { id: "e2e-doc-reload", kind: "session" } as Actor,
  as: "agent" as const,
};

// SLOW(>=2s): the property is what one page holds across three admissions, so the row pays one
test("a reconnect admitted read-only before the issue read names the reload @webkit @firefox", async ({
  browser,
}) => {
  await createProject({ key: "DOC", name: "Doc reload" });
  const issue = await createIssue({
    project: "DOC",
    spec: "## Plan\n\nContext.\n",
    title: "Reload to edit",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const sockets = countDocumentSockets(page, issue.primary_artifact_id);
    await page.addInitScript(() => {
      const Native = window.WebSocket;
      window.WebSocket = class extends Native {
        constructor(url: string | URL, protocols?: string | string[]) {
          const raised = new URL(String(url), window.location.href);
          if (raised.pathname.startsWith("/ws/doc/")) {
            const version = Number(raised.searchParams.get("schema_version"));
            raised.searchParams.set("schema_creatable", String(version + 1));
          }
          super(raised.toString(), protocols);
        }
      };
    });
    const reading = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    let hold = false;
    await page.route(
      (url: URL) => url.pathname === `/api/v1/issues/${issue.key}`,
      async (route) => {
        if (route.request().method() !== "GET" || !hold) return route.fallback();
        const response = await route.fetch();
        const read = (await response.json()) as { closed_at: string | null };
        if (read.closed_at !== null) {
          await route.fulfill({ json: read, response });
          return;
        }
        hold = false;
        reading.resolve();
        await release.promise;
        await route.fulfill({ json: read, response });
      }
    );
    await page.clock.install();
    await page.goto(`/issues/${issue.key}`);

    await expect(documentEditor(page)).toContainText("Context.");
    await expect(connectedDot(page)).toBeVisible();
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "false");
    await expect(page.getByText("Reload to edit.")).toBeVisible();

    await page.getByRole("button", { name: "Close issue" }).click();
    await expect(page.getByRole("button", { name: "Reopen" })).toBeVisible();
    await expect(page.getByText("This issue is closed. Its document is read-only.")).toBeVisible();
    await reconnectedSockets(page, sockets, 2);
    await expect(connectedDot(page)).toBeVisible();
    await expect(page.getByText("Reload to edit.")).toHaveCount(0);

    hold = true;
    await patchIssue(issue.key, { status: "backlog" }, reopener);
    await reading.promise;
    await reconnectedSockets(page, sockets, 3);
    release.resolve();

    await expect(page.getByRole("button", { name: "Close issue" })).toBeVisible();
    await expect(page.getByText("This issue is closed. Its document is read-only.")).toHaveCount(0);
    await expect(connectedDot(page)).toBeVisible();
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "false");
    await expect(page.getByText("Reload to edit.")).toBeVisible();
  } finally {
    await alice.close();
  }
});
