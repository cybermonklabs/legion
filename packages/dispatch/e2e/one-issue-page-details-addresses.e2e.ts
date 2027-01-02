/** @stack real the issue, its conversation tree, the agents' turns of its history, its pins and the
 *  reader's folds are written through the API, and the reader signs in with the new page turned on */

import { conversationItemId, pinnedItemMarker } from "../web/src/features/issue/pins";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PAGE_SIZE } from "../web/src/features/issue-page/show-more-fixture";
import {
  baseUrl,
  createComment,
  createIssue,
  createProject,
  getIssueEvents,
  getMyState,
  putIssueState,
  userHeaders,
} from "./api";
import { nextFrames } from "./frames";
import { historyScrollTop } from "./history-scroll";
import { closeDetails, gotoIssue, issueRead, marginShell, openDetails } from "./issue-page";
import { DESKTOP, focusThePage } from "./issue-page-g";
import { focusInside } from "./issue-page-i";
import {
  daemonOf,
  historyEntries,
  historyHeading,
  historyItem,
  historyPanel,
  seededHistoryEntry,
  whollyInHistoryView,
} from "./issue-page-m";
import { withDetailsShut, withIssuePage } from "./issue-page-option";
import { setCreatedAt, setEventCreatedAt } from "./seed";
import { navigateInApp } from "./sends";
import { expect, type Locator, type Page, test } from "./test";

declare global {
  interface Window {
    __stayed?: true;
  }
}

test.use({ conversation: "rule" });

const asDaemon = daemonOf("CORE");

const attentionSession = {
  actor: { id: "e2e-attention", kind: "session" as const },
  as: "agent" as const,
};

async function treeComment(key: string, body: string, login: string): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body, under: `dispatch://${key}` }),
    headers: { ...(await userHeaders(login)), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `a comment in ${key}'s tree: ${await response.clone().text()}`).toBe(true);
  const made: unknown = await response.json();
  if (typeof made !== "object" || made === null || !("id" in made) || typeof made.id !== "string") {
    throw new Error(`the comment in ${key}'s tree came back with no id`);
  }
  return made.id;
}

function treeRow(page: Page, id: string): Locator {
  return page.getByTestId("tree-tab").locator(`[data-tree-row="comment/${id}"]`);
}

function collaboratorsControl(page: Page): Locator {
  return marginShell(page).locator('[data-details-row="collaborators"] button').first();
}

function threadsPane(page: Page): Locator {
  return page.locator("#issue-threads-panel [data-testid='inbox-pane']");
}

async function detailsStandStill(page: Page, after: string): Promise<void> {
  await expect
    .poll(
      async () => {
        const at = await historyScrollTop(page);
        await nextFrames(page);
        return (await historyScrollTop(page)) - at;
      },
      { message: `Details' box kept scrolling after ${after}` }
    )
    .toBe(0);
}

async function seedAgentsThread(): Promise<{
  comment: string;
  key: string;
  message: string;
  messageAt: string;
  newest: { readonly created_at: string; readonly id: string };
}> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "The history's addresses" });
  const comment = await treeComment(issue.key, "A person's comment, a row of the tree.", "alice");
  for (let index = 0; index < 12; index += 1) {
    await createComment(issue.key, { body: `An agent's earlier note ${index}.` }, asDaemon);
  }
  const message = await createComment(
    issue.key,
    { body: "The agents' turn an address names." },
    asDaemon
  );
  let newest = await createComment(issue.key, { body: "An agent's later note 0." }, asDaemon);
  for (let index = 1; index < 12; index += 1) {
    newest = await createComment(issue.key, { body: `An agent's later note ${index}.` }, asDaemon);
  }
  const created = (await getIssueEvents(issue.key, { limit: 200 })).find(
    (event) => event.type === "comment.created" && event.payload.id === message.id
  );
  if (created === undefined) throw new Error(`${issue.key} recorded no event of ${message.id}`);
  const yesterday = new Date(Date.now() - 24 * 60 * 60 * 1_000).toISOString();
  await Promise.all([
    setCreatedAt("comments", message.id, yesterday),
    setEventCreatedAt(created.id, yesterday),
  ]);
  return { comment, key: issue.key, message: message.id, messageAt: yesterday, newest };
}

