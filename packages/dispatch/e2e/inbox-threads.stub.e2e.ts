/** @stack stub
 *  The Inbox's thread rows: the Reply and Agent rows that stand in the one list
 *  beside the reader's open asks and approvals, and what the Type filter makes of them.
 *
 *  Each row reads what the page draws over one fixed list, stated as a world that the fixtures'
 *  endpoints answer (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). Two rows of this
 *  family stayed in `inbox-threads.e2e.ts`, each with its reason written there.
 *
 *  Three worlds, because the first row counts a whole Inbox of its own, the second reads every
 *  kind of row the Type filter sorts, and the last reads one thread whose root its author deleted.
 *
 *  Everything here is made up: this repository is public, so nothing names a real person, host or
 *  project.
 */
import { expect } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";

import { control } from "./filters";
import {
  agentRowId,
  compactInboxLink,
  expectSidebarInboxCount,
  holdReadMarks,
  replyRowId,
  sessionActor,
  THREAD_SESSION,
} from "./inbox-threads";
import { openField } from "./inbox-view";
import { measureLayout } from "./layout-measure";
import { agentEndpoints } from "./stub/fixtures/endpoints/agents";
import { credentialEndpoints } from "./stub/fixtures/endpoints/credentials";
import { documentEndpoints } from "./stub/fixtures/endpoints/documents";
import { shellEndpoints } from "./stub/fixtures/endpoints/shell";
import { threadEndpoints } from "./stub/fixtures/endpoints/threads";
import { fixtured } from "./stub/fixtures/fixtured";
import {
  agentSession,
  agentThread,
  askThread,
  issue,
  postThread,
  project,
} from "./stub/fixtures/world";

const COMMENT_ROOT = "019a2c03-0000-7000-8000-000000000001";
const MESSAGE_ROOT = "019a2c03-0000-7000-8000-000000000002";
const alice = { id: "alice", kind: "user" };

function core(number: number, title: string) {
  return { ...issue({ assignee: "alice", key: `CORE-${number}`, title }), project: "CORE" };
}

const repliesList = fixtured(
  [...shellEndpoints, ...threadEndpoints, ...agentEndpoints, ...credentialEndpoints],
  {
    agentSessions: [agentSession(THREAD_SESSION)],
    agentThreads: [
      agentThread({
        at: "2026-01-01T00:00:30.000Z",
        body: "What is the rollout status?",
        id: "019a2c03-0000-7000-8000-000000000003",
        readThrough: 0,
        replies: [{ body: "Green.", id: "019a2c03-0000-7000-8000-000000000031" }],
        session: THREAD_SESSION.session_id,
      }),
    ],
    credentialRequests: [
      {
        approve_url: "https://secrets.internal.example/approve/record-alice",
        dispatch_scopes: null,
        identifiers: ["LEDGER_API_KEY"],
        kind: "agent_secret",
        reason: "",
        record_id: "record-alice",
        requested_at: "2026-01-01T00:00:05.000Z",
        session: { enrollment: null, request: null },
      },
    ],
    posts: [
      postThread({
        at: "2026-01-01T00:00:10.000Z",
        author: alice,
        body: "Please fix the flaky clock test.",
        id: COMMENT_ROOT,
        issue: core(3, "Audit clock"),
        kind: "comment",
        readThrough: 0,
        replies: [
          {
            author: sessionActor(),
            body: "Done: the clock test is green.",
            id: "019a2c03-0000-7000-8000-000000000011",
          },
        ],
      }),
      postThread({
        at: "2026-01-01T00:00:20.000Z",
        author: alice,
        body: "Where is the nightly build?",
        id: MESSAGE_ROOT,
        issue: core(4, "Build status"),
        kind: "message",
        readThrough: 0,
        replies: [
          {
            author: sessionActor(),
            body: "On the mirror, replaying.",
            id: "019a2c03-0000-7000-8000-000000000021",
          },
        ],
      }),
    ],
    projects: [project({ key: "CORE", name: "Core" })],
    threads: ["Ledger rollout", "Mirror retries"].map((title, at) =>
      askThread({
        at: `2026-01-01T00:00:0${at}.000Z`,
        author: sessionActor(),
        id: `019a2c03-0000-7000-8000-00000000010${at}`,
        issue: core(at + 1, title),
        question: `${title}: ship tonight?`,
        readThrough: 0,
        replies: [],
        replyIds: [],
      })
    ),
  }
);
const counted = 6;

