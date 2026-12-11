import type { components } from "@legion/contracts/dispatch-api";
import { expect, type Locator, type Page } from "@playwright/test";
import { createComment, deleteComment, editComment } from "../api";
import { barAction, composer, selectEditorText } from "../editor";
import { HELD_OUTCOMES } from "../fixtures/redesign/held-outcomes";
import { settledState, settledValue } from "../settled";
import {
  holdRequest,
  onScreen,
  openActualDocument,
  openView,
  press,
  readOutline,
  recordInput,
  requireCapability,
  requireIsolatedStack,
  root,
  row,
  selectNodeText,
  viewPath,
  watchRequests,
  wholeText,
  words,
} from "./page";
import type {
  ExpectedThread,
  MarginFixture,
  Scenario,
  ScenarioCase,
  ScenarioFixture,
  ScenarioSource,
} from "./scenario-types";

type Comment = components["schemas"]["Comment"];
const VIEWS = ["conversation", "spec", "verification", "plan", "decisions", "graph"] as const;

function thread(page: Page, id: string): Locator {
  return page.locator(`[data-margin-item=${JSON.stringify(id)}]`);
}

function quoteMark(page: Page, id: string): Locator {
  return root(page)
    .locator(`[data-quote-thread=${JSON.stringify(id)}], span[data-id=${JSON.stringify(id)}]`)
    .first();
}

function margin(fixture: ScenarioFixture): MarginFixture {
  if (!fixture.margin) throw new Error("thread fixture has no independent thread records");
  return fixture.margin;
}

async function compactNavigation(page: Page, source: ScenarioSource): Promise<void> {
  const compact = page.getByRole("button", { name: "Open navigation", exact: true });
  const hide = page.getByRole("button", { name: "Hide sidebar", exact: true });
  const state = await settledState("compact navigation", [
    ["compact", compact],
    ["expanded", hide],
  ]);
  if (state === "expanded") await press(source, hide);
  await expect(compact).toBeVisible();
}

async function comments(source: ScenarioSource, key: string): Promise<Comment[]> {
  return source.request<Comment[]>("GET", `/api/v1/issues/${key}/comments`);
}

async function draft(page: Page, target: Locator, quote: string) {
  await selectNodeText(words(target), quote);
  await page.keyboard.press("ControlOrMeta+Alt+m");
  const form = composer(page);
  await expect(form).toHaveCount(1);
  await expect(form.locator("blockquote")).toContainText(quote);
  const text = "Aspen whole comment draft.";
  await form.getByRole("textbox").fill(text);
  return { form, text };
}

async function replyDraft(page: Page, source: ScenarioSource) {
  const fixture = await source.load("threads");
  await openView(page, fixture, "graph");
  await recordInput(page, source);
  const post = fixture.comments.find((node) => node.parent === undefined);
  if (!post) throw new Error("quoted composer fixture has no post");
  const opened = await draft(page, row(page, post.id), post.words);
  return { ...opened, fixture, post, quote: post.words };
}

async function storedDraft(source: ScenarioSource, key: string, text: string): Promise<Comment> {
  await expect
    .poll(async () => (await comments(source, key)).filter((item) => item.body === text).length)
    .toBe(1);
  const stored = (await comments(source, key)).find((item) => item.body === text);
  if (!stored) throw new Error("sent draft has no real stored comment");
  return stored;
}

async function placement(target: Locator) {
  return settledValue("thread placement", () =>
    target.evaluate((element) => {
      const rect = element.getBoundingClientRect();
      const owner = element.closest("[data-node-row], [data-memo-surface]");
      return {
        x: rect.x,
        y: rect.y,
        width: rect.width,
        bottom: rect.bottom,
        owner:
          owner?.getAttribute("data-node-id") ?? owner?.getAttribute("data-memo-node-id") ?? null,
      };
    })
  );
}

async function wholeThread(page: Page, expected: ExpectedThread): Promise<void> {
  const card = thread(page, expected.root.id);
  await expect(card).toHaveCount(1);
  for (const node of [expected.root, ...expected.replies]) {
    const entry = card.locator(`[data-thread-entry=${JSON.stringify(node.id)}]`);
    await expect(entry).toContainText(node.words);
    await expect(entry.locator("time")).toHaveCount(1);
    if (node.time) await expect(entry.locator("time")).toHaveAttribute("datetime", node.time);
    await expect(entry.locator("[data-node-author], [data-comment-author]")).not.toHaveText("");
    const clipping = await entry.evaluate((element) => ({
      height: element.clientHeight,
      scroll: element.scrollHeight,
      clamp: getComputedStyle(element).webkitLineClamp,
    }));
    expect(clipping.clamp).toMatch(/^(none|0)$/);
    expect(clipping.scroll).toBeLessThanOrEqual(clipping.height + 1);
  }
  await expect(card.getByRole("button", { name: /expand|show.*repl|more replies/i })).toHaveCount(
    0
  );
}

export const mt01: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  const held = margin(fixture);
  const ids = [
    fixture.anchored.id,
    ...held.records.flatMap((record) => [
      record.root.id,
      ...record.replies.map((reply) => reply.id),
    ]),
    held.reply.root.id,
    held.reply.quoted.id,
    held.message.reply.id,
    held.agent.root.id,
    held.suggestion.root.id,
  ];
  const read = await comments(source, fixture.key);
  expect(read.some((comment) => comment.anchor !== null)).toBe(true);
  expect(held.deep.replies).toHaveLength(33);
  for (const view of VIEWS) {
    await openView(page, fixture, view);
    for (const expected of Object.values(held.views)) {
      await expect(row(page, expected.root.id)).toHaveCount(0);
    }
    for (const id of ids) await expect(row(page, id)).toHaveCount(0);
    if (view === "conversation" || view === "graph") {
      const post = fixture.comments.find((comment) => comment.parent === undefined);
      if (!post) throw new Error("thread exclusion fixture has no unanchored post");
      await expect(row(page, post.id)).toContainText(post.words);
    }
  }
};

