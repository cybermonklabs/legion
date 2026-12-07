/** @stack stub
 *  The Inbox's thread rows (INFRA-450): the Reply and Agent rows that stand in the one list
 *  beside the reader's open asks and approvals, and what the Type filter makes of them.
 *
 *  Each row reads what the page draws over one fixed list, so each runs against a recording
 *  rather than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 *  One row of this family stays in `inbox-threads.e2e.ts`, with its reason written there.
 *
 *  Three seeds, because the first row counts a whole Inbox of its own and the last reads one
 *  thread whose root its author deleted.
 *
 *  Everything here is made up: this repository is public, so nothing names a real person, host or
 *  project.
 */
import { expect } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";

import { openAgents, setLiveSessions } from "./agents";
import { createAsk, createComment, createIssue, createProject, deleteComment } from "./api";
import { setPendingCredentialRequests } from "./fake-broker-helpers";
import { control, openFilterPanel } from "./filters";
import {
  agentRowId,
  asSession,
  compactInboxLink,
  expectSidebarInboxCount,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  seedMessageThread,
  seedTwelve,
  THREAD_SESSION,
} from "./inbox-threads";
import { openField } from "./inbox-view";
import { measureLayout } from "./layout-measure";
import { stubbed } from "./stub/stub-test";

// ---------------------------------------------------------------------------
// A1: the old Replies link, and the one Inbox count.
// ---------------------------------------------------------------------------

/** Two open asks waiting on the reader, one credential request, and three unread threads: the
 *  Inbox count is the sum of exactly those. */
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

repliesList(
  "the old Replies address opens the Inbox on its Reply rows, under one Inbox count @pr",
  async ({ page, scene }) => {
    await page.goto("/replies");

    // The address is the Inbox narrowed to its Reply rows, and the filter says so in a token.
    // It is read parameter by parameter rather than whole: the reading pane writes its own
    // selection into the same address the moment it picks a row (`?item=reply:<thread id>`, which
    // A7 requires it to hold), so an assertion anchored at the end of the query string is a race
    // between the redirect and the pane.
    await expect(page).toHaveURL(
      (url) => url.pathname === "/" && url.searchParams.get("type") === "reply"
    );
    await expect(
      control(page, CONTROL.chip).and(
        page.getByRole("button", { name: "Remove Type: Reply filter" })
      )
    ).toHaveCount(1);
    const rows = page.locator("[data-inbox-row]");
    await expect(rows).toHaveCount(2);
    await expect(page.locator(`[data-inbox-row="${replyRowId(scene.comment)}"]`)).toBeVisible();
    await expect(page.locator(`[data-inbox-row="${replyRowId(scene.message)}"]`)).toBeVisible();

    // The sidebar has no Replies entry at all, and its Inbox entry carries the one count: two
    // asks, one credential request and three unread threads.
    const navigation = page.getByRole("navigation", { name: "Navigation" });
    await expect(navigation.getByRole("link", { name: /Replies/ })).toHaveCount(0);
    await expectSidebarInboxCount(page, scene.counted);

    // Below 1280 px the same number is the compact header's one Inbox link - on a page that is
    // not the Inbox, where the header draws the count as a link to it rather than as plain text.
    await page.setViewportSize({ height: 900, width: 1024 });
    await page.goto("/agents");
    await expect(page.getByRole("heading", { name: "Agents" })).toBeVisible();
    await expect(compactInboxLink(page)).toHaveCount(1);
    await expect(compactInboxLink(page)).toHaveText(`Inbox ${scene.counted}`);
  }
);

// ---------------------------------------------------------------------------
// A2: one list of twelve rows, and the Type filter over it.
// ---------------------------------------------------------------------------

const test = stubbed(seedTwelve);

