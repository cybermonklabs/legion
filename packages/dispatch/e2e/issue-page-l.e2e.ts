/** @stack real
 *  Each row writes on the new issue page and then reads its own write back: the reply or the read
 *  mark Dispatch stored, and the row the conversation tree draws from the server's reads. */
import type { Locator, Page } from "@playwright/test";

import { TREE_WORDS } from "../web/src/features/conversation-tree/tree-words";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { CONTROL_LABELS, PRESET_NAMES } from "../web/src/features/issue-page/page-words";
import { DWELL_MS } from "../web/src/features/shell/useDwell";
import {
  createComment,
  createIssue,
  createMessage,
  createProject,
  getIssueEvents,
  getMessage,
  getMyState,
  listComments,
} from "./api";
import { holdFirstRequest } from "./editor";
import { serveNextBuild, updateBanner } from "./foot-floats";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { seedReplyNesting } from "./issue-layout-seed";
import { closeDetails, gotoIssue, issuePage, openDetails, openPreset, phase } from "./issue-page";
import { DESKTOP, focusThePage, PHONE, READER } from "./issue-page-g";
import { liveUpdateTakesTheParentLink, marginSlot } from "./issue-page-h";
import { expectActivePreset, focusInside, onScreen } from "./issue-page-i";
import {
  composer,
  composerField,
  composerTarget,
  outlineEnd,
  panelEntry,
  seedFortyComments,
  seedHistoryTurns,
  seedUnreadIssue,
  sendFromComposer,
} from "./issue-page-l";
import { daemonOf, historyItem, historyPanel } from "./issue-page-m";
import { watchWrites } from "./keyed-writes";
import { commentWithBody } from "./margin-helpers";
import { spendPageClock } from "./round-trips";
import { expect, test } from "./test";
import { type ApiRequests, watchApiRequests } from "./traffic";
import { asUser } from "./users";

function conversationTree(page: Page): Locator {
  return issuePage(page).getByRole("tree", { exact: true, name: TREE_WORDS.treeLabel });
}

function treeRow(page: Page, id: string): Locator {
  return conversationTree(page).locator(`[data-tree-row="${id}"]`);
}

function treeLine(page: Page): Locator {
  return issuePage(page).locator("[data-tree-line]");
}

function focusedTreeRow(page: Page): Promise<string | null> {
  return page.evaluate(
    () => document.activeElement?.closest("[data-tree-row]")?.getAttribute("data-tree-row") ?? null
  );
}

async function openTree(page: Page, key: string): Promise<void> {
  await gotoIssue(page, presetPath(key, "conversation"));
  await expect(
    conversationTree(page),
    `${key}'s Conversation draws no conversation tree`
  ).toBeVisible();
}

async function expectTreeLanded(page: Page): Promise<void> {
  await expect
    .poll(() => focusedTreeRow(page), {
      message: "the tree opened with the focus on no row of its own",
    })
    .not.toBeNull();
}

async function openDetailsBesideTheTree(page: Page): Promise<void> {
  await focusThePage(page);
  await openDetails(page);
}

function commentRow(id: string): string {
  return `comment/${id}`;
}

