import { expect, type Locator, type Page } from "@playwright/test";
import { domainObject, holdNativeFrame, nativeFrame, type NativeFrame } from "./foundation-board-transition";
import type { NativeCheckpoint } from "./foundation-completion";
import { expectNativeBox, nativeBox, type NativePlacement } from "./foundation-native";
import type { HeaderBox, HeaderReading } from "./foundation-state-driver";

export interface BoundThreadRoot {
  readonly id: string;
  readonly resolved: boolean;
  readonly anchor: { readonly artifact_id: string; readonly mark_id: string; readonly block_id: string | null; readonly orphaned: boolean; readonly quote: string };
}

export async function bindThreadPlacement(page: Page, subject: string, roots: readonly BoundThreadRoot[], width: number, resolvedOpen: boolean) {
  const sheet = page.getByTestId("margin-sheet");
  if (width === 390) {
    const dialog = page.getByRole("dialog", { name: "Thread", exact: true });
    const header = dialog.locator(":scope > header");
    const body = dialog.locator(':scope > div[tabindex="-1"]');
    const frame = await nativeFrame(dialog);
    const back = await nativeFrame(header);
    const bodyFrame = await nativeFrame(body);
    const article = dialog.locator(`article[data-margin-item="${subject}"]`);
    const original = await nativeFrame(article);
    return { expectedOrder: roots.map((root) => root.id), placement: async (_checkpoint: NativeCheckpoint, idle: HeaderReading): Promise<NativePlacement> => {
      const current = await holdNativeFrame(dialog, frame, "Thread viewport-fixed modal");
      expectNativeBox(current.box, { x: 0, y: 0, width: current.inputs.viewport.width, height: current.inputs.viewport.height }, "Thread actual full-screen dialog edges");
      const actualHeader = await holdNativeFrame(header, back, "Thread Back/header border");
      expectNativeBox(actualHeader.box, { ...back.box, x: 0, y: 0, width: current.inputs.viewport.width }, "Thread Back/header fixed viewport origin");
      const actualBody = await holdNativeFrame(body, bodyFrame, "Thread own scroll-body insets");
      const inputs = await nativeFrame(article);
      const expectedRoot = { ...idle.absoluteRoot, x: original.unscrolled.x - inputs.inputs.scrollX, y: original.unscrolled.y - inputs.inputs.scrollY };
      expect(Math.abs(expectedRoot.x - actualBody.box.x - 16), "Thread modal source own-body horizontal inset").toBeLessThanOrEqual(1);
      return { expectedRoot, inputs: { host: "phone-thread-modal", resolvedOpen, frame: current, header: actualHeader, body: actualBody, scroll: inputs.inputs, article: "direct modal subject, never the list preview" } };
    } };
  }
  expect([1440, 1024], "Thread explicit list-host applicability").toContain(width);
  await expect(sheet).toHaveAttribute("data-expanded", "true");
  const tabChrome = sheet.getByRole("tablist").locator("xpath=..");
  const chrome = await nativeBox(tabChrome, "Thread fixed Comments chrome");
  const initialFrame = await nativeFrame(sheet);
  const shell = width === 1440 ? page.getByTestId("desktop-margin-shell") : page.getByRole("dialog", { name: "Review panel", exact: true });
  const shellFrame = await nativeFrame(shell);
  const toggle = sheet.getByRole("button", { name: /^Resolved \(/u });
  const button = await nativeBox(toggle, "Thread pre-run Resolved disclosure button");
  await expect(toggle).toHaveAttribute("aria-expanded", String(resolvedOpen));
  const review = sheet.getByRole("region", { name: "Margin review items", exact: true });
  expect(await review.getByRole("heading", { name: "Needs you", exact: true }).count(), "Thread original fixture has no undeclared ask prefix").toBe(0);
  expect(await sheet.locator('[data-testid="margin-composer"]').count(), "Thread ordinary Resolve has no independent document composer").toBe(0);
  const prefix = width === 1440 ? 16 + chrome.height + 12 : 1 + 16 + 4 + 4 + 64 + chrome.height + 12;
  const suffix = width === 1440 ? 16 : 16 + 16;
  const inset = width === 1440 ? 17 : 32;
  const listWidth = initialFrame.box.width - (width === 1440 ? 33 : 64);
  const cards: { root: BoundThreadRoot; box: HeaderBox; anchor: Locator; frame: NativeFrame; position: number; incoming: number }[] = [];
  const fullOrder: { readonly id: string; readonly position: number; readonly incoming: number }[] = [];
  for (const [incoming, root] of roots.entries()) {
    if (root.anchor.orphaned) throw new Error("This Thread fixture binds a genuinely drawn live mark, not an unbound report fallback");
    const anchor = page.locator(`[data-id="${root.anchor.mark_id}"]`).first();
    const anchorFrame = await nativeFrame(anchor);
    const position = await anchor.evaluate((element) => {
      const editor = element.closest('[contenteditable="true"]');
      if (editor === null) throw new Error("Thread live mark has no actual document editor");
      const range = document.createRange();
      range.selectNodeContents(editor);
      range.setEndBefore(element);
      return range.toString().length;
    });
    fullOrder.push({ id: root.id, position, incoming });
    const card = sheet.locator(`article[data-margin-item="${root.id}"]`);
    if (root.resolved && !resolvedOpen) continue;
    cards.push({ root, box: await nativeBox(card, `Thread genuine original member ${root.id}`), anchor, frame: anchorFrame, position, incoming });
  }
  cards.sort((left, right) => left.position - right.position || left.incoming - right.incoming);
  const subjectCard = cards.find((card) => card.root.id === subject);
  if (subjectCard === undefined) throw new Error("Thread subject is absent before its native transition");
  const expectedOrder = fullOrder.sort((left, right) => left.position - right.position || left.incoming - right.incoming).map((root) => root.id);
  const split = (moved: boolean) => ({
    open: cards.filter((card) => !(card.root.id === subject ? moved : card.root.resolved)),
    resolved: cards.filter((card) => card.root.id === subject ? moved : card.root.resolved),
  });
  const stack = (open: typeof cards, origin: number, anchors: ReadonlyMap<string, number>, wanted: boolean) => {
    let bottom = 0;
    const tops = new Map<string, number>();
    for (const card of open) {
      const top = Math.max(wanted ? (anchors.get(card.root.id) ?? origin) - origin : bottom, bottom);
      tops.set(card.root.id, top);
      bottom = top + card.box.height + 8;
    }
    return { extent: bottom, tops };
  };
  const extent = (anchored: number, resolved: typeof cards) =>
    (anchored === 0 ? 0 : anchored + 12) + button.height +
    (!resolvedOpen ? 0 : 12 + resolved.reduce((height, card) => height + card.box.height, 0) + Math.max(0, resolved.length - 1) * 12);
  return {
    expectedOrder,
    placement: async (checkpoint: NativeCheckpoint, idle: HeaderReading): Promise<NativePlacement> => {
      const moved = checkpoint === "pending" || checkpoint === "retry" || checkpoint === "done";
      const members = split(moved);
      const current = await nativeFrame(sheet);
      expect(current.inputs.pointer, "Thread actual pointer input is bound").toEqual(initialFrame.inputs.pointer);
      expect(current.inputs.font, "Thread font input is bound").toBe(initialFrame.inputs.font);
      expect(current.inputs.viewport, "Thread viewport input is bound").toEqual(initialFrame.inputs.viewport);
      const anchors = new Map<string, number>();
      for (const card of cards) {
        const actual = await holdNativeFrame(card.anchor, card.frame, `Thread independent document mark ${card.root.id}`);
        anchors.set(card.root.id, actual.box.y);
      }
      let frameTop = 0;
      let frameHeight = current.inputs.viewport.height;
      let anchored = stack(members.open, prefix, anchors, true);
      if (width === 1440) {
        await holdNativeFrame(shell, shellFrame, "Thread desktop shell column");
        expect(Math.abs(initialFrame.box.width - shellFrame.box.width), "Thread actual allocated desktop margin width").toBeLessThanOrEqual(1);
        expect(Math.abs(current.box.x - (current.inputs.viewport.width - initialFrame.box.width)), "Thread desktop last-shell-column placement").toBeLessThanOrEqual(1);
      } else {
        const cap = current.inputs.viewport.height * 0.85;
        const minimum = prefix + extent(stack(members.open, 0, anchors, false).extent, members.resolved) + suffix;
        frameHeight = Math.min(cap, minimum);
        frameTop = current.inputs.viewport.height - frameHeight;
        anchored = stack(members.open, frameTop + prefix, anchors, true);
        let natural = prefix + extent(anchored.extent, members.resolved) + suffix;
        if (natural > minimum + 1 && minimum < cap) {
          frameHeight = cap;
          frameTop = current.inputs.viewport.height - cap;
          anchored = stack(members.open, frameTop + prefix, anchors, true);
          natural = prefix + extent(anchored.extent, members.resolved) + suffix;
          expect(natural, "Thread source anchor/natural-height equation supports its cap, without filler or fitted sheet top").toBeGreaterThanOrEqual(cap - 1);
        }
        expect(Math.abs(frameHeight - Math.min(cap, natural)), "Thread independent natural-height/cap equation").toBeLessThanOrEqual(1);
        expectNativeBox(await nativeBox(shell, "Thread actual compact review dialog"), { ...shellFrame.box, x: 0, y: frameTop, width: current.inputs.viewport.width, height: frameHeight }, "Thread compact viewport-bottom frame");
      }
      expectNativeBox(current.box, { x: width === 1440 ? current.inputs.viewport.width - initialFrame.box.width : 0, y: frameTop, width: initialFrame.box.width, height: frameHeight }, "Thread independently placed list frame");
      const scroll = await sheet.evaluate((node) => ({ top: node.scrollTop, left: node.scrollLeft, scrollbar: node.getBoundingClientRect().width - node.clientWidth }));
      expect(scroll.left, "Thread list has no width normalization/horizontal reflow").toBe(0);
      const origin = { x: current.box.x + inset, y: frameTop + prefix - scroll.top };
      const actualChrome = await nativeBox(tabChrome, "Thread actual Comments chrome");
      expectNativeBox(actualChrome, { ...chrome, x: origin.x, y: frameTop + (width === 1440 ? 16 : 1 + 16 + 4 + 4 + 64) - scroll.top }, "Thread independent chrome/padding chain");
      let expectedRoot: HeaderBox | undefined;
      for (const card of members.open) {
        const top = anchored.tops.get(card.root.id);
        if (top === undefined) throw new Error("Thread anchored recurrence omitted a real member");
        const expected = { x: origin.x, y: origin.y + top, width: listWidth, height: card.root.id === subject ? idle.absoluteRoot.height : card.box.height };
        expectNativeBox(await nativeBox(sheet.locator(`article[data-margin-item="${card.root.id}"]`), "Thread actual anchored subject/sibling"), expected, "Thread source anchored recurrence");
        if (card.root.id === subject) expectedRoot = expected;
      }
      const buttonY = origin.y + (anchored.extent === 0 ? 0 : anchored.extent + 12);
      expectNativeBox(await nativeBox(toggle, "Thread actual Resolved button"), { ...button, x: origin.x, y: buttonY }, "Thread independent section-flow disclosure position");
      await expect(toggle).toHaveAttribute("aria-expanded", String(resolvedOpen));
      await expect(toggle).toHaveText(`Resolved (${roots.filter((root) => root.id === subject ? moved : root.resolved).length})`);
      if (resolvedOpen) {
        let y = buttonY + button.height + 12;
        const region = sheet.getByRole("region", { name: "Resolved", exact: true });
        expect(await region.locator("article[data-margin-item]").evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-margin-item"))), "Thread source split/comparator Resolved order").toEqual(members.resolved.map((card) => card.root.id));
        for (const card of members.resolved) {
          const expected = { x: origin.x, y, width: listWidth, height: card.root.id === subject ? idle.absoluteRoot.height : card.box.height };
          expectNativeBox(await nativeBox(region.locator(`article[data-margin-item="${card.root.id}"]`), "Thread actual resolved subject/sibling"), expected, "Thread source Resolved flow");
          if (card.root.id === subject) expectedRoot = expected;
          y += card.box.height + 12;
        }
      }
      if (expectedRoot === undefined) throw new Error("An extant Thread checkpoint lacks a source-defined destination; no missing lookup selects absence");
      return { expectedRoot, inputs: { host: width === 1440 ? "desktop-column" : "compact-expanded", resolvedOpen, allocatedFrame: initialFrame, shell: shellFrame, prefix, suffix, listWidth, chrome, button, sourceGaps: { anchored: 8, section: 12 }, frameTop, frameHeight, scroll, anchors: [...anchors], expectedOrder, open: members.open.map((card) => card.root.id), resolved: members.resolved.map((card) => card.root.id) } };
    },
  };
}

export function verifyThreadReadback(bodies: readonly unknown[], subject: Record<string, unknown>, originalList: readonly Record<string, unknown>[], expectedOrder: readonly string[]) {
  const response = domainObject(bodies[0], "Fresh individual Thread read");
  const saved = domainObject(response.comment, "Fresh Thread root");
  const list = bodies[1];
  if (!Array.isArray(list)) throw new Error("Fresh Thread owner read is not the complete comment list");
  const comments = list.map((comment) => domainObject(comment, "Fresh Thread owner member"));
  expect(comments.map((comment) => comment.id), "Thread fresh owner comment/reply identities and full order").toEqual(originalList.map((comment) => comment.id));
  expect(saved.id).toBe(subject.id);
  for (const field of ["issue_key", "artifact_id", "reply_to", "ask_id", "anchor", "body", "author", "created_at", "edited_at", "suggestion"])
    expect(saved[field], `Thread original ${field}`).toEqual(subject[field]);
  expect(saved.resolved, "Thread fresh saved resolved state").toBe(true);
  expect(saved.resolved_by, "Thread actual resolver").toEqual({ id: "alice", kind: "user" });
  expect(typeof saved.resolved_at, "Thread actual server resolution time").toBe("string");
  expect(Number.isFinite(Date.parse(String(saved.resolved_at))), "Thread resolution time parses as an actual instant").toBe(true);
  const member = comments.filter((comment) => comment.id === subject.id);
  expect(member, "Thread fresh owner subject is unique").toHaveLength(1);
  for (const field of ["id", "issue_key", "artifact_id", "reply_to", "ask_id", "anchor", "body", "author", "created_at", "edited_at", "suggestion", "resolved", "resolved_by", "resolved_at"])
    expect(member[0]?.[field], `Thread individual/owner saved ${field} agrees`).toEqual(saved[field]);
  const roots = new Map(comments.filter((comment) => comment.reply_to === null).map((comment) => [comment.id, comment]));
  const resolvedOrder = expectedOrder.filter((id) => roots.get(id)?.resolved === true);
  expect(resolvedOrder, "Thread saved split under the bound source comparator").toEqual(expectedOrder.filter((id) => id === subject.id || originalList.find((comment) => comment.id === id)?.resolved === true));
  return {
    expected: { id: subject.id, resolved: true, resolver: { id: "alice", kind: "user" }, ownerOrder: originalList.map((comment) => comment.id), resolvedOrder: expectedOrder.filter((id) => id === subject.id || originalList.find((comment) => comment.id === id)?.resolved === true) },
    actual: { id: saved.id, resolved: saved.resolved, resolver: saved.resolved_by, ownerOrder: comments.map((comment) => comment.id), resolvedOrder },
    facts: { subject: saved, sourceOrder: expectedOrder, replies: response.replies, ownerList: comments, resolvedAt: saved.resolved_at },
  };
}
