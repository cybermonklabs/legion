import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";

import type { InboxOpenRenewalEvent } from "./browser-timing-draws";
import {
  claimInboxOpenRenewal,
  type InboxOpenRenewal,
  renewInboxOpenBodies,
  renewInboxOpenContent,
} from "./inbox-open-paint";

// Each case renews as it would for an Inbox open that is waiting for its paint.
let releaseRenewal: (() => void) | undefined;
beforeEach(() => {
  releaseRenewal = claimInboxOpenRenewal();
});
afterEach(() => releaseRenewal?.());

/** The element the batch renews `root`'s text in, once the task that queued it has ended. */
function renewed(
  root: HTMLElement,
  portalHosts: readonly HTMLElement[] = []
): Promise<HTMLElement | undefined> {
  const { promise, resolve } = Promise.withResolvers<HTMLElement | undefined>();
  renewInboxOpenContent({
    current: () => true,
    done: resolve,
    identifier: "inbox-open:thread:body",
    portalHosts,
    renewed: () => {},
    root,
  });
  return promise;
}

test("completion skips selected text and a focused portal while renewing another real block", async () => {
  const root = document.createElement("div");
  root.innerHTML = '<p>Selected words</p><p><a href="#">Focused link</a></p><p>Fresh words</p>';
  document.body.append(root);
  const [selected, focused, fresh] = Array.from(root.children);
  const text = selected.firstChild as Text;
  const link = focused.firstElementChild as HTMLAnchorElement;
  const selection = document.getSelection();
  link.focus();
  selection?.setBaseAndExtent(text, 2, text, 8);
  try {
    const target = await renewed(root, [link]);
    expect(target?.textContent).toBe("Fresh words");
    expect(target).not.toBe(fresh);
    expect(root.children[0]).toBe(selected);
    expect(root.children[1]).toBe(focused);
    expect(document.activeElement).toBe(link);
    expect(selection?.anchorNode).toBe(text);
    expect(selection?.anchorOffset).toBe(2);
    expect(selection?.focusOffset).toBe(8);
  } finally {
    selection?.removeAllRanges();
    root.remove();
  }
});

test("completion moves reference hosts with their own listeners rather than cloning them", async () => {
  const root = document.createElement("div");
  root.innerHTML = '<p><a href="#"><span>Resolved reference</span></a></p>';
  document.body.append(root);
  const old = root.firstElementChild;
  const link = root.querySelector("a") as HTMLAnchorElement;
  const host = link.firstElementChild as HTMLElement;
  let clicked = 0;
  host.addEventListener("click", () => {
    clicked++;
  });
  try {
    const target = await renewed(root, [link, host]);
    expect(target).not.toBe(old);
    expect(target?.firstElementChild).toBe(link);
    expect(link.firstElementChild).toBe(host);
    host.click();
    expect(clicked).toBe(1);
    expect(target?.textContent).toBe("Resolved reference");
  } finally {
    root.remove();
  }
});

test("completion never replaces a React-owned paragraph inside a card portal", async () => {
  const root = document.createElement("div");
  root.innerHTML = "<section><div><p>Portal text</p></div></section><p>Body text</p>";
  document.body.append(root);
  const portal = root.querySelector("section > div") as HTMLElement;
  const paragraph = portal.firstElementChild;
  try {
    const target = await renewed(root, [portal]);
    expect(target?.textContent).toBe("Body text");
    expect(portal.firstElementChild).toBe(paragraph);
    expect(paragraph).not.toHaveAttribute("elementtiming");
  } finally {
    root.remove();
  }
});

test("a body with no visible words or image gets no fabricated witness", async () => {
  const root = document.createElement("div");
  root.innerHTML = "<p> </p><hr>";
  document.body.append(root);
  try {
    expect(await renewed(root)).toBeUndefined();
    expect(root.querySelector("[elementtiming]")).toBeNull();
    expect(root.textContent).toBe(" ");
  } finally {
    root.remove();
  }
});