// SLOW(>=2s): a thread four levels deep read at two widths, five lines opened and closed, one write
// If this test fails because it is brittle, delete it.
test("a reply is drawn under the entry it answers, and every node takes a reply @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    const stored = await listComments(seeded.key);
    const second = stored.find((comment) => comment.id === seeded.second);
    expect(second?.reply_to, "the server did not flatten the thread onto its head").toBe(
      seeded.head
    );
    expect(second?.answers, "the server kept no answered entry on the second reply").toBe(
      seeded.first
    );

    const nesting = [
      [seeded.first, seeded.head, "the reply to the thread's head is not drawn under it"],
      [
        seeded.second,
        seeded.first,
        `the reply that answers another reply is not drawn under it; the thread's head is ${seeded.head}`,
      ],
      [seeded.third, seeded.second, "the fourth level is not drawn under the reply it answers"],
    ] as const;
    for (const size of [DESKTOP, PHONE]) {
      const at = `at ${size.width}x${size.height}`;
      await page.setViewportSize({ height: size.height, width: size.width });
      await openTree(page, seeded.key);
      const head = treeRow(page, commentRow(seeded.head));
      await expect(head, `the thread's head is not drawn ${at}`).toBeVisible();
      expect(
        await head.getAttribute("data-tree-parent"),
        `the thread's head is not drawn at the top of the tree ${at}`
      ).toBeNull();
      for (const [id, parent, what] of nesting) {
        await expect(treeRow(page, commentRow(id)), `${what} ${at}`).toHaveAttribute(
          "data-tree-parent",
          commentRow(parent)
        );
      }
      await expect(
        treeRow(page, commentRow(seeded.third)),
        `the tree draws its fourth level folded away ${at}`
      ).toBeVisible();
    }

    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await openTree(page, seeded.key);
    await expectTreeLanded(page);
    for (const id of [
      commentRow(seeded.head),
      commentRow(seeded.first),
      commentRow(seeded.second),
      `ask/${seeded.answeredAsk}`,
      `ask/${seeded.resolvedAsk}`,
    ]) {
      const row = treeRow(page, id);
      await row.focus();
      await expect(row, `${id} takes no focus`).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(treeLine(page), `Enter on ${id} opens no line for a reply`).toHaveCount(1);
      await page.keyboard.press("Escape");
      await expect(treeLine(page), `Escape leaves the empty line of ${id} open`).toHaveCount(0);
    }

    const words = "A reply to the first answer.";
    const first = treeRow(page, commentRow(seeded.first));
    await first.focus();
    await page.keyboard.press("Enter");
    await expect(treeLine(page), "Enter on the first answer opens no line").toHaveCount(1);
    await page.keyboard.press("Tab");
    await page.keyboard.type(words);
    await page.keyboard.press("Escape");
    const reply = await commentWithBody(seeded.key, undefined, words);
    await expect(
      treeRow(page, commentRow(reply.id)),
      "the reply to a reply is not drawn under it"
    ).toHaveAttribute("data-tree-parent", commentRow(seeded.first));
  });
});

// SLOW(>=2s): a seeded thread and three questions, a reply written in the tree and polled until
// If this test fails because it is brittle, delete it.
test("a reply on a resolved ask is drawn under the ask", async ({ browser }) => {
  await phase(browser, seedReplyNesting, async (page, seeded) => {
    await openTree(page, seeded.key);
    await expectTreeLanded(page);
    const ask = treeRow(page, `ask/${seeded.resolvedAsk}`);
    await expect(
      ask.locator("[data-tree-closed]").first(),
      "the tree does not draw the question resolved"
    ).toHaveAttribute("data-tree-closed", "resolved");
    const level = Number((await ask.getAttribute("aria-level")) ?? "0");
    await ask.focus();
    await expect(ask, "the resolved question takes no focus").toBeFocused();
    await page.keyboard.press("Enter");
    await expect(
      treeLine(page),
      "Enter on the resolved question opens no line one level under it"
    ).toHaveAttribute("aria-level", String(level + 1));
    const words = "Still worth a word after it was resolved.";
    await page.keyboard.type(words);
    await page.keyboard.press("Escape");
    const reply = await commentWithBody(seeded.key, undefined, words);
    expect(reply, "Dispatch did not store the reply with the question's ask_id").toMatchObject({
      ask_id: seeded.resolvedAsk,
    });
    const row = treeRow(page, commentRow(reply.id));
    await expect(row, "the reply on the resolved ask is not drawn under it").toHaveAttribute(
      "data-tree-parent",
      `ask/${seeded.resolvedAsk}`
    );
    await expect(row).toContainText(words);
  });
});

async function replyToMessage(key: string, turn: string, words: string): Promise<string> {
  const read = async () =>
    ((await getMessage(key, turn)).replies ?? []).find(
      (one) => one.body === words && one.in_reply_to === turn
    )?.id;
  await expect
    .poll(read, { message: `Dispatch holds no reply "${words}" to message ${turn}` })
    .toBeDefined();
  const id = await read();
  if (id === undefined) throw new Error(`Dispatch holds no reply "${words}" to message ${turn}`);
  return id;
}