export const mt02: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  await page.setViewportSize({ width: 1440, height: 900 });
  for (const view of VIEWS) {
    const expected = margin(fixture).views[view];
    await openView(page, fixture, view);
    await compactNavigation(page, source);
    const card = thread(page, expected.root.id);
    await expect(card).toBeVisible();
    const mark = quoteMark(page, expected.root.id);
    await expect(mark).toBeVisible();
    const cardBox = await placement(card);
    const markBox = await mark.boundingBox();
    expect(cardBox.owner, "wide threads are outside outline rows").toBeNull();
    expect(cardBox.x).toBeGreaterThan((markBox?.x ?? Infinity) + (markBox?.width ?? 0));
    expect(Math.abs(cardBox.y - (markBox?.y ?? Infinity))).toBeLessThanOrEqual(1);
    const cards = await settledValue("wide margin-thread stack", () =>
      page.locator("[data-margin-item]").evaluateAll((elements) =>
        elements
          .map((element) => element.getBoundingClientRect())
          .filter((rect) => rect.width > 0 && rect.height > 0)
          .map((rect) => ({ top: rect.top, bottom: rect.bottom }))
      )
    );
    for (let index = 1; index < cards.length; index += 1) {
      expect(cards[index]?.top).toBeGreaterThanOrEqual(cards[index - 1]?.bottom ?? Infinity);
    }
  }
};

export const mt03: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  const expected = margin(fixture).deep;
  await openView(page, fixture, "graph");
  await compactNavigation(page, source);
  const card = thread(page, expected.root.id);
  await card.focus();
  await expect(card).toHaveAttribute("aria-current", "true");
  await expect(card).toBeInViewport();
  const a = await card.boundingBox();
  const b = await quoteMark(page, expected.root.id).boundingBox();
  if (source.surface.width === 1440) {
    expect(Math.abs((a?.y ?? Infinity) - (b?.y ?? 0))).toBeLessThanOrEqual(1);
  } else {
    expect((await placement(card)).owner).toBe(expected.node);
  }
};

export const mt04: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  const held = margin(fixture);
  await openView(page, fixture, "conversation");
  const nested = thread(page, held.reply.quoted.id);
  await expect(nested).toHaveAttribute("data-anchor-node-id", held.reply.root.parent ?? "");
  await expect(nested).not.toHaveAttribute("data-anchor-node-id", fixture.key);
  await openView(page, fixture, "verification");
  const check = fixture.checks.find((node) => node.serves.length > 1);
  if (!check) throw new Error("thread placement fixture has no multi-serves check");
  if (!check.artifactId) throw new Error("thread placement check has no product artifact UUID");
  const made = await createComment(fixture.key, {
    anchor: { artifact: check.artifactId, quote: check.words },
    body: "Birch thread at the check's stored parent.",
  });
  await page.reload();
  await expect(row(page, check.id)).toHaveCount(check.serves.length);
  await expect(thread(page, made.id)).toHaveCount(1);
  await expect(thread(page, made.id)).toHaveAttribute("data-anchor-node-id", check.id);
  await expect(thread(page, made.id)).toHaveAttribute(
    "data-anchor-parent-id",
    check.serves[0] ?? ""
  );
};

export const mt05: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  const expected = margin(fixture).deep;
  await openView(page, fixture, "graph");
  const mark = quoteMark(page, expected.root.id);
  await expect(mark).toContainText(expected.quote);
  const normal = await mark.evaluate((element) => {
    const style = getComputedStyle(element);
    return { line: style.textDecorationLine, background: style.backgroundColor };
  });
  expect(normal.line).toContain("underline");
  expect(normal.background).not.toMatch(/^(transparent|rgba\(0, 0, 0, 0\))$/);
  await thread(page, expected.root.id).focus();
  await expect(thread(page, expected.root.id)).toHaveAttribute("aria-current", "true");
  const focused = await mark.evaluate((element) => getComputedStyle(element).backgroundColor);
  expect(focused).not.toBe(normal.background);
  await page.emulateMedia({ forcedColors: "active" });
  expect(await mark.evaluate((element) => getComputedStyle(element).textDecorationLine)).toContain(
    "underline"
  );
};

export const mt06: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  await openView(page, fixture, "graph");
  const card = thread(page, margin(fixture).deep.root.id);
  await expect(card).toBeVisible();
  const reply = card.getByRole("button", { name: "Reply", exact: true }).first();
  await expect(reply).toBeVisible();
  await reply.scrollIntoViewIfNeeded();
  expect(
    await reply.evaluate((element) => {
      const rect = element.getBoundingClientRect();
      const top = document.elementFromPoint(rect.x + rect.width / 2, rect.y + rect.height / 2);
      return top !== null && element.contains(top);
    })
  ).toBe(true);
  await openView(page, fixture, "plan");
  await expect(
    page.locator("[data-margin-column]:not(:has([data-margin-item], form))")
  ).toHaveCount(0);
};

export const mt07: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  const expected = margin(fixture).deep;
  for (const width of [320, 390]) {
    await page.setViewportSize({ width, height: 844 });
    await openView(page, fixture, "graph");
    await wholeThread(page, expected);
    const card = thread(page, expected.root.id);
    const target = row(page, expected.node);
    expect((await placement(card)).owner).toBe(expected.node);
    const order = await target.evaluate((element) => {
      const text = element.querySelector("[data-node-words]");
      const card = element.querySelector("[data-margin-item]");
      const children = element.querySelector("[data-node-children]");
      return {
        afterText:
          !!text &&
          !!card &&
          !!(text.compareDocumentPosition(card) & Node.DOCUMENT_POSITION_FOLLOWING),
        beforeChildren:
          children === null ||
          (!!card && !!(card.compareDocumentPosition(children) & Node.DOCUMENT_POSITION_FOLLOWING)),
      };
    });
    expect(order).toEqual({ afterText: true, beforeChildren: true });
    await target.press("f");
    await expect(card.getByRole("link").first()).toBeFocused();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(
      width
    );
  }
};