// Each visibility read lays out a page whose nodes moved since the last one, so a thread whose
// bodies complete in one task reads every body's target before the first body's text moves.
test("the bodies completed in one task are all read before any of them is renewed", async () => {
  const roots = [0, 1, 2].map((index) => {
    const root = document.createElement("div");
    root.innerHTML = `<p>Reply ${index} first words</p><p>Reply ${index} second words</p>`;
    document.body.append(root);
    return root;
  });
  const order: string[] = [];
  const reads = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    order.push("read");
    return new DOMRect(0, 0, 0, 0);
  });
  const replaceWith = Element.prototype.replaceWith;
  const moves = spyOn(Element.prototype, "replaceWith").mockImplementation(function (
    this: Element,
    ...nodes: (Node | string)[]
  ) {
    order.push("move");
    replaceWith.apply(this, nodes);
  });
  try {
    const targets = await Promise.all(roots.map((root) => renewed(root)));
    expect(targets.map((target) => target?.textContent)).toEqual([
      "Reply 0 first words",
      "Reply 1 first words",
      "Reply 2 first words",
    ]);
    expect(order.lastIndexOf("read")).toBeLessThan(order.indexOf("move"));
    expect(order.filter((step) => step === "move")).toHaveLength(3);
  } finally {
    reads.mockRestore();
    moves.mockRestore();
    for (const root of roots) root.remove();
  }
});

test("bodies whose completion throws leave the rest of the batch renewed, then every failure is thrown", () => {
  const roots = [0, 1, 2].map((index) => {
    const root = document.createElement("div");
    root.innerHTML = `<p>Reply ${index} words</p>`;
    document.body.append(root);
    return root;
  });
  const batches: (() => void)[] = [];
  const microtask = spyOn(globalThis, "queueMicrotask").mockImplementation((callback) => {
    batches.push(callback);
  });
  const fresh: (HTMLElement | undefined)[] = [];
  try {
    for (const [index, root] of roots.entries()) {
      renewInboxOpenContent({
        current: () => true,
        done: (target) => {
          fresh.push(target);
          if (index < 2) throw new Error(`body ${index}'s highlight failed`);
        },
        identifier: `inbox-open:thread:body-${index}`,
        portalHosts: [],
        renewed: () => {},
        root,
      });
    }
    expect(batches).toHaveLength(1);
    let thrown: unknown;
    try {
      batches[0]?.();
    } catch (error) {
      thrown = error;
    }
    expect(thrown instanceof AggregateError).toBe(true);
    expect((thrown as AggregateError).errors.map((error) => (error as Error).message)).toEqual([
      "body 0's highlight failed",
      "body 1's highlight failed",
    ]);
    expect(fresh.map((target) => target?.textContent)).toEqual([
      "Reply 0 words",
      "Reply 1 words",
      "Reply 2 words",
    ]);
  } finally {
    microtask.mockRestore();
    for (const root of roots) root.remove();
  }
});

test("a completing body whose state cannot be read, or whose nodes cannot be moved, still completes with no target", () => {
  const roots = [0, 1].map((index) => {
    const root = document.createElement("div");
    root.innerHTML = `<p>Reply ${index} words</p>`;
    document.body.append(root);
    return root;
  });
  const batches: (() => void)[] = [];
  const microtask = spyOn(globalThis, "queueMicrotask").mockImplementation((callback) => {
    batches.push(callback);
  });
  const completed: [number, HTMLElement | undefined][] = [];
  try {
    for (const [index, root] of roots.entries()) {
      renewInboxOpenContent({
        current: () => {
          if (index === 0) throw new Error("body 0's state failed");
          return true;
        },
        done: (target) => completed.push([index, target]),
        identifier: `inbox-open:thread:body-${index}`,
        portalHosts: [],
        renewed: () => {
          throw new Error(`body ${index}'s move failed`);
        },
        root,
      });
    }
    let thrown: unknown;
    try {
      batches[0]?.();
    } catch (error) {
      thrown = error;
    }
    expect((thrown as AggregateError).errors.map((error) => (error as Error).message)).toEqual([
      "body 0's state failed",
      "body 1's move failed",
    ]);
    expect(completed).toEqual([
      [0, undefined],
      [1, undefined],
    ]);
  } finally {
    microtask.mockRestore();
    for (const root of roots) root.remove();
  }
});

/** A page laid out by each element's `data-top`: 40 px tall at that top, and not laid out without
 *  one. A renewal's fresh element copies its target's attributes, so it keeps its place. */
function layOut(): () => void {
  const reads = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const top = this.getAttribute("data-top");
    return top === null ? new DOMRect(0, 0, 0, 0) : new DOMRect(0, Number(top), 200, 40);
  });
  return () => reads.mockRestore();
}

/** A renewal of `root` that records each element it was handed, as the Markdown body keeps the
 *  last one (`useRenderedMarkdown`): the element before it loses its identifier. */
function trackedRenewal(root: HTMLElement, current = () => true) {
  const handed: (HTMLElement | undefined)[] = [];
  const renewal: InboxOpenRenewal = {
    current,
    done: (fresh) => {
      if (handed.at(-1) !== fresh) handed.at(-1)?.removeAttribute("elementtiming");
      handed.push(fresh);
    },
    identifier: "inbox-open:thread:body",
    portalHosts: [],
    renewed: () => {},
    root,
  };
  return { handed, renewal };
}