// SLOW(>=2s): Details opens its history, and the reply sent from it is read back from the server
// If this test fails because it is brittle, delete it.
test("what the reader sends from the box as a reply to a turn of the daemon's thread is drawn in the panel's history under that turn", async ({
  browser,
}) => {
  await phase(browser, seedHistoryTurns, async (page, seeded) => {
    await openTree(page, seeded.key);
    await expectTreeLanded(page);
    await openDetailsBesideTheTree(page);
    const turn = historyItem(page, seeded.daemon.id);
    await expect(turn, "the panel's history draws no turn of the daemon's thread").toHaveCount(1);
    await turn.locator(`[data-history-reply="${seeded.daemon.id}"]`).click();
    await expect(composerTarget(page), "the history's Reply draws no target line").toBeVisible();
    const words = "A reply to the daemon's turn, from the history.";
    await sendFromComposer(page, words);
    const sent = await replyToMessage(seeded.key, seeded.daemon.id, words);
    const reply = historyItem(page, sent);
    await expect(reply, "the reply is not drawn in the panel's history").toBeVisible();
    await expect(
      historyPanel(page)
        .locator(`[data-history-entry="thread:${seeded.daemon.id}"]`)
        .locator(`[data-history-item="${sent}"]`),
      "the reply is not drawn under the daemon's turn in the history"
    ).toHaveCount(1);
    await expect
      .poll(() => focusInside(reply), { message: "the focus is not on the reply in the history" })
      .toBe(true);
    await expect
      .poll(() => onScreen(reply), { message: "the reply in the history is off screen" })
      .toBe(true);
    await expect(
      conversationTree(page).locator("[data-tree-row]").filter({ hasText: words }),
      "the tree draws a row of the reply to the daemon's turn"
    ).toHaveCount(0);
  });
});

// SLOW(>=2s): Details opens its history, and the reply sent from it is read back from the server
// If this test fails because it is brittle, delete it.
test("what the reader sends from the box as a reply to an agent's comment in the panel's history is drawn in the conversation under it", async ({
  browser,
}) => {
  await phase(browser, seedHistoryTurns, async (page, seeded) => {
    await openTree(page, seeded.key);
    await expectTreeLanded(page);
    await openDetailsBesideTheTree(page);
    const turn = historyItem(page, seeded.agent.id);
    await expect(turn, "the panel's history draws no agent's comment").toHaveCount(1);
    await turn.locator(`[data-history-reply="${seeded.agent.id}"]`).click();
    await expect(composerTarget(page), "the history's Reply draws no target line").toBeVisible();
    const words = "A reply to the agent's comment, from the history.";
    await sendFromComposer(page, words);
    const reply = (await commentWithBody(seeded.key, undefined, words)).id;
    const row = treeRow(page, commentRow(reply));
    await expect(
      row,
      "the reply is not drawn in the conversation tree under the agent's comment"
    ).toHaveAttribute("data-tree-parent", commentRow(seeded.agent.id));
    await expect
      .poll(() => focusedTreeRow(page), { message: "the focus is not on the reply's row" })
      .toBe(commentRow(reply));
    await expect.poll(() => onScreen(row), { message: "the reply's row is off screen" }).toBe(true);
  });
});

async function watchLandingFocus(page: Page): Promise<() => Promise<string[]>> {
  const moves = await page.evaluateHandle(() => {
    const seen: string[] = [];
    document.addEventListener("focusin", (event) => {
      seen.push(event.target instanceof Element ? event.target.tagName : "null");
    });
    return seen;
  });
  return () => moves.evaluate((seen) => [...seen]);
}

async function seedSendLanding(): Promise<{ key: string; parent: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const parent = await createIssue({ project: "CORE", title: "The parent the reader moves to" });
  const issue = await createIssue({
    parent: parent.key,
    project: "CORE",
    title: "A comment that lands after a live update",
  });
  await createComment(issue.key, { body: "A comment bob wrote first." }, { login: "bob" });
  return { key: issue.key, parent: parent.key };
}

