/** A one-off measurement, on scratch branches only (INFRA-6758 plan v144 row 12, its reviewer's
 *  note 1): the reads and bytes of today's issue page's Spec tab, first load at 1440 px, on an
 *  issue where an open question and an unread reply wait on the reader. It writes one JSON line
 *  per request to SPEC_LOAD_OUT. Run at the pull request's head and at its base. */
import { writeFile } from "node:fs/promises";

import { createAsk, createComment, createIssue, createProject } from "./api";
import { expect, test } from "./test";

const agent = { actor: { id: "e2e-spec-load", kind: "session" as const }, as: "agent" as const };

test("the Spec tab's first load at 1440 px", async ({ page }) => {
  await createProject({ key: "SPL", name: "Spec load" });
  const issue = await createIssue({
    project: "SPL",
    spec: "# Spec\n\nThe ledger moves first.\n",
    title: "The issue whose Spec tab loads",
  });
  await createAsk(issue.key, { question: "Which order does the ledger take?" }, agent);
  const thread = await createComment(issue.key, { body: "Does the mirror move with it?" });
  await createComment(issue.key, { body: "It moves second.", reply_to: thread.id }, agent);
  await page.setViewportSize({ height: 900, width: 1440 });
  const rows: { bytes: number; method: string; path: string; status: number }[] = [];
  const pending: Promise<void>[] = [];
  page.on("response", (response) => {
    const url = new URL(response.url());
    if (!url.pathname.startsWith("/api/")) return;
    pending.push(
      response
        .request()
        .sizes()
        .then((sizes) => {
          rows.push({
            bytes: sizes.responseBodySize + sizes.responseHeadersSize,
            method: response.request().method(),
            path: `${url.pathname}${url.search}`,
            status: response.status(),
          });
        })
    );
  });
  const frames: string[] = [];
  page.on("websocket", (socket) => {
    socket.on("framesent", (frame) => {
      if (typeof frame.payload === "string") frames.push(frame.payload.slice(0, 200));
    });
  });
  await page.goto(`/issues/${issue.key}/spec`);
  await expect(page.getByTestId("issue-header").getByRole("heading", { level: 1 })).toBeVisible();
  await page.waitForLoadState("networkidle");
  await page.waitForTimeout(3_000);
  await Promise.all(pending);
  const out = process.env.SPEC_LOAD_OUT ?? "/work/out/spec-load.json";
  await writeFile(out, `${JSON.stringify({ frames, rows }, null, 1)}\n`);
});