repliesList(
  "the old Replies address opens the Inbox on its Reply rows, under one Inbox count",
  async ({ page }) => {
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
    await expect(page.locator(`[data-inbox-row="${replyRowId(COMMENT_ROOT)}"]`)).toBeVisible();
    await expect(page.locator(`[data-inbox-row="${replyRowId(MESSAGE_ROOT)}"]`)).toBeVisible();
    await expect(rows.locator('[data-inbox-kind="agent"]')).toHaveCount(1);

    const navigation = page.getByRole("navigation", { name: "Navigation" });
    await expect(navigation.getByRole("link", { name: /Replies/ })).toHaveCount(0);
    await expectSidebarInboxCount(page, counted);

    await page.setViewportSize({ height: 900, width: 1024 });
    await page.goto("/agents");
    await expect(page.getByRole("heading", { name: "Agents" })).toBeVisible();
    await expect(compactInboxLink(page)).toHaveCount(1);
    await expect(compactInboxLink(page)).toHaveText(`Inbox ${counted}`);
  }
);

const ASK_THREAD = "019a2c04-0000-7000-8000-000000000009";
const NEWEST_AGENT = "019a2c04-0000-7000-8000-000000000054";
const session = sessionActor();
const listed = 13;

function at(seconds: number): string {
  return new Date(Date.parse("2026-01-01T00:00:00.000Z") + seconds * 1000).toISOString();
}

function document(number: number, title: string) {
  return {
    ...core(number, title),
    document: { id: `019a2c04-0000-7000-8000-0000000000d${number}`, text: `How ${title} works.` },
  };
}

const typeFilter = fixtured(
  [...shellEndpoints, ...threadEndpoints, ...agentEndpoints, ...documentEndpoints],
  {
    agentSessions: [agentSession(THREAD_SESSION)],
    agentThreads: (
      [
        ["What is the rollout status?", "Green."],
        ["Stand by for the rollout.", "Standing by."],
        ["Hold the mirror.", "Holding."],
        ["Take the next shard.", "Took it."],
      ] as const
    ).map(([body, reply], place) =>
      agentThread({
        at: at(50 + place * 10),
        body,
        id: `019a2c04-0000-7000-8000-00000000005${place + 1}`,
        readThrough: 0,
        replies: [{ body: reply, id: `019a2c04-0000-7000-8000-0000000005${place + 1}1` }],
        session: session.id,
      })
    ),
    posts: (
      [
        {
          body: "Please fix the flaky clock test.",
          kind: "comment",
          number: 6,
          reply: "Done: the clock test is green.",
          title: "Audit clock",
        },
        {
          body: "The lease renews twice an hour.",
          kind: "comment",
          number: 7,
          reply: "It renews once an hour now.",
          title: "Lease renewal",
        },
        {
          body: "Where is the nightly build?",
          kind: "message",
          number: 8,
          reply: "On the mirror.",
          title: "Build status",
        },
      ] as const
    ).map(({ body, kind, number, reply, title }) =>
      postThread({
        at: at(number * 10 - 50),
        author: alice,
        body,
        id: `019a2c04-0000-7000-8000-00000000000${number}`,
        issue: core(number, title),
        kind,
        readThrough: 0,
        replies: [
          { author: session, body: reply, id: `019a2c04-0000-7000-8000-0000000000${number}1` },
        ],
      })
    ),
    projects: [project({ key: "CORE", name: "Core" })],
    threads: [
      ...["Lease handover", "Retry budget", "Rollout order"].map((title, place) =>
        askThread({
          at: at(place + 1),
          author: session,
          id: `019a2c04-0000-7000-8000-00000000000${place + 1}`,
          issue: core(place + 1, title),
          question: `${title}: what is the rule?`,
          readThrough: 0,
          replies: [],
          replyIds: [],
        })
      ),
      ...["Mirror runbook", "Clock drift"].map((title, place) =>
        askThread({
          approval: { summary: `The ${title} draft.` },
          at: at(place + 4),
          author: session,
          id: `019a2c04-0000-7000-8000-00000000000${place + 4}`,
          issue: document(place + 4, title),
          readThrough: 0,
          replies: [],
          replyIds: [],
        })
      ),
      askThread({
        answer: { by: "alice", selected: ["Ship"] },
        at: at(40),
        author: session,
        id: ASK_THREAD,
        issue: { ...core(9, "Window size"), assignee: "bob" },
        options: ["Ship", "Hold"],
        question: "Which window does the mirror replay?",
        readThrough: 0,
        replies: ["Replaying the last hour now."],
        replyIds: ["019a2c04-0000-7000-8000-000000000091"],
      }),
    ],
  }
);