test("a reply to a turn of the history that lands after a live update took away the control the reader moved to leaves the focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(
    browser,
    async () => {
      const issue = await seedSendLanding();
      const daemon = await createMessage(
        issue.key,
        { body: "The planner's session was replaced; its claim moves to the new one." },
        daemonOf("CORE")
      );
      return { ...issue, daemon: daemon.id };
    },
    async (page, seeded) => {
      await page.clock.install();
      await page.setViewportSize({ height: 900, width: 1440 });
      await openTree(page, seeded.key);
      await expectTreeLanded(page);
      await openDetailsBesideTheTree(page);
      const turn = historyItem(page, seeded.daemon);
      await expect(turn, "the panel's history draws no turn of the daemon's thread").toHaveCount(1);
      await turn.locator(`[data-history-reply="${seeded.daemon}"]`).click();
      await expect(composerTarget(page), "the history's Reply draws no target line").toBeVisible();
      const words = "A reply to the daemon's turn, from the history.";
      const field = composerField(page);
      await field.fill(words);
      await expect(field, "the line at the foot took no caret").toBeFocused();
      const { held } = await holdFirstRequest(
        page,
        new RegExp(`/api/v1/issues/${seeded.key}/messages(?:\\?|$)`),
        { method: "POST" }
      );
      await field.press("Enter");
      const send = await held;
      await liveUpdateTakesTheParentLink(page, seeded.key, seeded.parent);
      const parentChange = (await getIssueEvents(seeded.key, { order: "desc" })).find(
        (event) => event.type === "issue.updated"
      );
      if (parentChange === undefined)
        throw new Error(`${seeded.key} recorded no issue.updated for the parent change`);
      await expect(
        marginSlot(page).locator(`[data-history-entry="event:${parentChange.id}"]`),
        "the parent change has not landed in Details' separately read history"
      ).toHaveCount(1);
      await nextFrames(page);
      const offsets = await scrollOffsets(page);
      const before = await offsets();
      const moves = await watchLandingFocus(page);
      await nextFrames(page);
      expect(await moves(), "the focus left the page's body before the reply landed").toEqual([]);
      await send.continue();
      const sent = await replyToMessage(seeded.key, seeded.daemon, words);
      await expect(
        historyItem(page, sent),
        "the reply landed and the panel's history draws no turn of it"
      ).toHaveCount(1);
      await spendPageClock(
        page,
        12_000,
        async () => (await moves()).length,
        0,
        "the reply took focus"
      );
      await expectStillOnBody(page, offsets, before, "the reply to the history's turn landed");
    }
  );
});

// SLOW(>=2s): a reset database and a seeded history, then at 1440 px and at 390 px a cold load
// If this test fails because it is brittle, delete it.
test("the box at the foot is never drawn in Threads, nor at rest on the tree's Conversation after Threads @phone", async ({
  browser,
}) => {
  await phase(browser, seedHistoryTurns, async (page, seeded) => {
    for (const size of [DESKTOP, PHONE]) {
      const at = `at ${size.width}x${size.height}`;
      await page.setViewportSize({ height: size.height, width: size.width });
      await openTree(page, seeded.key);
      await openPreset(page, "threads");
      await expectActivePreset(page, PRESET_NAMES.threads);
      await expect(composer(page), `the box at the foot is drawn in Threads ${at}`).toHaveCount(0);
      await openPreset(page, "conversation");
      await expectActivePreset(page, PRESET_NAMES.conversation);
      await expect(
        conversationTree(page),
        `Conversation draws no tree after Threads ${at}`
      ).toBeVisible();
      await expect(
        composer(page),
        `the tree's Conversation draws the box at rest after Threads ${at}`
      ).toBeHidden();
    }
  });
});