/** The end of the task: every batch queued in it has run. */
async function batchesRun(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  queueMicrotask(resolve);
  await promise;
  await Promise.resolve();
}

// The fresh element and every node moved into it stay inside a selection whose ends are outside
// the block, so a reader's select-all neither keeps the body from its witness nor changes.
test("completion renews a block a select-all covers and leaves the selection where it stood", async () => {
  const root = document.createElement("div");
  root.innerHTML = "<p>First words</p><p>Second words</p>";
  document.body.append(root);
  const selection = document.getSelection();
  selection?.selectAllChildren(document.body);
  const ends = [
    selection?.anchorNode,
    selection?.anchorOffset,
    selection?.focusNode,
    selection?.focusOffset,
  ];
  try {
    const target = await renewed(root);
    expect(target?.textContent).toBe("First words");
    expect(target?.getAttribute("elementtiming")).toBe("inbox-open:thread:body");
    expect([
      selection?.anchorNode,
      selection?.anchorOffset,
      selection?.focusNode,
      selection?.focusOffset,
    ]).toEqual(ends);
    expect(selection?.containsNode(target as HTMLElement)).toBe(true);
  } finally {
    selection?.removeAllRanges();
    root.remove();
  }
});

// Replacing a block that a selection ends just after moves that end in front of the fresh block.
test("completion skips the block a selection ends just after and renews the next one", async () => {
  const root = document.createElement("div");
  root.innerHTML = "<p>Selected block</p><p>Next block</p>";
  document.body.append(root);
  const [selected] = Array.from(root.children);
  const selection = document.getSelection();
  selection?.setBaseAndExtent(root, 0, root, 1);
  try {
    const target = await renewed(root);
    expect(target?.textContent).toBe("Next block");
    expect(root.firstElementChild).toBe(selected);
    expect([
      selection?.anchorNode,
      selection?.anchorOffset,
      selection?.focusNode,
      selection?.focusOffset,
    ]).toEqual([root, 0, root, 1]);
  } finally {
    selection?.removeAllRanges();
    root.remove();
  }
});

test("a renewal whose body was detached when its batch ran renews the body once a watch finds it shown", async () => {
  const root = document.createElement("div");
  root.innerHTML = "<p>Words of a body moved while it completed</p>";
  const { handed, renewal } = trackedRenewal(root);
  renewInboxOpenContent(renewal);
  await batchesRun();
  expect(handed).toEqual([]);
  document.body.append(root);
  try {
    renewInboxOpenBodies([root]);
    await batchesRun();
    expect(handed).toHaveLength(1);
    expect(handed[0]?.isConnected).toBe(true);
    expect(handed[0]?.textContent).toBe("Words of a body moved while it completed");
    expect(handed[0]?.getAttribute("elementtiming")).toBe("inbox-open:thread:body");
  } finally {
    root.remove();
  }
});

// An open's record of renewals tells a body whose completion came while it was off the page from
// one with nothing to time.
test("a claim's journal names each renewal's reason and what it did, until the claim ends", async () => {
  const events: InboxOpenRenewalEvent[] = [];
  const release = claimInboxOpenRenewal((event) => events.push(event));
  const named = (root: HTMLElement, name: string): InboxOpenRenewal => ({
    ...trackedRenewal(root).renewal,
    identifier: `inbox-open:thread:${name}`,
  });
  const detached = document.createElement("div");
  detached.innerHTML = "<p>Words of a body moved while it completed</p>";
  const empty = document.createElement("div");
  empty.innerHTML = "<p> </p><hr>";
  document.body.append(empty);
  try {
    renewInboxOpenContent(named(detached, "detached"));
    renewInboxOpenContent(named(empty, "empty"));
    await batchesRun();
    document.body.append(detached);
    renewInboxOpenBodies([detached]);
    await batchesRun();
    release();
    renewInboxOpenBodies([detached]);
    await batchesRun();
    expect(
      events.map(({ identifier, outcome, reason }) => ({ identifier, outcome, reason }))
    ).toEqual([
      { identifier: "inbox-open:thread:detached", outcome: "detached", reason: "complete" },
      { identifier: "inbox-open:thread:empty", outcome: "no_target", reason: "complete" },
      { identifier: "inbox-open:thread:detached", outcome: "moved", reason: "ready" },
    ]);
  } finally {
    release();
    detached.remove();
    empty.remove();
  }
});