export const mt08: Scenario = async (page, source) => {
  await requireCapability(page, source, 12);
  const fixture = await source.load("threads");
  await source.record("D6", HELD_OUTCOMES.D6);
  const readings = [];
  for (const width of [1280, 928]) {
    await page.setViewportSize({ width, height: 900 });
    await openView(page, fixture, "graph");
    await compactNavigation(page, source);
    await expect(page.getByRole("dialog")).toHaveCount(0);
    const card = thread(page, margin(fixture).deep.root.id);
    await expect(card).toBeVisible();
    readings.push(
      await page.evaluate((id) => {
        const rect = (element: Element | null) => {
          if (!element) throw new Error("equal-frame proof lacks a real layout region");
          const box = element.getBoundingClientRect();
          return { x: box.x, y: box.y, width: box.width, height: box.height };
        };
        const card = document.querySelector(`[data-margin-item="${CSS.escape(id)}"]`);
        return {
          window: innerWidth,
          font: getComputedStyle(document.documentElement).fontSize,
          frame: rect(document.querySelector('[data-testid="issue-column"]')),
          navigation: rect(document.querySelector('button[aria-label="Open navigation"]')),
          details:
            document.querySelector('[data-testid="desktop-margin-shell"]')?.getBoundingClientRect()
              .width ?? 0,
          card: rect(card),
          inline: card?.closest("[data-node-row]") !== null,
        };
      }, margin(fixture).deep.root.id)
    );
  }
  const [wide, narrow] = readings;
  if (!wide || !narrow) throw new Error("equal-frame pair is incomplete");
  expect(wide.window).toBe(1280);
  expect(narrow.window).toBe(928);
  expect(wide.font).toBe("16px");
  expect(narrow.font).toBe("16px");
  expect(wide.navigation.width).toBeLessThanOrEqual(72);
  expect(narrow.navigation.width).toBe(wide.navigation.width);
  expect(Math.abs(wide.frame.width - narrow.frame.width)).toBeLessThanOrEqual(1);
  expect(wide.details).toBe(352);
  expect(narrow.details).toBe(0);
  expect(wide.inline).toBe(narrow.inline);
  expect(Math.abs(wide.card.width - narrow.card.width)).toBeLessThanOrEqual(1);
  await source.record("allocated-frame-margin-pair", readings);
};

export const mt09: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  const held = margin(fixture);
  await openView(page, fixture, "graph");
  const own = thread(page, held.deep.root.id);
  for (const name of ["Reply", "Resolve", "Edit", "Copy reference"]) {
    await expect(own.getByRole("button", { name, exact: true }).first()).toBeVisible();
  }
  const agent = thread(page, held.agent.root.id);
  await expect(agent.getByRole("button", { name: "Edit", exact: true })).toHaveCount(0);
  const suggestion = thread(page, held.suggestion.root.id);
  await expect(
    suggestion.getByRole("button", { name: "Accept suggestion", exact: true })
  ).toBeVisible();
  await expect(
    suggestion.getByRole("button", { name: "Reject suggestion", exact: true })
  ).toBeVisible();
  const stored = (await comments(source, fixture.key)).find(
    (comment) => comment.id === held.agent.root.id
  );
  expect(stored?.deliveries?.length).toBeGreaterThan(0);
  await expect(
    agent.locator("[data-deliveries]").or(agent.getByRole("button", { name: /deliveries/i }))
  ).toHaveCount(1);
};

export const mt10: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  await openView(page, fixture, "graph");
  await wholeThread(page, margin(fixture).deep);
  const longQuote = fixture.statements[0]?.words.split("\n")[1]?.slice(0, 140);
  if (!longQuote || longQuote.length <= 80)
    throw new Error("quote-cut fixture has no long first line");
  const created = await createComment(fixture.key, {
    body: "Cedar long quote thread.",
    anchor: { artifact: fixture.spec.id, quote: longQuote },
  });
  await page.reload();
  const quote = thread(page, created.id).locator("blockquote, [data-thread-quote]").first();
  const text = await quote.innerText();
  expect(text.length).toBeLessThanOrEqual(80);
  expect(text).toMatch(/…$/);
  expect(text.match(/…/g)).toHaveLength(1);
  expect(longQuote).toMatch(
    new RegExp(`^${text.slice(0, -1).replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\b`)
  );
};

export const mt11: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  await openView(page, fixture, "graph");
  const held = margin(fixture);
  const resolved = held.records.find(
    (record) => record.state === "resolved" && record.node === held.deep.node
  );
  if (!resolved) throw new Error("resolved fixture lacks a statement thread");
  const stored = (await comments(source, fixture.key)).find(
    (comment) => comment.id === resolved.root.id
  );
  expect(stored?.resolved).toBe(true);
  const card = thread(page, resolved.root.id);
  await expect(card).toContainText("Resolved by");
  await expect(card).toContainText(stored?.resolved_by?.id ?? "alice");
  await expect(card.locator("time").last()).toHaveAttribute("datetime", stored?.resolved_at ?? "");
  await expect(card.getByRole("button", { name: "Reopen", exact: true })).toBeVisible();
  await expect(
    thread(page, held.deep.root.id).getByRole("button", { name: "Resolve", exact: true })
  ).toBeVisible();
};

export const mt12: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  const held = margin(fixture);
  await page.goto(`/issues/${fixture.key}/artifacts/${held.document.slug}?issue_page=new`);
  const orphan = held.records.find((record) => record.state === "orphaned");
  if (!orphan) throw new Error("orphan fixture has no removed quote");
  await expect(thread(page, orphan.root.id)).toContainText(/orphan|removed|no longer/i);
  await expect(thread(page, orphan.root.id)).toContainText(orphan.root.words);
  const stored = (await comments(source, fixture.key)).find(
    (comment) => comment.id === orphan.root.id
  );
  expect(stored?.anchor?.orphaned).toBe(true);
  await deleteComment(held.reply.root.id);
  await openView(page, fixture, "graph");
  await expect(row(page, held.reply.quoted.id)).toContainText(held.reply.quoted.words);
  await expect(thread(page, held.reply.quoted.id)).toHaveCount(0);
};