// SLOW(>=2s): at two window sizes, the page loads, opens Threads and Details, and opens
// If this test fails because it is brittle, delete it.
test("the box at the foot is never drawn in Threads, and under Threads Details' history draws no Reply, so nothing sets a target @phone", async ({
  browser,
}) => {
  await phase(browser, seedHistoryTurns, async (page, seeded) => {
    for (const size of [DESKTOP, PHONE]) {
      const at = `at ${size.width}x${size.height}`;
      await page.setViewportSize({ height: size.height, width: size.width });
      await openTree(page, seeded.key);
      await openPreset(page, "threads");
      await expectActivePreset(page, PRESET_NAMES.threads);
      await expect(composer(page), `the box at the foot is drawn in Threads ${at}`).toHaveCount(0);
      await openDetailsBesideTheTree(page);
      await expect(
        panelEntry(page, seeded.daemon.words),
        `Details' history draws no turn of the daemon's in Threads, so the row proves nothing ${at}`
      ).toBeVisible();
      await expect(
        panelEntry(page, seeded.daemon.words).getByRole("button", {
          exact: true,
          name: CONTROL_LABELS.reply,
        }),
        `a turn of Details' history draws Reply in Threads ${at}`
      ).toHaveCount(0);
      await closeDetails(page);
      await openPreset(page, "conversation");
      await expectActivePreset(page, PRESET_NAMES.conversation);
      await expect(
        conversationTree(page),
        `Conversation draws no tree after Threads ${at}`
      ).toBeVisible();
      await expect(
        composerTarget(page),
        `Conversation after Threads draws a target line in the box ${at}`
      ).toHaveCount(0);
      await expect(
        composer(page),
        `Conversation after Threads draws the box, so something set a target ${at}`
      ).toBeHidden();
    }
  });
});

async function seedReadMarks() {
  const forty = await seedFortyComments();
  return {
    forty,
    short: await seedUnreadIssue("One comment, shorter than the screen"),
    spec: await seedUnreadIssue(
      "A spec read whole at its view",
      ":::requirement{#r-one}\nThe spec of this issue is read whole at its view.\n:::\n"
    ),
  };
}

async function spendTwoDwells(page: Page, traffic: ApiRequests): Promise<void> {
  const ended = () => traffic.quietFor(0);
  await expect
    .poll(ended, { intervals: [20], message: "a request of the page never ended" })
    .toBe(true);
  for (const half of ["first", "second"] as const) {
    await page.evaluate(() => {
      const { promise, resolve } = Promise.withResolvers<void>();
      const probe = new IntersectionObserver(() => {
        probe.disconnect();
        resolve();
      });
      probe.observe(document.documentElement);
      return promise;
    });
    if (half === "first") await page.clock.runFor(DWELL_MS);
    else await spendPageClock(page, DWELL_MS, ended, true, "a request the span sent never ended");
  }
}

// SLOW(>=2s): forty comments seeded and three issues opened, each mark read from the server.
// If this test fails because it is brittle, delete it.
test("the end of the tree's Conversation on screen for a second marks the issue read", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedReadMarks, async (page, seeded) => {
    await page.clock.install();
    const traffic = watchApiRequests(page);
    const stateWrites = (key: string) => watchWrites(page, "PUT", `/api/v1/me/issues/${key}/state`);
    const fortyWrites = stateWrites(seeded.forty.key);
    const shortWrites = stateWrites(seeded.short);
    const specWrites = stateWrites(seeded.spec);
    const newest = async (key: string) =>
      (await getIssueEvents(key, { limit: 1, order: "desc" }))[0]?.seq ?? 0;
    const mark = async (key: string) => (await getMyState())[key]?.last_read_seq ?? 0;
    const toTheEnd = () =>
      page.evaluate(() =>
        window.scrollTo({ behavior: "instant", top: document.documentElement.scrollHeight })
      );

    const { key } = seeded.forty;
    const last = seeded.forty.comments.at(-1) ?? "";
    const head = await newest(key);
    expect(await mark(key), "the seed left the issue read for the reader").toBeLessThan(head);
    await openTree(page, key);
    await expect(
      treeRow(page, commentRow(last)),
      "the tree does not draw the last comment"
    ).toHaveCount(1);
    await expect(outlineEnd(page), "Conversation draws no read mark").toHaveCount(1);
    await page.evaluate(() => window.scrollTo({ behavior: "instant", top: 0 }));
    expect(
      await onScreen(outlineEnd(page)),
      "the end of the tree is on screen at its top, so its absence proves nothing"
    ).toBe(false);
    await spendTwoDwells(page, traffic);
    expect(fortyWrites, "the end of the tree off screen wrote the read mark").toEqual([]);
    expect(await mark(key), "the end of the tree off screen marked the issue read").toBeLessThan(
      head
    );

    await toTheEnd();
    await expect
      .poll(
        async () => {
          await page.clock.runFor(DWELL_MS);
          return mark(key);
        },
        { message: "the end of the tree on screen did not mark the issue read", timeout: 3_000 }
      )
      .toBe(head);
    await spendTwoDwells(page, traffic);
    expect(
      fortyWrites.map((write) => write.input),
      "the end of the tree on screen did not write the mark once"
    ).toEqual([expect.objectContaining({ last_read_seq: head })]);

    const short = seeded.short;
    const shortHead = await newest(short);
    expect(await mark(short), "the seed left the short issue read for the reader").toBeLessThan(
      shortHead
    );
    await openTree(page, short);
    await expect
      .poll(
        async () => {
          await page.clock.runFor(DWELL_MS);
          return mark(short);
        },
        {
          message: "the end of a tree shorter than the screen did not mark the issue read",
          timeout: 3_000,
        }
      )
      .toBe(shortHead);
    expect(
      await page.evaluate(() => window.scrollY),
      "the page scrolled to mark a tree shorter than the screen read"
    ).toBe(0);
    await spendTwoDwells(page, traffic);
    expect(shortWrites, "the short tree's end did not write the mark once").toHaveLength(1);

    const spec = seeded.spec;
    const specHead = await newest(spec);
    const before = await mark(spec);
    expect(before, "the seed left the spec's issue read for the reader").toBeLessThan(specHead);
    await gotoIssue(page, presetPath(spec, "spec"));
    await expectActivePreset(page, PRESET_NAMES.spec);
    await toTheEnd();
    expect(
      await page.evaluate(
        () => window.scrollY + window.innerHeight >= document.documentElement.scrollHeight - 1
      ),
      "the Spec view is not whole on screen"
    ).toBe(true);
    await spendTwoDwells(page, traffic);
    expect(specWrites, "the Spec view wrote the read mark").toEqual([]);
    expect(await mark(spec), "the Spec view marked the issue read").toBe(before);
  });
});