test("a body renewed again takes its first visible block, unless its renewal was superseded", async () => {
  const restore = layOut();
  const root = document.createElement("div");
  root.setAttribute("data-top", "0");
  root.innerHTML = '<p data-top="0">Opening line</p><p data-top="60">Long paragraph</p>';
  document.body.append(root);
  let current = true;
  const { handed, renewal } = trackedRenewal(root, () => current);
  try {
    renewInboxOpenContent(renewal);
    await batchesRun();
    const first = handed[0];
    expect(first?.textContent).toBe("Opening line");
    // The pane scrolls the opening line out above its top.
    first?.setAttribute("data-top", "-100");
    renewInboxOpenBodies([root]);
    await batchesRun();
    expect(handed).toHaveLength(2);
    expect(handed[1]?.textContent).toBe("Long paragraph");
    expect(handed[1]?.getAttribute("elementtiming")).toBe("inbox-open:thread:body");
    expect(first?.hasAttribute("elementtiming")).toBe(false);
    current = false;
    handed[1]?.setAttribute("data-top", "-100");
    renewInboxOpenBodies([root]);
    await batchesRun();
    expect(handed).toHaveLength(2);
  } finally {
    restore();
    root.remove();
  }
});

for (const mode of ["selection", "focused caret"] as const) {
  test(`completion keeps the only paragraph's target and reader ${mode} unchanged`, async () => {
    const restore = layOut();
    const root = document.createElement("div");
    root.className = "dispatch-markdown";
    root.setAttribute("data-top", "0");
    root.innerHTML = `<p tabindex="-1">Selected first words ${"<em>later</em> ".repeat(260)}</p>`;
    document.body.append(root);
    const paragraph = root.firstElementChild as HTMLElement;
    paragraph.setAttribute("data-top", "0");
    paragraph.style.cssText = "float:none;position:static;display:block !important";
    const text = paragraph.firstChild as Text;
    const original = root.innerHTML;
    const selection = document.getSelection();
    if (mode === "focused caret") paragraph.focus({ preventScroll: true });
    selection?.setBaseAndExtent(text, 2, text, mode === "selection" ? 10 : 2);
    const selected = selection?.toString();
    const active = document.activeElement;
    try {
      const target = await renewed(root);
      expect(target).toBe(paragraph);
      expect(target?.textContent).toBe(`Selected first words ${"later ".repeat(260)}`);
      expect(target?.getAttribute("elementtiming")).toBe("inbox-open:thread:body");
      target?.removeAttribute("elementtiming");
      expect(root.innerHTML).toBe(original);
      expect(root.firstElementChild).toBe(paragraph);
      expect(paragraph.firstChild).toBe(text);
      expect(selection?.anchorNode).toBe(text);
      expect(selection?.anchorOffset).toBe(2);
      expect(selection?.focusNode).toBe(text);
      expect(selection?.focusOffset).toBe(mode === "selection" ? 10 : 2);
      expect(selection?.toString()).toBe(selected);
      expect(document.activeElement).toBe(active);
    } finally {
      restore();
      selection?.removeAllRanges();
      root.remove();
    }
  });
}

test("a protected paragraph with an excluded layout keeps its DOM, style and reader state", async () => {
  const restore = layOut();
  const root = document.createElement("div");
  root.className = "dispatch-markdown";
  root.setAttribute("data-top", "0");
  root.innerHTML = '<p style="display:inline-block">Selected first words</p>';
  document.body.append(root);
  const paragraph = root.firstElementChild as HTMLElement;
  paragraph.setAttribute("data-top", "0");
  const text = paragraph.firstChild as Text;
  const selection = document.getSelection();
  selection?.setBaseAndExtent(text, 2, text, 10);
  const original = root.innerHTML;
  try {
    expect(root.getBoundingClientRect().height).toBeGreaterThan(0);
    expect(paragraph.getBoundingClientRect().height).toBeGreaterThan(0);
    expect(await renewed(root)).toBeUndefined();
    expect(root.innerHTML).toBe(original);
    expect(paragraph.firstChild).toBe(text);
    expect(selection?.anchorNode).toBe(text);
    expect(selection?.anchorOffset).toBe(2);
    expect(selection?.focusNode).toBe(text);
    expect(selection?.focusOffset).toBe(10);
    expect(selection?.toString()).toBe("lected f");
  } finally {
    restore();
    selection?.removeAllRanges();
    root.remove();
  }
});