export const mt13: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  const held = margin(fixture);
  await openView(page, fixture, "graph");
  const card = thread(page, held.message.reply.id);
  await expect(card).toContainText(held.message.reply.words);
  await expect(card.getByRole("button", { name: /^(Resolve|Reopen)$/ })).toHaveCount(0);
  const replyRooted = thread(page, held.reply.quoted.id);
  await expect(replyRooted.getByRole("button", { name: /^(Resolve|Reopen)$/ })).toHaveCount(0);
  const sent = page.waitForRequest(
    (request) =>
      request.method() === "POST" &&
      new URL(request.url()).pathname === `/api/v1/issues/${fixture.key}/messages`
  );
  await press(source, card.getByRole("button", { name: "Reply", exact: true }));
  await card.getByRole("textbox").fill("Dune whole message reply.");
  await press(source, card.getByRole("button", { name: /Send|Reply/i }).last());
  expect((await sent).postDataJSON().in_reply_to).toBe(held.message.reply.id);
  await expect
    .poll(async () =>
      JSON.stringify(await source.request("GET", `/api/v1/issues/${fixture.key}/messages`))
    )
    .toContain("Dune whole message reply.");
};

export const mt14: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  const expected = margin(fixture).agent;
  for (const view of ["spec", "verification", "graph"] as const) {
    await openView(page, fixture, view);
    await expect(thread(page, expected.root.id)).toHaveCount(1);
    await expect(thread(page, expected.root.id)).toContainText(expected.root.words);
    await expect(row(page, expected.root.id)).toHaveCount(0);
  }
  expect(
    (await comments(source, fixture.key)).filter((comment) => comment.id === expected.root.id)
  ).toHaveLength(1);
};

export const mt15: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  for (const view of VIEWS) {
    await openView(page, fixture, view);
    const target = root(page)
      .locator("[data-node-row]")
      .filter({
        has: page.locator("[data-node-words]"),
      })
      .first();
    const text = (await words(target).innerText()).slice(0, 12);
    await selectNodeText(words(target), text);
    await expect(page.getByRole("button", { name: "Comment", exact: true })).toBeVisible();
    await page.keyboard.press("ControlOrMeta+Alt+m");
    await expect(composer(page)).toBeVisible();
    await press(source, composer(page).getByRole("button", { name: /discard|cancel/i }));
    const second = root(page).locator("[data-node-row]").nth(1);
    await expect(second).toHaveCount(1);
    await expect(words(second)).toBeVisible();
    // The second text surface is visible; capture this exact cross-node selection endpoint.
    const next = await words(second).elementHandle();
    if (next === null) throw new Error("cross-node selection fixture lacks its second text");
    await words(target).evaluate((element, next) => {
      const range = document.createRange();
      range.setStart(element, 0);
      range.setEnd(next, next.childNodes.length);
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
    }, next);
    await expect(page.getByRole("button", { name: "Comment", exact: true })).toHaveCount(0);
  }
};

export const mt16: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  await openView(page, fixture, "graph");
  const post = fixture.comments.find((node) => node.parent === undefined);
  if (!post) throw new Error("composer placement fixture has no post");
  await draft(page, row(page, post.id), post.words);
  await expect(composer(page)).toContainText(post.words);
  await expect(composer(page).getByRole("textbox")).toHaveCount(1);
  if (source.surface.width === 390) {
    expect(
      await composer(page).evaluate((element) =>
        element.closest("[data-node-row]")?.getAttribute("data-node-id")
      )
    ).toBe(post.id);
  }
  await press(source, composer(page).getByRole("button", { name: /discard|cancel/i }));
  await openActualDocument(page, source, fixture);
  for (const action of ["Comment", "Suggest", "Ask"] as const) {
    await selectEditorText(page, "Dune document words.");
    await barAction(page, action);
    const form = composer(page);
    await expect(form).toBeVisible();
    await form.getByRole("textbox").last().fill(`Elm ${action} record.`);
    await press(source, form.getByRole("button", { name: "Send", exact: true }));
    await expect(form).toHaveCount(0);
    const path = `/api/v1/issues/${fixture.key}/${action === "Ask" ? "asks" : "comments"}`;
    await expect
      .poll(async () => JSON.stringify(await source.request("GET", path)))
      .toContain(`Elm ${action} record.`);
    await expect(
      page.locator("[data-margin-item]").filter({ hasText: `Elm ${action} record.` })
    ).toBeVisible();
  }
  await requireCapability(page, source, 3);
  await requireCapability(page, source, 4);
  const native = await source.load("native");
  expect(native.mode).toBe("node");
  const node = native.nodeEditor?.target;
  if (!node) throw new Error("editor-bar fixture has no native text target");
  await openView(page, native, "graph");
  await row(page, node.id).press("Enter");
  const box = row(page, node.id).locator('[contenteditable="true"]');
  await expect(box).toHaveCount(1);
  for (const action of ["Comment", "Suggest", "Ask"] as const) {
    await selectNodeText(box, node.words.slice(0, 12));
    await barAction(page, action);
    await composer(page).getByRole("textbox").last().fill(`Iris native ${action} record.`);
    await press(source, composer(page).getByRole("button", { name: "Send", exact: true }));
    await expect(composer(page)).toHaveCount(0);
    await expect
      .poll(async () =>
        JSON.stringify(
          await source.request(
            "GET",
            `/api/v1/issues/${native.key}/${action === "Ask" ? "asks" : "comments"}`
          )
        )
      )
      .toContain(`Iris native ${action} record.`);
    await expect(
      page.locator("[data-margin-item]").filter({ hasText: `Iris native ${action} record.` })
    ).toBeVisible();
  }
};

