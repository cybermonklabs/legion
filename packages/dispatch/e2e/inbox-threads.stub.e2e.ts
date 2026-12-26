/** @stack stub
 *  The Inbox's thread rows: the Reply and Agent rows that stand in the one list
 *  beside the reader's open asks and approvals, and what the Type filter makes of them.
 *
 *  Each row reads what the page draws over one fixed list, so each runs against a recording
 *  rather than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 *  Two rows of this family stayed in `inbox-threads.e2e.ts`, each with its reason written there.
 *
 *  Three seeds, because the first row counts a whole Inbox of its own and the last reads one
 *  thread whose root its author deleted.
 *
 *  Everything here is made up: this repository is public, so nothing names a real person, host or
 *  project.
 */
import { expect } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";

import { setLiveSessions } from "./agents";
import { createAsk, createComment, createIssue, createProject, deleteComment } from "./api";
import { setPendingCredentialRequests } from "./fake-broker-helpers";
import { control } from "./filters";
import {
  agentRowId,
  asSession,
  compactInboxLink,
  expectSidebarInboxCount,
  holdReadMarks,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  seedMessageThread,
  seedThirteen,
  THREAD_SESSION,
} from "./inbox-threads";
import { openField } from "./inbox-view";
import { measureLayout } from "./layout-measure";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    request: "GET //127.0.0.1/api/v1/artifacts/ace5dd03-b109-43bf-88a9-b417f68ba733",
    row: "the Type filter counts and narrows the one list of asks, approvals, replies and agent messages",
  },
  {
    project: "stub",
    request:
      "PUT //127.0.0.1/api/v1/me/agents/019a1c01-0d7b-7a2a-8e93-4a5b6c7d8e01/state body:d564a907f832d1ba12cc25b6492df5eb06a73160d4b21fcb044ae3cbaf254004",
    row: "the Type filter counts and narrows the one list of asks, approvals, replies and agent messages",
  },
  {
    project: "stub",
    request: "GET //127.0.0.1/api/v1/agents/019a1c01-0d7b-7a2a-8e93-4a5b6c7d8e01/messages",
    row: "the old Replies address opens the Inbox on its Reply rows, under one Inbox count",
  },
  {
    project: "stub",
    request: "GET //127.0.0.1/api/v1/agents/pods?id=019a1c01-0d7b-7a2a-8e93-4a5b6c7d8e01",
    row: "the old Replies address opens the Inbox on its Reply rows, under one Inbox count",
  }
);

const repliesList = stubbed(async () => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  for (const title of ["Ledger rollout", "Mirror retries"]) {
    const issue = await createIssue({ project: "CORE", title });
    await createAsk(issue.key, { question: `${title}: ship tonight?` }, asSession());
  }
  await setPendingCredentialRequests([
    {
      approve_url: "https://secrets.internal.example/approve/record-alice",
      approver: "alice",
      dispatch_scopes: null,
      identifiers: ["LEDGER_API_KEY"],
      kind: "agent_secret",
      reason: "",
      record_id: "record-alice",
      requested_at: new Date().toISOString(),
      session: { enrollment: null, request: null },
    },
  ]);
  const commentIssue = await createIssue({ project: "CORE", title: "Audit clock" });
  const comment = await seedCommentThread(
    commentIssue.key,
    "Please fix the flaky clock test.",
    "Done: the clock test is green."
  );
  const messageIssue = await createIssue({ project: "CORE", title: "Build status" });
  const message = await seedMessageThread(
    messageIssue.key,
    "Where is the nightly build?",
    "On the mirror, replaying."
  );
  await seedAgentThread({ body: "What is the rollout status?", replies: ["Green."] });
  return { comment, counted: 6, message };
});

repliesList.use({ abortsUnanswered });

repliesList(
  "the old Replies address opens the Inbox on its Reply rows, under one Inbox count",
  async ({ page, scene }) => {
    await holdReadMarks(page);
    await page.goto("/replies");

    await expect(page).toHaveURL(
      (url) => url.pathname === "/" && url.searchParams.get("type") === "reply"
    );
    await expect(
      control(page, CONTROL.chip).and(
        page.getByRole("button", { name: "Remove Type: Threads filter" })
      )
    ).toHaveCount(1);
    const rows = page.locator("[data-inbox-row]");
    await expect(rows).toHaveCount(3);
    await expect(page.locator(`[data-inbox-row="${replyRowId(scene.comment)}"]`)).toBeVisible();
    await expect(page.locator(`[data-inbox-row="${replyRowId(scene.message)}"]`)).toBeVisible();
    await expect(rows.locator('[data-inbox-kind="agent"]')).toHaveCount(1);

    const navigation = page.getByRole("navigation", { name: "Navigation" });
    await expect(navigation.getByRole("link", { name: /Replies/ })).toHaveCount(0);
    await expectSidebarInboxCount(page, scene.counted);

    await page.setViewportSize({ height: 900, width: 1024 });
    await page.goto("/agents");
    await expect(page.getByRole("heading", { name: "Agents" })).toBeVisible();
    await expect(compactInboxLink(page)).toHaveCount(1);
    await expect(compactInboxLink(page)).toHaveText(`Inbox ${scene.counted}`);
  }
);