// SLOW(>=2s): twenty-five agents' turns seeded, then many loads and in-app moves between Details' addresses.
test("t v and t o open Details at the history and at the collaborators from the tree, and an agents' turn's address marks it", async ({
  context,
  page,
}) => {
  test.setTimeout(120_000);
  const seeded = await seedAgentsThread();
  await withIssuePage(context, "alice");
  await withDetailsShut(context, "alice");
  await page.setViewportSize(DESKTOP);
  await gotoIssue(page, `/issues/${seeded.key}/conversation`);
  await expect(treeRow(page, seeded.comment)).toBeVisible();
  await expect(marginShell(page)).toBeHidden();

  await focusThePage(page);
  await page.keyboard.press("t");
  await page.keyboard.press("v");
  await expect(page, "t v did not open the history").toHaveURL(
    new RegExp(`/issues/${seeded.key}/activity$`)
  );
  await expect(marginShell(page)).toBeVisible();
  await expect
    .poll(() => focusInside(historyPanel(page)), "t v did not put the focus in the history")
    .toBe(true);
  await expect(historyHeading(page), "t v left the history's heading out of view").toBeInViewport();
  await closeDetails(page);
  await nextFrames(page);
  await expect(marginShell(page), "Details opened again at /activity after its Close").toBeHidden();

  const people = marginShell(page).locator("#issue-property-group-people h2 button");
  const collaborators = collaboratorsControl(page);
  await openDetails(page);
  await expect(people).toHaveAttribute("aria-expanded", "true");
  await people.click();
  await expect(people).toHaveAttribute("aria-expanded", "false");
  await page.reload();
  await issueRead(page);
  await openDetails(page);
  await expect(people, "a reload opened People the reader closed").toHaveAttribute(
    "aria-expanded",
    "false"
  );

  await gotoIssue(page, `/issues/${seeded.key}/collaborators`);
  await expect(people, "/collaborators left People closed").toHaveAttribute(
    "aria-expanded",
    "true"
  );
  await expect(collaborators).toHaveAttribute("aria-expanded", "true");
  await expect(
    collaborators,
    "/collaborators did not focus the Collaborators control"
  ).toBeFocused();

  await people.click();
  await expect(people).toHaveAttribute("aria-expanded", "false");
  await closeDetails(page);
  await gotoIssue(page, `/issues/${seeded.key}/conversation`);
  await expect(treeRow(page, seeded.comment)).toBeVisible();
  await expect(marginShell(page)).toBeHidden();
  await focusThePage(page);
  await page.keyboard.press("t");
  await page.keyboard.press("o");
  await expect(page, "t o did not open the collaborators").toHaveURL(
    new RegExp(`/issues/${seeded.key}/collaborators$`)
  );
  await expect(marginShell(page), "t o shut Details again").toBeVisible();
  await expect(people, "t o left People closed").toHaveAttribute("aria-expanded", "true");
  await expect(collaborators).toHaveAttribute("aria-expanded", "true");
  await expect(collaborators, "t o did not focus the Collaborators control").toBeFocused();

  await focusThePage(page);
  await page.keyboard.press("?");
  const keys = page.getByRole("dialog", { name: "Keyboard shortcuts" });
  await expect(keys).toBeVisible();
  await expect(keys).toContainText(CONTROL_LABELS.open_history);
  await expect(keys).toContainText(CONTROL_LABELS.open_collaborators);
  await page.keyboard.press("Escape");
  await expect(keys).toBeHidden();

  const dismissed = (await getMyState("alice"))[seeded.key]?.dismissed ?? [];
  await putIssueState(seeded.key, {
    dismissed: [...dismissed, pinnedItemMarker(conversationItemId("comment", seeded.message))],
  });

  await gotoIssue(page, `/issues/${seeded.key}/messages/${seeded.message}`);
  await expect(marginShell(page), "the turn's address did not open Details").toBeVisible();
  const turn = historyItem(page, seeded.message);
  await expect(turn, "the turn's address did not mark it").toHaveAttribute("aria-current", "true");
  await expect(turn, "the turn's address left it off screen").toBeInViewport();
  await seededHistoryEntry(page, turn, seeded.messageAt);
  const place = await historyEntries(page).evaluateAll(
    (entries, id) =>
      entries.findIndex((entry) => entry.querySelector(`[data-history-item="${id}"]`) !== null),
    seeded.message
  );
  expect(
    place,
    `the turn is entry ${place} of the history, among its first ${PAGE_SIZE}, so the row proves nothing`
  ).toBeGreaterThanOrEqual(PAGE_SIZE);

  const pinned = marginShell(page)
    .getByTestId("issue-pins")
    .locator(`[data-pin="${conversationItemId("comment", seeded.message)}"]`)
    .getByRole("link");
  await expect(pinned, "Pinned does not link the turn's address").toHaveAttribute(
    "href",
    `/issues/${seeded.key}/comments/${seeded.message}`
  );
  await pinned.scrollIntoViewIfNeeded();
  await detailsStandStill(page, "the scroll to Pinned");
  await expect(
    turn,
    "the scroll to Pinned left the turn on screen, so the row proves nothing"
  ).not.toBeInViewport();
  await pinned.click();
  await expect(turn, "Pinned's link to the turn did not bring it on screen again").toBeInViewport();
  await expect(turn).toHaveAttribute("aria-current", "true");
  await expect(marginShell(page)).toBeVisible();
  await closeDetails(page);
  await nextFrames(page);
  await expect(marginShell(page), "Details opened again after the reader closed it").toBeHidden();

  const personReply = await createComment(
    seeded.key,
    { body: "A person answers in the daemon's thread.", reply_to: seeded.message },
    { login: "bob" }
  );
  await gotoIssue(page, `/issues/${seeded.key}/messages/${personReply.id}`);
  await expect(
    marginShell(page),
    "the address of a person's reply in the daemon's thread did not open Details"
  ).toBeVisible();
  const reply = historyItem(page, personReply.id);
  await expect(reply, "the person's reply's address did not mark it").toHaveAttribute(
    "aria-current",
    "true"
  );
  await expect(reply).toBeInViewport();
  await closeDetails(page);
  await nextFrames(page);
  await expect(
    marginShell(page),
    "Details opened again at the person's reply after the reader closed it"
  ).toBeHidden();

  const note = await createComment(
    seeded.key,
    { body: "A note to the issue's people from an agent." },
    attentionSession
  );
  const betweenAgents = await createComment(
    seeded.key,
    {
      body: "Reviewer, the second task waits on you.",
      delivery: "btw",
      mentions: [{ target: "role:reviewer" }],
    },
    attentionSession
  );
  for (const [id, what] of [
    [note.id, "an agent's note to the issue's people"],
    [betweenAgents.id, "a post between agents"],
  ] as const) {
    await gotoIssue(page, `/issues/${seeded.key}/messages/${id}`);
    await expect(marginShell(page), `the address of ${what} did not open Details`).toBeVisible();
    await expect(threadsPane(page), `the address of ${what} opened Threads`).toBeHidden();
    const agentsTurn = historyItem(page, id);
    await expect(agentsTurn, `the address of ${what} did not mark it`).toHaveAttribute(
      "aria-current",
      "true"
    );
    await expect(agentsTurn).toBeInViewport();
    await closeDetails(page);
    await nextFrames(page);
    await expect(
      marginShell(page),
      `Details opened again at ${what} after the reader closed it`
    ).toBeHidden();
  }

  await gotoIssue(page, `/issues/${seeded.key}/conversation`);
  await expect(treeRow(page, seeded.comment)).toBeVisible();
  await focusThePage(page);
  await page.keyboard.press("t");
  await page.keyboard.press("v");
  await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/activity$`));
  await seededHistoryEntry(page, historyItem(page, seeded.newest.id), seeded.newest.created_at);
  await expect(historyPanel(page).getByText("An agent's later note 11.")).toBeVisible();
  await closeDetails(page);
  await page.evaluate(() => document.documentElement.setAttribute("data-loaded-once", "yes"));
  const arrived = await createComment(
    seeded.key,
    { body: "A turn that arrived while the log was held." },
    asDaemon
  );
  const citing = await treeComment(
    seeded.key,
    `Read dispatch://${seeded.key}/message/${arrived.id} first.`,
    "bob"
  );
  const link = treeRow(page, citing).locator(`a[href$="/messages/${arrived.id}"]`);
  await expect(link).toBeVisible();
  const address = new URL((await link.getAttribute("href")) ?? "", page.url()).pathname;
  await navigateInApp(page, address);
  await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/messages/${arrived.id}$`));
  const arrival = historyItem(page, arrived.id);
  await expect(arrival, "the arrived turn's address did not mark it").toHaveAttribute(
    "aria-current",
    "true"
  );
  await expect(arrival).toBeInViewport();
  await expect(page.locator("html"), "reaching the address reloaded the page").toHaveAttribute(
    "data-loaded-once",
    "yes"
  );

  await page.evaluate(() => {
    const log: string[] = [];
    (window as unknown as { __probe: string[] }).__probe = log;
    const t0 = performance.now();
    const at = () => Math.round(performance.now() - t0);
    const name = (node: EventTarget | null) => {
      if (!(node instanceof Element)) return String(node);
      const row = node.closest("[data-tree-row]")?.getAttribute("data-tree-row") ?? "";
      return `${node.tagName}.${node.className.toString().slice(0, 40)} row=${row} connected=${node.isConnected} href=${node.getAttribute("href") ?? ""}`;
    };
    const rows = (label: string) => {
      const tree = document.querySelector('[role="tree"]');
      const all = tree === null ? [] : [...tree.querySelectorAll("[data-tree-row]")].map((row) => {
        const box = row.getBoundingClientRect();
        const active = document.activeElement;
        return `${(row.getAttribute("data-tree-row") ?? "").slice(0, 16)} k=${row.getAttribute("data-tree-kind") ?? ""} t=${Math.round(box.top)} h=${Math.round(box.height)} md=${row.querySelectorAll(".dispatch-markdown").length} a=${row.querySelectorAll("a").length} f=${active !== null && row.contains(active) ? 1 : 0} kids=${row.childElementCount}`;
      });
      const blank = document.querySelector("[data-tree-blank]")?.getBoundingClientRect();
      log.push(`${at()} ROWS ${label} blank=${blank ? `${Math.round(blank.top)}/${Math.round(blank.height)}` : "none"} :: ${all.join(" | ")}`);
    };
    document.addEventListener("pointerdown", () => rows("pointerdown"), true);
    document.addEventListener("pointerup", () => rows("pointerup"), true);
    document.addEventListener("focusin", (event) => {
      if (!(event.target instanceof Element) || event.target.closest('[role="tree"]') === null) return;
      rows("focusin");
      requestAnimationFrame(() => rows("focusin+1f"));
    }, true);
    const treeNow = document.querySelector('[role="tree"]');
    if (treeNow !== null) {
      new MutationObserver((records) => {
        for (const record of records) {
          const row = record.target instanceof Element ? record.target.closest("[data-tree-row]")?.getAttribute("data-tree-row") ?? "" : "";
          for (const node of record.addedNodes) if (node instanceof Element) log.push(`${at()} added ${node.tagName}.${node.className.toString().slice(0, 50)} in row=${row.slice(0, 16)}`);
          for (const node of record.removedNodes) if (node instanceof Element) log.push(`${at()} gone ${node.tagName}.${node.className.toString().slice(0, 50)} in row=${row.slice(0, 16)}`);
        }
      }).observe(treeNow, { childList: true, subtree: true });
    }
    let down: Element | null = null;
    for (const type of ["pointerdown", "mousedown", "pointerup", "mouseup", "click"]) {
      document.addEventListener(type, (event) => {
        const target = event.target instanceof Element ? event.target : null;
        if (type === "mousedown") down = target;
        const anchor = target?.closest("a");
        const box = anchor?.getBoundingClientRect();
        log.push(`${at()} ${type} ${name(target)} xy=${(event as MouseEvent).clientX},${(event as MouseEvent).clientY} a=${box ? `${Math.round(box.left)},${Math.round(box.top)}` : "none"} downConnected=${down?.isConnected ?? "-"} prevented=${event.defaultPrevented}`);
      }, true);
    }
    document.addEventListener("scroll", (event) => log.push(`${at()} scroll ${name(event.target)} top=${event.target instanceof Element ? Math.round(event.target.scrollTop) : Math.round(window.scrollY)}`), true);
    document.addEventListener("focusin", (event) => log.push(`${at()} focusin ${name(event.target)}`));
    const tree = document.querySelector('[role="tree"]');
    if (tree !== null) {
      new MutationObserver((records) => {
        for (const record of records) {
          for (const node of record.removedNodes) {
            if (node instanceof Element && (node.matches("a") || node.querySelector("a") !== null)) log.push(`${at()} removed ${name(node)} from ${name(record.target)}`);
          }
        }
      }).observe(tree, { childList: true, subtree: true });
    }
    for (const kind of ["pushState", "replaceState"] as const) {
      const original = history[kind].bind(history);
      history[kind] = (state: unknown, unused: string, url?: string | URL | null) => {
        log.push(`${at()} ${kind} ${String(url)}`);
        original(state, unused, url);
      };
    }
  });
  await closeDetails(page);
  const before = await link.boundingBox();
  await page.evaluate((box) => (window as unknown as { __probe: string[] }).__probe.push(`-- link click at ${JSON.stringify(box)}`), before);
  await link.click();
  await nextFrames(page);
  await new Promise((resolve) => setTimeout(resolve, 3000));
  const probe = await page.evaluate(() => (window as unknown as { __probe?: string[] }).__probe ?? ["no probe: reloaded"]);
  expect(await marginShell(page).isVisible(), `PROBE ${JSON.stringify(probe, null, 1)}`).toBe(true);
  await expect(arrival).toHaveAttribute("aria-current", "true");
  await expect(arrival).toBeInViewport();
});

async function seedCachedCollaborators(): Promise<{
  back: string;
  key: string;
  other: string;
}> {
  await createProject({ key: "CBC", name: "Cached collaborators" });
  const other = await createIssue({ project: "CBC", title: "The other issue" });
  const target = await createIssue({
    parent: other.key,
    project: "CBC",
    title: "The cached collaborators issue",
  });
  const back = await treeComment(
    other.key,
    `[Return to cached collaborators](/issues/${target.key}/collaborators)`,
    "alice"
  );
  return { back, key: target.key, other: other.key };
}

// SLOW(>=2s): cache an issue, then follow real in-app links away and back to its collaborators.
test("a cached Collaborators address followed back through a link in the other issue's tree keeps its own focus and position @webkit", async ({
  context,
  page,
}) => {
  const seeded = await seedCachedCollaborators();
  await withIssuePage(context, "alice");
  await page.setViewportSize(DESKTOP);
  await gotoIssue(page, `/issues/${seeded.key}/collaborators`);
  const collaborators = collaboratorsControl(page);
  await expect(collaborators, "the first visit did not reach Collaborators").toBeFocused();
  await nextFrames(page);
  await page.evaluate(() => {
    window.__stayed = true;
  });
  const parent = marginShell(page)
    .locator('[data-details-row="parent"]')
    .getByRole("link", { exact: true, name: seeded.other });
  await expect(parent).toHaveCount(1);
  await parent.click();
  await expect(page).toHaveURL(`/issues/${seeded.other}`);
  await expect(page.locator("[data-dashboard]")).toBeVisible();
  await page
    .getByTestId("issue-tabs")
    .getByRole("tab", { name: /^Conversation/ })
    .click();
  await expect(page).toHaveURL(`/issues/${seeded.other}/conversation`);
  const back = treeRow(page, seeded.back).locator(`a[href$="/issues/${seeded.key}/collaborators"]`);
  await expect(back, "the API-seeded return link was not drawn").toHaveCount(1);
  await expect(back).toBeVisible();
  expect(await page.evaluate(() => window.__stayed === true), "leaving B reloaded the page").toBe(
    true
  );
  await back.click();
  await expect(page).toHaveURL(`/issues/${seeded.key}/collaborators`);
  expect(await page.evaluate(() => window.__stayed === true), "returning to B lost its cache").toBe(
    true
  );
  await nextFrames(page);
  await expect(
    collaborators,
    "the cached in-app collaborators address lost its own focus"
  ).toBeFocused();
  await expect
    .poll(() => whollyInHistoryView(collaborators), {
      message: "the cached collaborators control was not wholly in Details' view",
    })
    .toBe(true);
});