export const mt17: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  const repeated = margin(fixture).repeated;
  await openView(page, fixture, "spec");
  await selectNodeText(words(row(page, repeated.node.id)), repeated.quote, repeated.occurrence);
  await page.keyboard.press("ControlOrMeta+Alt+m");
  const form = composer(page);
  await form.getByRole("textbox").fill("Fern second occurrence comment.");
  const sent = page.waitForRequest(
    (request) =>
      request.method() === "POST" &&
      new URL(request.url()).pathname === `/api/v1/issues/${fixture.key}/comments`
  );
  await press(source, form.getByRole("button", { name: "Send", exact: true }));
  const body = (await sent).postDataJSON() as {
    anchor: { artifact: string; quote: string; occurrence: number };
  };
  expect(body.anchor).toMatchObject({
    artifact: fixture.spec.id,
    quote: repeated.quote,
    occurrence: repeated.occurrence,
  });
  const stored = await storedDraft(source, fixture.key, "Fern second occurrence comment.");
  expect(stored.anchor?.block_id).toBe("thread-repeat");
  const post = fixture.comments.find((node) => node.parent === undefined);
  const ask = fixture.asks[0];
  if (!post || !ask) throw new Error("reply-quote fixture lacks a post or question");
  for (const target of [post, ask, margin(fixture).message.root]) {
    await openView(page, fixture, "graph");
    const quote = target.words.slice(0, 12);
    await draft(page, row(page, target.id), quote);
    const path = `/api/v1/issues/${fixture.key}/${target.kind === "message" ? "messages" : "comments"}`;
    const answered = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" && new URL(response.url()).pathname === path
    );
    await press(source, composer(page).getByRole("button", { name: "Send", exact: true }));
    const response = await answered;
    expect(response.ok()).toBe(true);
    const request = response.request().postDataJSON() as Record<string, unknown>;
    expect(request.quote).toBe(quote);
    expect(request.occurrence).toBe(0);
    expect(request.reply_to_block ?? request.in_reply_to_block).toEqual(expect.any(String));
    expect(request.ask_id ?? request.reply_to ?? request.in_reply_to).toBe(target.id);
    const result = (await response.json()) as { id: string; reply_block?: { quote?: string } };
    expect(result.reply_block?.quote).toBe(quote);
    expect(JSON.stringify(await source.request("GET", path))).toContain(result.id);
  }
  await requireCapability(page, source, 4);
  const native = await source.load("native");
  const targets = margin(native).nodeTargets;
  if (!targets) throw new Error("node-anchor capture has no per-kind target inventory");
  for (const kind of [
    "block",
    "ask",
    "comment",
    "message",
    "lens",
    "lens_block",
    "risk",
    "constraint",
    "result",
  ]) {
    expect(
      targets.some((target) => target.kind === kind),
      `${kind} has an independent anchor target`
    ).toBe(true);
  }
  for (const target of targets) {
    await page.goto(target.route);
    await draft(page, row(page, target.id), target.words.slice(0, 12));
    const sent = page.waitForRequest(
      (request) =>
        request.method() === "POST" &&
        /\/(comments|messages)$/.test(new URL(request.url()).pathname)
    );
    await press(source, composer(page).getByRole("button", { name: "Send", exact: true }));
    const request = await sent;
    const data = request.postDataJSON() as Record<string, unknown>;
    if (["ask", "comment", "message"].includes(target.kind)) {
      expect(data.quote).toBe(target.words.slice(0, 12));
      expect(data.reply_to_block ?? data.in_reply_to_block).toEqual(expect.any(String));
    } else {
      expect(JSON.stringify(data.anchor)).toContain(target.id);
      expect(data.anchor).not.toHaveProperty("artifact");
    }
    expect(new URL(request.url()).pathname).toContain(
      new URL(target.route, page.url()).pathname.split("/")[2]
    );
  }
};

export const mt18: Scenario = async (page, source) => {
  const fixture = await source.load("ordinary");
  const statement = fixture.statements[0];
  if (!statement) throw new Error("read-only caret fixture has no statement");
  await openView(page, fixture, "spec");
  const target = row(page, statement.id);
  const before = await source.request("GET", `/api/v1/artifacts/${fixture.spec.id}/text`);
  await target.press("Enter");
  await expect(page.locator('[contenteditable="true"]')).toHaveCount(0);
  await page.keyboard.press("ArrowRight");
  await page.keyboard.press("Shift+ArrowRight");
  const selected = await page.evaluate(() => window.getSelection()?.toString());
  expect(selected?.length).toBeGreaterThan(0);
  await page.keyboard.type("Must not change the statement");
  await wholeText(words(target), statement.words);
  await selectNodeText(words(target), "Amber");
  await page.keyboard.press("ControlOrMeta+Alt+m");
  await expect(composer(page)).toBeVisible();
  await page.keyboard.press("Escape");
  await page.keyboard.press("Escape");
  await expect(target).toBeFocused();
  expect(await source.request("GET", `/api/v1/artifacts/${fixture.spec.id}/text`)).toEqual(before);
};

async function send(page: Page, source: ScenarioSource, pending: boolean) {
  const { fixture, form, text, quote, post } = await replyDraft(page, source);
  const before = await comments(source, fixture.key);
  const held = await holdRequest(page, `**/api/v1/issues/${fixture.key}/comments`, "POST");
  try {
    await press(source, form.getByRole("button", { name: "Send", exact: true }));
    const sent = await held.arrived;
    expect(sent.postDataJSON()).toMatchObject({ body: text, reply_to: post.id, quote });
    if (pending) {
      await expect(form.getByRole("textbox")).toHaveValue(text);
      await expect(form.locator("blockquote")).toContainText(quote);
      await expect(form.getByRole("button", { name: /Sending|Send.*pending/i })).toBeVisible();
      await expect(page.locator("[data-margin-item]").filter({ hasText: text })).toHaveCount(0);
      expect(await comments(source, fixture.key)).toEqual(before);
    }
    held.release();
    const created = await storedDraft(source, fixture.key, text);
    await expect(form).toHaveCount(0);
    const card = thread(page, created.id);
    await onScreen(page, card);
    await expect(card).toContainText(text);
    await expect(row(page, created.id)).toHaveCount(0);
    await page.reload();
    await expect(card).toContainText(text);
  } finally {
    await held.dispose();
  }
}