// SLOW(>=2s): the seeded page loads, and its viewport is resized until its foot meets the
// If this test fails because it is brittle, delete it.
test("today's docked composer lifts nothing at the foot of a short wide window", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "DOCK", name: "Today's docked composer" });
  const { key } = await createIssue({
    force: true,
    project: "DOCK",
    title: "Today's page in a window whose foot meets its composer",
  });
  const context = await asUser(browser, READER);
  try {
    const page = await context.newPage();
    await serveNextBuild(page);
    await page.setViewportSize(DESKTOP);
    await page.goto(`/issues/${key}/conversation`);
    await page.evaluate(() => window.dispatchEvent(new Event("focus")));
    await expect(
      updateBanner(page),
      "today's Conversation tab shows no update banner"
    ).toBeVisible();
    const docked = page.getByRole("form", { name: "Comment composer" });
    await expect(docked, "today's Conversation tab draws no docked composer").toBeVisible();
    const bottomOf = async () => {
      const box = await docked.boundingBox();
      return box === null ? Number.NaN : Math.round(box.y + box.height);
    };
    let bottom = await bottomOf();
    for (
      let tries = 0;
      tries < 3 && Math.abs((page.viewportSize()?.height ?? 0) - bottom) > 1;
      tries++
    ) {
      expect(bottom, "the docked composer's foot is not on a desktop screen").toBeLessThan(
        DESKTOP.height
      );
      await page.setViewportSize({ height: bottom, width: DESKTOP.width });
      await expect
        .poll(bottomOf, { message: "the docked composer moved on the resize" })
        .toBeGreaterThan(0);
      bottom = await bottomOf();
    }
    expect(
      Math.abs((page.viewportSize()?.height ?? 0) - bottom),
      "the window's foot never met the docked composer's bottom edge"
    ).toBeLessThanOrEqual(1);
    const inset = () =>
      updateBanner(page).evaluate((banner) =>
        getComputedStyle(banner).getPropertyValue("--foot-layer-inset")
      );
    await page.evaluate(
      () => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)))
    );
    expect(
      await inset(),
      `today's docked composer published a foot inset at ${DESKTOP.width}x${bottom}`
    ).toBe("0px");
  } finally {
    await context.close();
  }
});
