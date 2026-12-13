import { expect, spyOn, test } from "bun:test";

import { renewInboxOpenContent } from "./inbox-open-paint";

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