export const mt19SendPending: Scenario = (page, source) => send(page, source, true);
export const mt19SendSuccess: Scenario = (page, source) => send(page, source, false);
export const mt19: Scenario = mt19SendSuccess;

export const mt19SendRefused: Scenario = async (page, source) => {
  const { fixture, form, text, quote, post } = await replyDraft(page, source);
  const held = await holdRequest(page, `**/api/v1/issues/${fixture.key}/comments`, "POST");
  try {
    await press(source, form.getByRole("button", { name: "Send", exact: true }));
    const request = await held.arrived;
    await deleteComment(post.id);
    const answered = page.waitForResponse((response) => response.request() === request);
    held.release();
    const response = await answered;
    expect(response.status()).toBe(409);
    const answer = (await response.json()) as { code: string; error: string };
    expect(answer.code).toBe("POST_DELETED");
    await expect(form.getByRole("textbox")).toHaveValue(text);
    await expect(form.locator("blockquote")).toContainText(quote);
    await expect(form).toContainText(answer.error);
    expect((await comments(source, fixture.key)).some((comment) => comment.body === text)).toBe(
      false
    );
  } finally {
    await held.dispose();
  }
};

export const mt19QuoteChanged: Scenario = async (page, source) => {
  const { fixture, form, post } = await replyDraft(page, source);
  await editComment(post.id, { body: "Grove replacement words from another session." });
  await press(source, form.getByRole("button", { name: "Send", exact: true }));
  await expect(
    root(page)
      .getByRole("status")
      .filter({ hasText: /quoted.*changed|words.*changed/i })
  ).toBeVisible();
  expect(
    (await comments(source, fixture.key)).find((comment) => comment.id === post.id)?.body
  ).toBe("Grove replacement words from another session.");
};

export const mt19KeptNoQuote: Scenario = async (page, source) => {
  requireIsolatedStack(source);
  const { fixture, form, text, post } = await replyDraft(page, source);
  const held = await holdRequest(
    page,
    `**/api/v1/issues/${fixture.key}/comments`,
    "POST",
    async (route) => {
      // Plan v153 lines 239 and 277 permit this isolated compatibility outcome.
      // Omit only the optional quote fields; the server stores a real unquoted reply and
      // returns its unchanged response. No successful response is fabricated.
      const body = route.request().postDataJSON() as Record<string, unknown>;
      delete body.quote;
      delete body.occurrence;
      const response = await route.fetch({ postData: JSON.stringify(body) });
      expect(response.ok()).toBe(true);
      await route.fulfill({ response });
    }
  );
  try {
    await press(source, form.getByRole("button", { name: "Send", exact: true }));
    const request = await held.arrived;
    expect(request.postDataJSON().quote).toBe(post.words);
    held.release();
    const stored = await storedDraft(source, fixture.key, text);
    expect(stored.reply_block?.quote).toBeUndefined();
    await expect(
      root(page)
        .getByRole("status")
        .filter({ hasText: /no quote|without.*quote|quote.*not kept/i })
    ).toBeVisible();
    await expect(row(page, stored.id)).toContainText(text);
    await expect(thread(page, stored.id)).toHaveCount(0);
    await source.record("injected-quote-unaware-writer", {
      injected: true,
      omitted: ["quote", "occurrence"],
      stored,
    });
  } finally {
    await held.dispose();
  }
};

export const mt20: Scenario = async (page, source) => {
  await requireCapability(page, source, 4);
  const fixture = await source.load("native");
  const held = margin(fixture);
  const targets = held.nodeTargets;
  const excluded = held.excluded;
  if (!targets || !excluded) throw new Error("comment admission capture lacks the D7 inventory");
  await source.record("D7", HELD_OUTCOMES.D7);
  expect(excluded.some((node) => node.kind === "issue")).toBe(true);
  expect(excluded.some((node) => node.state === "author" || node.variant === "author-only")).toBe(
    true
  );
  await openView(page, fixture, "graph");
  for (const target of excluded) {
    await selectNodeText(words(row(page, target.id)), target.words.slice(0, 8));
    await expect(page.getByRole("button", { name: "Comment", exact: true })).toHaveCount(0);
    await page.keyboard.press("ControlOrMeta+Alt+m");
    await expect(composer(page)).toHaveCount(0);
  }
  for (const target of targets) {
    await page.goto(target.route);
    await selectNodeText(words(row(page, target.id)), target.words.slice(0, 8));
    await expect(page.getByRole("button", { name: "Comment", exact: true })).toBeVisible();
  }
};

export const mt21: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  const held = margin(fixture);
  for (const entry of [held.deep.root, ...held.deep.replies]) {
    await page.goto(`/issues/${fixture.key}/comments/${entry.id}?issue_page=new`);
    const named =
      entry.id === held.deep.root.id
        ? thread(page, entry.id)
        : thread(page, held.deep.root.id).locator(
            `[data-thread-entry=${JSON.stringify(entry.id)}]`
          );
    await onScreen(page, named);
    expect(new URL(page.url()).pathname).toContain(`/issues/${fixture.key}/`);
    await expect(named).toContainText(entry.words);
  }
  await page.goto(`/issues/${fixture.key}/messages/${held.message.reply.id}?issue_page=new`);
  await onScreen(page, thread(page, held.message.reply.id));
  await expect(row(page, held.message.root.id)).toBeVisible();
  await expect(root(page)).toHaveAttribute("data-view", "graph");
  const orphan = held.records.find((record) => record.state === "orphaned");
  if (!orphan) throw new Error("no undrawn document quote fixture");
  await page.goto(`/issues/${fixture.key}/comments/${orphan.root.id}?issue_page=new`);
  await expect(root(page).getByRole("status")).toContainText(/not found|nothing|not drawn/i);
};