for (const shape of [
  {
    name: "nested paragraph",
    html: "<blockquote><p data-protected>Selected first words</p></blockquote>",
    style: "float:none;position:static",
  },
  {
    name: "list item",
    html: "<ul><li data-protected>Selected first words</li></ul>",
    style: "float:none;position:static",
  },
  {
    name: "heading",
    html: "<h2 data-protected>Selected first words</h2>",
    style: "float:none;position:static",
  },
  {
    name: "code block",
    html: "<pre data-protected>Selected first words</pre>",
    style: "overflow-x:auto",
  },
  {
    name: "table cell",
    html: "<table><tbody><tr><td data-protected>Selected first words</td></tr></tbody></table>",
    style: "padding:6px",
    cell: true,
  },
  {
    name: "table header cell",
    html: "<table><thead><tr><th data-protected>Selected first words</th></tr></thead></table>",
    style: "padding:6px",
    cell: true,
  },
]) {
  for (const protection of ["selection", "focused caret"] as const) {
    test(`a protected ${shape.name} keeps a real timing target while retaining its ${protection}`, async () => {
      const restore = layOut();
      const root = document.createElement("div");
      root.className = "dispatch-markdown";
      root.setAttribute("data-top", "0");
      root.innerHTML = shape.html;
      document.body.append(root);
      const holder = root.querySelector<HTMLElement>("[data-protected]") as HTMLElement;
      holder.setAttribute("data-top", "0");
      holder.tabIndex = -1;
      holder.style.cssText = shape.style;
      // The DOM stand-in drops `display: table-cell`; Chromium computes it for a cell.
      const computed = window.getComputedStyle.bind(window);
      const styles =
        "cell" in shape
          ? spyOn(window, "getComputedStyle").mockImplementation((element, pseudo) =>
              element === holder
                ? ({ display: "table-cell" } as CSSStyleDeclaration)
                : computed(element, pseudo)
            )
          : undefined;
      const text = holder.firstChild as Text;
      const selection = document.getSelection();
      if (protection === "focused caret") holder.focus({ preventScroll: true });
      selection?.setBaseAndExtent(text, 2, text, protection === "selection" ? 10 : 2);
      const active = document.activeElement;
      const selected = selection?.toString();
      const original = root.innerHTML;
      try {
        const target = await renewed(root);
        expect(target?.isConnected).toBe(true);
        expect(holder.contains(target as HTMLElement)).toBe(true);
        expect(target?.textContent).toBe("Selected first words");
        expect(target?.getAttribute("elementtiming")).toBe("inbox-open:thread:body");
        target?.removeAttribute("elementtiming");
        expect(root.innerHTML).toBe(original);
        expect(selection?.anchorNode).toBe(text);
        expect(selection?.anchorOffset).toBe(2);
        expect(selection?.focusNode).toBe(text);
        expect(selection?.focusOffset).toBe(protection === "selection" ? 10 : 2);
        expect(selection?.toString()).toBe(selected);
        expect(document.activeElement).toBe(active);
      } finally {
        selection?.removeAllRanges();
        styles?.mockRestore();
        restore();
        root.remove();
      }
    });
  }
}

test("only the last claim's release untags the renewal's targets", async () => {
  const root = document.createElement("div");
  root.innerHTML = "<p>The completed body.</p>";
  document.body.append(root);
  const releaseSecond = claimInboxOpenRenewal();
  try {
    const target = await renewed(root);
    expect(target?.getAttribute("elementtiming")).toBe("inbox-open:thread:body");
    releaseRenewal?.();
    releaseRenewal = undefined;
    expect(target?.getAttribute("elementtiming")).toBe("inbox-open:thread:body");
    releaseSecond();
    expect(target?.hasAttribute("elementtiming")).toBe(false);
    expect(target?.isConnected).toBe(true);
    expect(target?.textContent).toBe("The completed body.");
  } finally {
    releaseSecond();
    root.remove();
  }
});

test("a later wait renews words in no text block through the earlier wrapper, not inside it", async () => {
  const root = document.createElement("div");
  root.textContent = "Words in no block.";
  document.body.append(root);
  try {
    const first = await renewed(root);
    expect(first?.parentElement === root).toBe(true);
    releaseRenewal?.();
    releaseRenewal = claimInboxOpenRenewal();
    renewInboxOpenBodies([root]);
    await Promise.resolve();
    await Promise.resolve();
    expect(root.children.length).toBe(1);
    const fresh = root.firstElementChild;
    expect(fresh === first).toBe(false);
    expect(fresh?.children.length).toBe(0);
    expect(fresh?.getAttribute("elementtiming")).toBe("inbox-open:thread:body");
    expect(root.textContent).toBe("Words in no block.");
  } finally {
    root.remove();
  }
});