typeFilter(
  "the Type filter counts and narrows the one list of asks, approvals, replies and agent messages",
  async ({ page }) => {
    await holdReadMarks(page);
    await page.goto("/");
    const rows = page.locator("[data-inbox-row]");
    await expect(rows).toHaveCount(listed);

    const unread = page.locator("[data-inbox-row] [aria-label='Unread']");
    await expect(unread).toHaveCount(8);
    const threadTitle = page
      .locator(`[data-inbox-row="${replyRowId(ASK_THREAD)}"] a[data-inbox-owner]`)
      .first();
    await expect(threadTitle).toHaveClass(/font-semibold/);

    await expect(page.locator(`[data-inbox-row="${agentRowId(NEWEST_AGENT)}"]`)).toHaveCount(1);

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
      await expect(rows).toHaveCount(listed);
    }

    await options.getByRole("option", { name: /^Approval, / }).click();
    await options.getByRole("option", { name: /^Threads, / }).click();
    await expect(rows).toHaveCount(9);
    await expect(page).toHaveURL(/type=approval%2Creply/);
    await page.reload();
    await expect(rows).toHaveCount(9);
    await expect(page.getByRole("button", { name: "Remove Type: Approval filter" })).toHaveCount(1);
    await expect(page.getByRole("button", { name: "Remove Type: Threads filter" })).toHaveCount(1);
  }
);

const LONG_LOGIN = "maximiliana-featherstonehaugh-cholmondeley-worthington-smythe";

const DELETED_ROOT = "019a2c02-0000-7000-8000-000000000001";
const longLogin = { id: LONG_LOGIN, kind: "user" };

const deletedRoot = fixtured(shellEndpoints, {
  posts: [
    postThread({
      at: "2026-01-01T00:00:00.000Z",
      author: longLogin,
      body: "The mirror replay note, soon withdrawn.",
      deletedBy: longLogin,
      id: DELETED_ROOT,
      issue: { ...issue({ key: "CORE-1", title: "Mirror replay" }), project: "CORE" },
      kind: "comment",
      readThrough: 1,
      replies: [
        {
          author: { id: "alice", kind: "user" },
          body: "Which mirror?",
          id: "019a2c02-0000-7000-8000-000000000011",
        },
        { author: longLogin, body: "The nightly one.", id: "019a2c02-0000-7000-8000-000000000012" },
      ],
    }),
  ],
  projects: [project({ key: "CORE", name: "Core" })],
});

deletedRoot(
  "below 1280 px a deleted root's line ends in an ellipsis inside the row's title, however long the deleting name @phone",
  async ({ page }) => {
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto("/");
    const line = page.locator(
      `[data-inbox-row="${replyRowId(DELETED_ROOT)}"] a [data-post-deleted]`
    );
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