const test = stubbed(seedThirteen);

test("the Type filter counts and narrows the one list of asks, approvals, replies and agent messages", async ({
  page,
  scene,
}) => {
  await page.goto("/");
  const rows = page.locator("[data-inbox-row]");
  await expect(rows).toHaveCount(scene.listed);

  const unread = page.locator("[data-inbox-row] [aria-label='Unread']");
  await expect(unread).toHaveCount(8);
  const threadTitle = page
    .locator(`[data-inbox-row="${replyRowId(scene.askThread)}"] a[data-inbox-owner]`)
    .first();
  await expect(threadTitle).toHaveClass(/font-semibold/);

  await expect(page.locator(`[data-inbox-row="${agentRowId(scene.accepted)}"]`)).toHaveCount(1);

  const options = await openField(page, "type");
  await expect(options.getByRole("option")).toHaveCount(4);
  const counted = async (name: string): Promise<number> => {
    const label = await options
      .getByRole("option", { name: new RegExp(`^${name}, `) })
      .getAttribute("aria-label");
    return Number((label ?? "").replace(`${name}, `, "").replace(" rows", ""));
  };
  expect((await counted("Question")) + (await counted("Decision"))).toBe(4);
  expect(await counted("Approval")).toBe(2);
  expect(await counted("Threads")).toBe(7);

  const search = page.getByRole("combobox", { name: "Search type" });
  await search.fill("thre");
  await expect(options.getByRole("option")).toHaveCount(1);
  await expect(options.getByRole("option").first()).toHaveAttribute(
    "aria-label",
    "Threads, 7 rows"
  );
  await search.fill("");

  for (const [name, count, kinds] of [
    ["Approval", 2, [["approval", 2]]],
    [
      "Threads",
      7,
      [
        ["comment", 2],
        ["message", 1],
        ["agent", 4],
      ],
    ],
  ] as const) {
    await options.getByRole("option", { name: new RegExp(`^${name}, `) }).click();
    await expect(rows).toHaveCount(count);
    for (const [kind, kindCount] of kinds) {
      await expect(rows.locator(`[data-inbox-kind="${kind}"]`)).toHaveCount(kindCount);
    }
    await options.getByRole("option", { name: new RegExp(`^${name}, `) }).click();
    await expect(rows).toHaveCount(scene.listed);
  }

  await options.getByRole("option", { name: /^Approval, / }).click();
  await options.getByRole("option", { name: /^Threads, / }).click();
  await expect(rows).toHaveCount(9);
  await expect(page).toHaveURL(/type=approval%2Creply/);
  await page.reload();
  await expect(rows).toHaveCount(9);
  await expect(page.getByRole("button", { name: "Remove Type: Approval filter" })).toHaveCount(1);
  await expect(page.getByRole("button", { name: "Remove Type: Threads filter" })).toHaveCount(1);
});

const LONG_LOGIN = "maximiliana-featherstonehaugh-cholmondeley-worthington-smythe";

const deletedRoot = stubbed(async () => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mirror replay" });
  const root = await createComment(
    issue.key,
    { body: "The mirror replay note, soon withdrawn." },
    { login: LONG_LOGIN }
  );
  await createComment(issue.key, { body: "Which mirror?", reply_to: root.id });
  await createComment(
    issue.key,
    { body: "The nightly one.", reply_to: root.id },
    { login: LONG_LOGIN }
  );
  await deleteComment(root.id, { login: LONG_LOGIN });
  return { row: replyRowId(root.id) };
});

deletedRoot(
  "below 1280 px a deleted root's line ends in an ellipsis inside the row's title, however long the deleting name @phone",
  async ({ page, scene }) => {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto("/");
    const line = page.locator(`[data-inbox-row="${scene.row}"] a [data-post-deleted]`);
    await expect(line).toContainText(LONG_LOGIN);
    const cut = await line.evaluate((element) => {
      const link = element.closest("a");
      if (link === null) throw new Error("the deleted line stands in no link");
      const flex = /^(inline-)?flex$/.test(getComputedStyle(link).display);
      const cutter = flex ? element : link;
      return {
        coarse: matchMedia("(any-pointer: coarse)").matches,
        ellipsis: getComputedStyle(cutter).textOverflow === "ellipsis",
        flex,
        overflows: cutter.scrollWidth > cutter.clientWidth,
        text: element.textContent,
        title: cutter.getAttribute("title"),
      };
    });
    expect(cut.flex, "the title's link is a flex box exactly where a pointer is coarse").toBe(
      cut.coarse
    );
    expect(cut.overflows, "the deleted line runs past its box").toBe(true);
    expect(cut.ellipsis, "the deleted line ends in an ellipsis").toBe(true);
    expect(cut.title).toBe(cut.text);
    const reading = await page.evaluate(measureLayout, { column: false });
    expect(
      reading.breaches.filter(
        (breach) => breach.kind === "clipped" && breach.text.includes("Deleted by")
      )
    ).toEqual([]);
  }
);