test("the Type filter counts and narrows the one list of asks, approvals, replies and agent messages @pr", async ({
  page,
  scene,
}) => {
  await page.goto("/");
  const rows = page.locator("[data-inbox-row]");
  await expect(rows).toHaveCount(12);

  // Every thread row is unread: a bold title and a dot of its own.
  const unread = page.locator("[data-inbox-row] [aria-label='Unread']");
  await expect(unread).toHaveCount(7);
  const threadTitle = page
    .locator(`[data-inbox-row="${replyRowId(scene.askThread)}"] a[data-inbox-owner]`)
    .first();
  await expect(threadTitle).toHaveClass(/font-semibold/);

  // The Send the session took as a turn of its live conversation is no row of the Inbox.
  await expect(page.locator(`[data-inbox-row="${agentRowId(scene.accepted)}"]`)).toHaveCount(0);

  // The Type field counts every kind under the other four filters: the two question shapes
  // add to the three asks, and the threads are counted as what they are.
  const options = await openField(page, "type");
  const counted = async (name: string): Promise<number> => {
    const label = await options
      .getByRole("option", { name: new RegExp(`^${name}, `) })
      .getAttribute("aria-label");
    return Number((label ?? "").replace(`${name}, `, "").replace(" rows", ""));
  };
  expect((await counted("Question")) + (await counted("Decision"))).toBe(3);
  expect(await counted("Approval")).toBe(2);
  expect(await counted("Reply")).toBe(4);
  expect(await counted("Agent message")).toBe(3);

  // The search box narrows the values the popover lists.
  const search = page.getByRole("combobox", { name: "Search type" });
  await search.fill("rep");
  await expect(options.getByRole("option")).toHaveCount(1);
  await expect(options.getByRole("option").first()).toHaveAttribute("aria-label", "Reply, 4 rows");
  await search.fill("");

  // Each value alone lists only its own rows.
  for (const [value, name, count] of [
    ["approval", "Approval", 2],
    ["reply", "Reply", 4],
    ["agent", "Agent message", 3],
  ] as const) {
    await options.getByRole("option", { name: new RegExp(`^${name}, `) }).click();
    await expect(rows).toHaveCount(count);
    await expect(page.locator(`[data-inbox-row] [data-inbox-kind="${value}"]`)).toHaveCount(count);
    await options.getByRole("option", { name: new RegExp(`^${name}, `) }).click();
    await expect(rows).toHaveCount(scene.listed);
  }

  // Two values together are the union, and a reload keeps what the reader chose.
  await options.getByRole("option", { name: /^Approval, / }).click();
  await options.getByRole("option", { name: /^Reply, / }).click();
  await expect(rows).toHaveCount(6);
  await expect(page).toHaveURL(/type=approval%2Creply/);
  await page.reload();
  await expect(rows).toHaveCount(6);
  await expect(page.getByRole("button", { name: "Remove Type: Approval filter" })).toHaveCount(1);
  await expect(page.getByRole("button", { name: "Remove Type: Reply filter" })).toHaveCount(1);
});

// The recording answers each read and view of the row's three loads; the row names nothing of the
// seeding, so it binds the fixture under a name that says why it is here.
test("the drawer's own bar filters the drawer alone, and the Inbox page keeps its list @pr", async ({
  page,
  scene: _recording,
}) => {
  // The Inbox page, narrowed to its Reply rows: the list the drawer must not touch.
  await page.goto("/?type=reply");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(4);

  // The drawer is offered on every page but the Inbox itself, so the reader opens it with `i`
  // from a page of its own.
  await openAgents(page);
  await page.keyboard.press("i");
  const drawer = page.getByTestId("inbox-drawer");
  await expect(drawer).toBeVisible();
  const drawerRows = drawer.locator("[data-inbox-row]");
  await expect(drawerRows).toHaveCount(12);

  // The drawer's row has one filter trigger, and the panel it opens is portalled to the body.
  await openFilterPanel(page, drawer);
  await page.getByRole("button", { name: "Filter by type" }).click();
  const options = page.getByRole("listbox", { name: "Type options" });
  await options.getByRole("option", { name: /^Agent message, / }).click();
  await expect(drawerRows).toHaveCount(3);
  // The drawer's pick is its own: the address under it never moved.
  await expect(page).toHaveURL(/\/agents$/);

  await page.keyboard.press("Escape");
  await drawer.getByRole("button", { name: "Close" }).click();
  await expect(drawer).toHaveCount(0);
  await page.goto("/?type=reply");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(4);
  await expect(page.getByRole("button", { name: "Remove Type: Agent message filter" })).toHaveCount(
    0
  );
});

// ---------------------------------------------------------------------------
// A deleted root, deleted by a person whose name alone is wider than a phone.
// ---------------------------------------------------------------------------

/** A person whose login has no cap a phone's row can hold. The deleted line names the deleting
 *  actor by its label, which for a person is the login itself, whole. */
const LONG_LOGIN = "maximiliana-featherstonehaugh-cholmondeley-worthington-smythe";

/** A thread the reader wrote in, rooted on that person's note, which they then deleted. */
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
  "below 1280 px a deleted root's line ends in an ellipsis inside the row's title, however long the deleting name @phone @pr",
  async ({ page, scene }) => {
    // Below 1280 px with touch on, the title's link is an `inline-flex` touch target, so the
    // deleted line is a flex item of it, which the link's own ellipsis does not reach: the line
    // cuts itself. With a mouse the link keeps the display its own classes give it, and its own
    // ellipsis cuts the line, drawn inline as its text.
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto("/");
    const line = page.locator(`[data-inbox-row="${scene.row}"] a [data-post-deleted]`);
    await expect(line).toContainText(LONG_LOGIN);
    const cut = await line.evaluate((element) => {
      const link = element.closest("a");
      if (link === null) throw new Error("the deleted line stands in no link");
      // The floor's `inline-flex`, which the row's flex line blockifies to `flex`.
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
    // The name is long enough to be cut, and it is cut inside the title, with its whole text as
    // the title of what cuts it.
    expect(cut.overflows, "the deleted line runs past its box").toBe(true);
    expect(cut.ellipsis, "the deleted line ends in an ellipsis").toBe(true);
    expect(cut.title).toBe(cut.text);
    // And the layout rule's own instrument finds nothing of it cut bare. A breach names its
    // element's text cut to 80 characters, so it is found by the line's opening words.
    const reading = await page.evaluate(measureLayout);
    expect(
      reading.breaches.filter(
        (breach) => breach.kind === "clipped" && breach.text.includes("Deleted by")
      )
    ).toEqual([]);
  }
);