export const mt22: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  const expected = margin(fixture).deep;
  let entries: (string | null)[] | undefined;
  for (const view of VIEWS) {
    await openView(page, fixture, view);
    if (source.surface.width === 390) {
      await press(source, root(page).getByRole("button", { name: "Outline", exact: true }));
    }
    const contents =
      source.surface.width === 390
        ? page.getByTestId("issue-outline-sheet")
        : page.getByTestId("issue-contents");
    await expect(contents.locator(`[data-to=${JSON.stringify(expected.root.id)}]`)).toHaveCount(1);
    await expect(
      contents.locator(
        '[data-comment-target-kind="result"], [data-comment-target-kind="plan_task"]'
      )
    ).toHaveCount(0);
    const current = await contents
      .locator("[data-comment-entry]")
      .evaluateAll((elements) => elements.map((element) => element.getAttribute("data-to")));
    expect(current.length).toBeGreaterThan(0);
    if (entries !== undefined) expect(current).toEqual(entries);
    entries = current;
  }
};

export const mt23: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  const expected = margin(fixture).deep;
  await openView(page, fixture, "spec");
  const target = row(page, expected.node);
  await target.focus();
  await expect(target).toBeFocused();
  // The target is focused; snapshot its main-column stops before sending any Tab input.
  const mainStops = await root(page)
    .locator('[data-main-column] a, [data-main-column] button, [data-main-column] [tabindex="0"]')
    .evaluateAll(
      (elements) => elements.filter((element) => element.getBoundingClientRect().width > 0).length
    );
  const visited: string[] = [];
  for (let step = 0; step <= mainStops + 1; step += 1) {
    await page.keyboard.press("Tab");
    visited.push(
      await page.evaluate(() => {
        const active = document.activeElement;
        return (
          active?.closest("[data-margin-item]")?.getAttribute("data-margin-item") ??
          (active?.closest("[data-main-column]") ? "main" : "other")
        );
      })
    );
  }
  const first = visited.findIndex((id) => id !== "main" && id !== "other");
  expect(first).toBeGreaterThan(0);
  expect(visited[first]).toBe(expected.root.id);
  expect(visited.slice(0, first).filter((id) => id === "main").length).toBeGreaterThan(0);
};

export const mt24: Scenario = async (page, source) => {
  const fixture = await source.load("threads");
  const held = margin(fixture);
  await openView(page, fixture, "documents");
  await press(source, root(page).getByRole("link", { name: held.document.name, exact: true }));
  for (const record of held.records.filter((record) => record.node !== held.deep.node)) {
    await expect(thread(page, record.root.id)).toContainText(record.root.words);
  }
  await expect(page.locator("[data-margin-sheet], [data-margin-column]")).toHaveCount(1);
  await selectEditorText(page, "Amber unresolved words.");
  await barAction(page, "Comment");
  await composer(page).getByRole("textbox").fill("Heath document margin comment.");
  await press(source, composer(page).getByRole("button", { name: "Send", exact: true }));
  const stored = await storedDraft(source, fixture.key, "Heath document margin comment.");
  expect(stored.anchor?.artifact_id).toBe(held.document.id);
  await expect(thread(page, stored.id)).toContainText(stored.body);
};

export const mt25: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("thread-paging");
  const reads = watchRequests(
    page,
    (request, url) => request.method() === "GET" && url.pathname.startsWith("/api/")
  );
  await openView(page, fixture, "graph");
  const more = root(page)
    .getByRole("button", { name: /(?:next 50|50 more).*?(?:left|remain)/i })
    .first();
  await expect(more).toBeVisible();
  const before = reads.filter((request) =>
    new URL(request.url()).pathname.endsWith("/tree")
  ).length;
  await press(source, more);
  await expect
    .poll(() => reads.filter((request) => new URL(request.url()).pathname.endsWith("/tree")).length)
    .toBe(before + 1);
  const post = fixture.comments.find((node) => node.parent === undefined);
  if (!post) throw new Error("paged write fixture lacks its post");
  await draft(page, row(page, post.id), post.words);
  await press(source, composer(page).getByRole("button", { name: "Send", exact: true }));
  await storedDraft(source, fixture.key, "Aspen whole comment draft.");
  expect(
    reads.filter((request) =>
      /\/(?:comments|messages)\/[^/]+/.test(new URL(request.url()).pathname)
    )
  ).toHaveLength(0);
  const owners = reads.flatMap((request) => {
    const match = /\/issues\/([^/]+)\/(?:tree|comments|messages)/.exec(
      new URL(request.url()).pathname
    );
    return match ? [match[1]] : [];
  });
  expect([...new Set(owners)]).toEqual([fixture.key]);
  await source.record(
    "outline-thread-requests",
    reads.map((request) => request.url())
  );
};

export const mt26: Scenario = async (page, source) => {
  await requireCapability(page, source, 1);
  const fixture = await source.load("outline");
  const answer = await readOutline(source, fixture.key, "spec", { frame: "1" });
  const memo = answer.nodes.find((node) => node.memo);
  if (!memo) throw new Error("canonical cold filter read has no marked memo");
  if (fixture.mode === "node") await requireCapability(page, source, 4);
  await openView(page, fixture, "spec");
  const surface = page.locator("[data-memo-surface]");
  await expect(surface).toHaveAttribute("data-memo-node-id", memo.id);
  await draft(page, surface, "Birch memo sentence.");
  await press(source, composer(page).getByRole("button", { name: "Send", exact: true }));
  const stored = await storedDraft(source, fixture.key, "Aspen whole comment draft.");
  if (fixture.mode === "document") {
    expect(stored.anchor?.artifact_id).toBe(fixture.spec.id);
    expect(stored.anchor?.block_id).toBe("memo");
  } else expect(JSON.stringify(stored.anchor)).toContain(memo.id);
  for (const width of [1440, 390]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 900 });
    await openView(page, fixture, "spec");
    await compactNavigation(page, source);
    const card = thread(page, stored.id);
    await expect(card).toContainText(stored.body);
    const mark = quoteMark(page, stored.id);
    await expect(mark).toContainText("Birch memo sentence.");
    expect(
      await mark.evaluate((element) => getComputedStyle(element).textDecorationLine)
    ).toContain("underline");
    if (width === 390) {
      expect(
        await card.evaluate((element) =>
          element.closest("[data-memo-surface]")?.getAttribute("data-memo-node-id")
        )
      ).toBe(memo.id);
    } else {
      await expect(page.getByTestId("issue-contents")).toContainText(stored.body);
    }
  }
  const browser = page.context().browser();
  if (!browser) throw new Error("cold memo proof requires a fresh browser context");
  const context = await browser.newContext({
    baseURL: new URL(page.url()).origin,
    viewport: { width: 390, height: 844 },
    hasTouch: true,
    isMobile: true,
    storageState: { cookies: await page.context().cookies(), origins: [] },
  });
  try {
    const cold = await context.newPage();
    await cold.goto(viewPath(fixture.key, "verification"));
    await expect(cold.getByTestId("issue-outline-sheet")).toHaveCount(0);
    await expect(thread(cold, stored.id)).toContainText(stored.body);
    await selectNodeText(words(cold.locator("[data-memo-surface]")), "Cedar memo sentence.");
    await expect(cold.getByRole("button", { name: "Comment", exact: true })).toBeVisible();
  } finally {
    await context.close();
  }
};

export const marginThreadCases: readonly ScenarioCase[] = [
  {
    id: "MT-01",
    run: mt01,
    base: "fails on excluding all document-anchored thread entries from every outline",
  },
  {
    id: "MT-02",
    run: mt02,
    base: "fails on quote-aligned non-overlapping threads in all six views",
  },
  { id: "MT-03", run: mt03, base: "fails on focused thread alignment in the shared outline" },
  {
    id: "MT-04",
    run: mt04,
    base: "fails on nearest drawn parent and stored-parent-only placement",
  },
  { id: "MT-05", run: mt05, base: "fails on underlined and tinted outline quote marks" },
  { id: "MT-06", run: mt06, base: "fails on thread column admission and uncovered Reply" },
  { id: "MT-07", run: mt07, base: "fails on whole inline 34-level thread from 320 px" },
  { id: "MT-08", run: mt08, base: "pending capability row 12 (D6 real 1280/928 equal-frame pair)" },
  {
    id: "MT-09",
    run: mt09,
    base: "shared card controls retained; fails on their use in redesigned outline threads",
  },
  {
    id: "MT-10",
    run: mt10,
    base: "fails on always-expanded whole threads and word-boundary quote cut",
  },
  {
    id: "MT-11",
    run: mt11,
    base: "resolved state retained; fails on resolved thread beside unresolved in outline",
  },
  {
    id: "MT-12",
    run: mt12,
    base: "document orphan notice retained; fails on deleted quoted item becoming reply row",
  },
  {
    id: "MT-13",
    run: mt13,
    base: "fails on message- and reply-rooted outline threads and message reply write",
  },
  { id: "MT-14", run: mt14, base: "fails on one agent thread record across outline hosts" },
  {
    id: "MT-15",
    run: mt15,
    base: "fails on single-node selection Comment in all six read-only views",
  },
  {
    id: "MT-16",
    run: mt16,
    base: "Documents actions retained; outline composer fails at base; native editor bar pending rows 3 and 4",
  },
  {
    id: "MT-17",
    run: mt17,
    base: "document occurrence and reply anchors run; node-anchor targets pending row 4",
  },
  { id: "MT-18", run: mt18, base: "fails on immutable reading caret and Escape to row" },
  { id: "MT-19", run: mt19, base: "fails on quote-reply composer close and new-root focus" },
  {
    id: "MT-19",
    state: "composer/send-pending",
    run: mt19SendPending,
    base: "fails on retained draft and quote with real send held",
  },
  {
    id: "MT-19",
    state: "composer/send-success",
    run: mt19SendSuccess,
    base: "fails on new thread root focus after real success",
  },
  {
    id: "MT-19",
    state: "composer/send-refused",
    run: mt19SendRefused,
    base: "real POST_DELETED refusal retained; draft/quote assertions run in outline composer",
  },
  {
    id: "MT-19",
    state: "composer/quote-changed",
    run: mt19QuoteChanged,
    base: "fails on status sentence for changed reply quote",
  },
  {
    id: "MT-19",
    state: "composer/kept-no-quote",
    run: mt19KeptNoQuote,
    base: "fails on status and reply row; injected quote-unaware request uses a real unchanged server answer",
  },
  { id: "MT-20", run: mt20, base: "pending capability row 4; D7 author-only and child-row limits" },
  {
    id: "MT-21",
    run: mt21,
    base: "fails on quote addresses choosing the drawing view and reaching deep replies",
  },
  {
    id: "MT-22",
    run: mt22,
    base: "fails on own text comments in Contents in tree order across views",
  },
  { id: "MT-23", run: mt23, base: "fails on main-column stops before margin Tab order" },
  {
    id: "MT-24",
    run: mt24,
    base: "document margin writes retained; fails on actual document opening from Documents",
  },
  { id: "MT-25", run: mt25, base: "pending capability row 1 (outline-paged thread reads)" },
  {
    id: "MT-26",
    run: mt26,
    base: "pending capability row 1; node-mode memo anchors also require row 4",
  },
];
