import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { act, waitFor, within } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";
import { MemoryRouter } from "react-router-dom";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { displayTree } from "../../__tests__/display-trees";
import { stepPageTasks } from "../../__tests__/page-tasks";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import {
  claimInboxOpenRenewal,
  InboxOpenInlinePaintOwner,
  InboxOpenPaintScope,
  renewInboxOpenBodies,
} from "../../lib/inbox-open-paint";
import { AskChoiceRow } from "../ask-body/AskOptionRow";
import { markdownText } from "../ask-body/ask-text";
import { answeredAsk, thread } from "../inbox/ask-card-fixture";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { PostBody, PostPreview } from "./PostBody";
import { installFakeParseWorker, restoreParseWorker } from "./parse-worker-fixture";
import { ReferenceHostIs } from "./reference-host";

beforeAll(warmMarkdownRenderer);
afterEach(restoreParseWorker);
// Each case renders as it would for an Inbox open that is waiting for its paint.
let releaseRenewal: (() => void) | undefined;
beforeEach(() => {
  releaseRenewal = claimInboxOpenRenewal();
});
afterEach(() => releaseRenewal?.());

function bodyOf(container: HTMLElement): HTMLElement {
  const body = container.querySelector<HTMLElement>(".dispatch-markdown");
  if (body === null) throw new Error("The body did not mount.");
  return body;
}

function witness(body: HTMLElement): HTMLElement {
  const text = body.querySelector<HTMLElement>('[elementtiming^="inbox-open:thread-1:"]');
  expect(text).not.toBeNull();
  return text as HTMLElement;
}

/** The end of the task that completed a body: its text's renewal runs then, with every other
 *  body's that completed in the same task (`renewInboxOpenContent`). */
function taskEnds(): Promise<void> {
  return act(async () => {});
}

test("a completed Inbox body marks real text, not its boundary", async () => {
  const view = render(
    <InboxOpenPaintScope threadId="thread-1">
      <MarkdownBody markdown="Selected **content**." />
    </InboxOpenPaintScope>
  );
  try {
    const body = bodyOf(view.container);
    await waitFor(() => expect(body).toHaveAttribute("data-inbox-open-body", ""));
    expect(body).not.toHaveAttribute("elementtiming");
    expect(witness(body).textContent).toBe("Selected content.");
    expect(witness(body).querySelector("strong")?.textContent).toBe("content");
    expect(body.textContent).toBe("Selected content.");
  } finally {
    view.unmount();
  }
});

for (const preservePaintedNodes of [false, true]) {
  test(`a ${preservePaintedNodes ? "preserving" : "replacing"} sliced Inbox body renews actual text only after final attachment`, async () => {
    const markdown = `First paragraph.\n\n${"- x\n".repeat(300)}`;
    const tree = displayTree(markdown);
    const tasks = stepPageTasks();
    const view = render(
      <InboxOpenPaintScope threadId="thread-1">
        <MarkdownBody markdown={markdown} preservePaintedNodes={preservePaintedNodes} tree={tree} />
      </InboxOpenPaintScope>
    );
    try {
      const body = bodyOf(view.container);
      tasks.stepUntil(() => body.querySelector("p") !== null);
      const prefix = body.querySelector("p");
      expect(body).toHaveAttribute("data-markdown-pending");
      expect(body.querySelector("[elementtiming]")).toBeNull();
      tasks.stepUntil(() => !body.hasAttribute("data-markdown-pending"));
      await taskEnds();
      expect(body.querySelectorAll("li")).toHaveLength(300);
      expect(prefix?.isConnected).toBe(false);
      expect(witness(body).textContent).toBe("First paragraph.");
      expect(witness(body)).not.toBe(prefix);
      expect(body.textContent).toBe(`First paragraph.${"x".repeat(300)}`);
    } finally {
      view.unmount();
      tasks.restore();
    }
  });
}

test("an Inbox body waits for delayed formatting before attaching its witness", async () => {
  const worker = installFakeParseWorker();
  const markdown = `Delayed content.\n\n${"body words ".repeat(250)}`;
  const view = render(
    <InboxOpenPaintScope threadId="thread-1">
      <MarkdownBody markdown={markdown} />
    </InboxOpenPaintScope>
  );
  try {
    const body = bodyOf(view.container);
    expect(body).toHaveAttribute("data-markdown-pending");
    expect(body.querySelector("[elementtiming]")).toBeNull();
    expect(body.textContent).toBe(markdown);
    await act(() => worker.answer(0));
    await waitFor(() => expect(body).not.toHaveAttribute("data-markdown-pending"));
    expect(witness(body).textContent).toBe("Delayed content.");
  } finally {
    view.unmount();
  }
});

for (const variant of ["inline", "block"] as const) {
  test(`an Inbox ${variant} body has a truthful literal fallback for a refused tree`, async () => {
    quietConsoleError();
    const view = render(
      <InboxOpenPaintScope threadId="thread-1">
        <div className="flex">
          <InboxOpenInlinePaintOwner className="min-w-0" contentKey="literal" parts={1}>
            <MarkdownBody
              markdown="Literal **source**"
              tree={{ type: "unknown_node" }}
              variant={variant}
            />
          </InboxOpenInlinePaintOwner>
        </div>
      </InboxOpenPaintScope>
    );
    try {
      const body = bodyOf(view.container);
      await waitFor(() => expect(body).toHaveAttribute("data-markdown-fallback"));
      expect(body.hasAttribute("data-inbox-open-body")).toBe(variant === "block");
      expect(body).not.toHaveAttribute("elementtiming");
      expect(witness(view.container).textContent).toBe("Literal **source**");
      expect(witness(view.container).tagName).toBe(variant === "block" ? "DIV" : "SPAN");
      expect(body.textContent).toBe("Literal **source**");
    } finally {
      view.unmount();
    }
  });
}

test("an inline Inbox body retains marks and an all-link body retains its live anchor", async () => {
  const view = render(
    <InboxOpenPaintScope threadId="thread-1">
      <div className="flex">
        <InboxOpenInlinePaintOwner className="min-w-0" contentKey="inline" parts={1}>
          <MarkdownBody markdown="Inline **words**" variant="inline" />
        </InboxOpenInlinePaintOwner>
      </div>
      <MarkdownBody markdown="[Only link](https://example.com/read)" />
    </InboxOpenPaintScope>
  );
  try {
    const [inline, linked] = view.container.querySelectorAll<HTMLElement>(".dispatch-markdown");
    await waitFor(() => expect(inline.textContent).toBe("Inline words"));
    expect(inline).not.toHaveAttribute("data-inbox-open-body");
    expect(inline.querySelector("strong")?.textContent).toBe("words");
    expect(inline.parentElement).toHaveAttribute("elementtiming");
    expect(inline.parentElement?.parentElement?.className).toBe("flex");
    const link = within(linked).getByRole("link", { name: "Only link" });
    expect(witness(linked).contains(link)).toBe(true);
    expect(link).toHaveAttribute("href", "https://example.com/read");
  } finally {
    view.unmount();
  }
});

test("a deleted Inbox post witnesses only the deletion line", async () => {
  const view = render(
    <InboxOpenPaintScope threadId="thread-1">
      <PostBody deleted={{ at: "2026-12-12T00:00:00Z", by: null }} markdown="Removed secret" />
    </InboxOpenPaintScope>
  );
  try {
    const body = view.container.querySelector<HTMLElement>("[data-inbox-open-body]");
    expect(body).not.toBeNull();
    expect(body).toHaveAttribute("data-inbox-open-body", "");
    expect(body).not.toHaveAttribute("elementtiming");
    expect(witness(body as HTMLElement).textContent).toContain("Deleted");
    expect(witness(body as HTMLElement).tagName).toBe("DIV");
    expect(witness(body as HTMLElement)).toHaveAttribute("data-post-deleted", "");
    expect(witness(body as HTMLElement).className).toContain("italic");
    expect(view.container.textContent).not.toContain("Removed secret");
  } finally {
    view.unmount();
  }
});

test("a no-markup host keeps its literal text and leaves eligibility to its owner", () => {
  const view = render(
    <InboxOpenPaintScope threadId="thread-1">
      <ReferenceHostIs host="diff">
        <MarkdownBody markdown="**literal**" />
      </ReferenceHostIs>
    </InboxOpenPaintScope>
  );
  try {
    expect(view.container.querySelector("[data-inbox-open-body]")).toBeNull();
    expect(view.container.querySelector("[elementtiming]")).toBeNull();
    expect(view.container.textContent).toBe("**literal**");
    expect(view.container.querySelector("strong")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a body outside Inbox scope keeps its existing DOM and timing behaviour", async () => {
  const view = render(
    <MarkdownBody elementTiming="existing-surface" markdown="Ordinary **body**" />
  );
  try {
    const body = bodyOf(view.container);
    await waitFor(() => expect(body.querySelector("p")?.textContent).toBe("Ordinary body"));
    expect(body).not.toHaveAttribute("data-inbox-open-body");
    expect(body).toHaveAttribute("elementtiming", "existing-surface");
    expect(body.querySelector("p")).toHaveAttribute("elementtiming", "existing-surface");
    expect(body.querySelectorAll("span")).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

test("a sliced image-only Inbox body attaches tagged real images only in the final portal commit", () => {
  const page = window as unknown as HappyDOMWindow;
  const originalURL = location.href;
  page.happyDOM.setURL("https://dispatch.test/");
  const markdown = "![shot.png](dispatch://CORE-1/artifact/shot-png@v1)\n\n".repeat(300);
  const tree = displayTree(markdown);
  const tasks = stepPageTasks();
  const view = render(
    <InboxOpenPaintScope threadId="thread-1">
      <MarkdownBody markdown={markdown} tree={tree} />
    </InboxOpenPaintScope>
  );
  try {
    const body = bodyOf(view.container);
    tasks.stepUntil(() => body.querySelector("[data-dispatch-picture]") !== null);
    expect(body).toHaveAttribute("data-markdown-pending");
    expect(body.querySelector("img, [elementtiming]")).toBeNull();
    tasks.stepUntil(() => !body.hasAttribute("data-markdown-pending"));
    const images = body.querySelectorAll("img");
    expect(images).toHaveLength(300);
    expect(body.textContent).toBe("");
    for (const image of images) {
      expect(image.getAttribute("elementtiming")).toStartWith("inbox-open:thread-1:");
    }
    const click = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
    act(() => images[0].dispatchEvent(click));
    expect(click.defaultPrevented).toBe(true);
    expect(
      document.querySelector<HTMLDialogElement>('[data-testid="picture-lightbox"]')?.open
    ).toBe(true);
  } finally {
    view.unmount();
    tasks.restore();
    page.happyDOM.setURL(originalURL);
  }
});

test("a sliced reference-only body renews its prefix and keeps live portal hosts through a later repaint", async () => {
  const ask = answeredAsk();
  const read = spyOn(api, "getAsk").mockResolvedValue(thread(ask));
  const markdown = "dispatch://CORE-1/ask/ask-1\n\n".repeat(260).trim();
  const tasks = stepPageTasks();
  const draw = (text: string) => (
    <MemoryRouter>
      <InboxOpenPaintScope threadId="thread-1">
        <MarkdownBody markdown={text} preservePaintedNodes tree={displayTree(text)} />
      </InboxOpenPaintScope>
    </MemoryRouter>
  );
  const view = render(draw(markdown));
  try {
    const body = bodyOf(view.container);
    tasks.stepUntil(() => body.querySelector("p") !== null);
    const prefix = body.querySelector("p");
    expect(body).toHaveAttribute("data-markdown-pending");
    expect(body.querySelector("[elementtiming]")).toBeNull();
    tasks.stepUntil(() => !body.hasAttribute("data-markdown-pending"));
    await taskEnds();
    expect(prefix?.isConnected).toBe(false);
    tasks.restore();
    const link = (await within(body).findAllByRole("link", { name: /^CORE-1 · question/ }))[0];
    await waitFor(() => expect(link.textContent).toContain("by"));
    expect(witness(body).contains(link)).toBe(true);
    let clicked = 0;
    link.addEventListener("click", (event) => {
      event.preventDefault();
      clicked++;
    });
    view.rerender(draw(`${markdown}\n\nA later edit.`));
    await waitFor(() => expect(body.textContent).toContain("A later edit."));
    expect(body.querySelector<HTMLElement>("a")).toBe(link);
    act(() => link.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true })));
    expect(clicked).toBe(1);
    expect(link).toHaveAttribute("href", "/issues/CORE-1/asks/ask-1");
    expect(witness(body).contains(link)).toBe(true);
  } finally {
    view.unmount();
    tasks.restore();
    read.mockRestore();
  }
});

test("a different selected result gets newly attached text rather than the prior selection's target", async () => {
  const draw = (threadId: string) => (
    <InboxOpenPaintScope threadId={threadId}>
      <MarkdownBody markdown="Same cached text." />
    </InboxOpenPaintScope>
  );
  const view = render(draw("thread-1"));
  try {
    await taskEnds();
    const first = witness(bodyOf(view.container));
    view.rerender(draw("thread-2"));
    await taskEnds();
    const body = bodyOf(view.container);
    expect(body.querySelector('[elementtiming^="inbox-open:thread-1:"]')).toBeNull();
    expect(body.querySelector('[elementtiming^="inbox-open:thread-2:"]')?.textContent).toBe(
      "Same cached text."
    );
    expect(first.isConnected).toBe(false);
  } finally {
    view.unmount();
  }
});

test("an inline option renews its blockified text holder after both parts finish without replacing its input", async () => {
  const worker = installFakeParseWorker();
  const label = `Delayed option${" words".repeat(400)}`;
  const view = render(
    <InboxOpenPaintScope threadId="thread-1">
      <AskChoiceRow
        checked={false}
        multiple={false}
        name="option"
        onChange={() => {}}
        option={{ label, description: "A **formatted** description." }}
        renderText={markdownText}
      />
    </InboxOpenPaintScope>
  );
  try {
    const input = view.getByRole("radio");
    const prefix = input.nextElementSibling;
    expect(input.closest("label")).toHaveAttribute("data-inbox-open-body", "");
    expect(prefix).not.toHaveAttribute("elementtiming");
    expect(view.container.querySelector("[data-markdown-pending]")).not.toBeNull();
    await act(() => worker.answer(0));
    await waitFor(() => expect(view.container.querySelector("[data-markdown-pending]")).toBeNull());
    expect(view.getByRole("radio")).toBe(input);
    expect(input.nextElementSibling).not.toBe(prefix);
    expect(input.nextElementSibling).toHaveAttribute("elementtiming");
    expect(input.nextElementSibling?.className).toBe("min-w-0");
    expect(input.nextElementSibling?.textContent).toBe(`${label}A formatted description.`);
  } finally {
    view.unmount();
  }
});

/** An option whose label waits for the parse worker, drawn as the selected result's. */
function delayedOption() {
  const worker = installFakeParseWorker();
  const view = render(
    <InboxOpenPaintScope threadId="thread-1">
      <AskChoiceRow
        checked={false}
        multiple={false}
        name="option"
        onChange={() => {}}
        option={{ label: `Delayed option${" words".repeat(400)}` }}
        renderText={markdownText}
      />
    </InboxOpenPaintScope>
  );
  const input = view.getByRole("radio");
  const completes = async () => {
    await act(() => worker.answer(0));
    await waitFor(() => expect(view.container.querySelector("[data-markdown-pending]")).toBeNull());
  };
  return { completes, input, view };
}

test("an inline option that completes while no open waits keeps its text holder untagged", async () => {
  releaseRenewal?.();
  releaseRenewal = undefined;
  const { completes, input, view } = delayedOption();
  try {
    const holder = input.nextElementSibling;
    await completes();
    expect(input.nextElementSibling === holder).toBe(true);
    expect(view.container.querySelector("[elementtiming]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("an inline option's tag ends with the last claim on renewal", async () => {
  const { completes, input, view } = delayedOption();
  try {
    await completes();
    const holder = input.nextElementSibling;
    expect(holder?.getAttribute("elementtiming")).toStartWith("inbox-open:thread-1:");
    releaseRenewal?.();
    releaseRenewal = undefined;
    expect(input.nextElementSibling === holder).toBe(true);
    expect(view.container.querySelector("[elementtiming]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a deleted standalone body keeps its line while previews and unscoped surfaces keep their inline DOM", () => {
  const deleted = { at: "2026-12-12T00:00:00Z", by: null };
  const view = render(
    <>
      <section data-testid="plain">
        <div>
          <PostBody deleted={deleted} markdown="" />
        </div>
      </section>
      <InboxOpenPaintScope threadId="thread-1">
        <section data-testid="scoped">
          <div>
            <PostBody deleted={deleted} markdown="" />
          </div>
        </section>
        <section data-testid="preview">
          <PostPreview deleted={deleted} lines={1} markdown="" />
        </section>
      </InboxOpenPaintScope>
    </>
  );
  try {
    const plain = view.getByTestId("plain").querySelector("[data-post-deleted]");
    const scoped = view.getByTestId("scoped").querySelector("[data-post-deleted]");
    expect(scoped?.textContent).toBe(plain?.textContent);
    expect(scoped?.className).toBe(plain?.className);
    expect(scoped?.getAttribute("data-post-deleted")).toBe("");
    expect(scoped?.tagName).toBe("DIV");
    expect(plain?.tagName).toBe("SPAN");
    expect(view.getByTestId("scoped").firstElementChild?.childNodes).toHaveLength(1);
    expect(view.getByTestId("preview").firstElementChild?.tagName).toBe("SPAN");
    expect(
      view.getByTestId("preview").querySelector("[elementtiming], [data-inbox-open-body]")
    ).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a same-element selected renewal keeps its own completed timing attribute", async () => {
  const view = render(
    <InboxOpenPaintScope threadId="thread-1">
      <MarkdownBody markdown="Selected first words." />
    </InboxOpenPaintScope>
  );
  const selection = document.getSelection();
  const reads = spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue(
    new DOMRect(0, 0, 200, 40)
  );
  try {
    await taskEnds();
    const body = bodyOf(view.container);
    const paragraph = witness(body);
    const text = paragraph.firstChild as Text;
    paragraph.style.cssText = "display:block;float:none;position:static";
    selection?.setBaseAndExtent(text, 2, text, 10);
    renewInboxOpenBodies([body]);
    await taskEnds();
    expect(witness(body)).toBe(paragraph);
    expect(paragraph.firstChild).toBe(text);
    expect(selection?.anchorNode).toBe(text);
    expect(selection?.anchorOffset).toBe(2);
    expect(selection?.focusNode).toBe(text);
    expect(selection?.focusOffset).toBe(10);
    expect(selection?.toString()).toBe("lected f");
  } finally {
    selection?.removeAllRanges();
    reads.mockRestore();
    view.unmount();
  }
});

test("a staged single paragraph keeps its completed target and the reader's already-attached range", async () => {
  const markdown = `Selected first words. ${"**later** ".repeat(350)}Completed paragraph.`;
  const tasks = stepPageTasks();
  const reads = spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue(
    new DOMRect(0, 0, 200, 40)
  );
  const view = render(
    <InboxOpenPaintScope threadId="thread-1">
      <MarkdownBody markdown={markdown} tree={displayTree(markdown)} />
    </InboxOpenPaintScope>
  );
  const selection = document.getSelection();
  try {
    const body = bodyOf(view.container);
    tasks.stepUntil(() => body.querySelector("p strong") !== null);
    const paragraph = body.querySelector("p") as HTMLElement;
    const text = paragraph.firstChild as Text;
    expect(body).toHaveAttribute("data-markdown-pending");
    selection?.setBaseAndExtent(text, 2, text, 10);
    const selected = selection?.toString();
    const active = document.activeElement;
    tasks.stepUntil(() => !body.hasAttribute("data-markdown-pending"));
    await taskEnds();
    expect(body.querySelectorAll("p")).toHaveLength(1);
    expect(witness(body)).toBe(paragraph);
    expect(paragraph.querySelectorAll("strong")).toHaveLength(350);
    expect(paragraph.firstChild).toBe(text);
    expect(paragraph.hasAttribute("style")).toBe(false);
    expect(selection?.anchorNode).toBe(text);
    expect(selection?.anchorOffset).toBe(2);
    expect(selection?.focusNode).toBe(text);
    expect(selection?.focusOffset).toBe(10);
    expect(selection?.toString()).toBe(selected);
    expect(document.activeElement).toBe(active);
  } finally {
    selection?.removeAllRanges();
    view.unmount();
    reads.mockRestore();
    tasks.restore();
  }
});

/** Each added, removed or rewritten element under `root` that carries an Element Timing
 *  identifier, until the returned read. */
function timedMutations(root: HTMLElement): () => string[] {
  const seen: string[] = [];
  const timed = (node: Node) =>
    node instanceof Element &&
    (node.hasAttribute("elementtiming") || node.querySelector("[elementtiming]") !== null);
  const note = (records: MutationRecord[]) => {
    for (const record of records) {
      if (record.type === "attributes") seen.push(`changed ${record.oldValue}`);
      for (const node of record.addedNodes) if (timed(node)) seen.push("added");
      for (const node of record.removedNodes) if (timed(node)) seen.push("removed");
    }
  };
  const observer = new MutationObserver(note);
  observer.observe(root, {
    attributeFilter: ["elementtiming"],
    attributeOldValue: true,
    childList: true,
    subtree: true,
  });
  return () => {
    note(observer.takeRecords());
    observer.disconnect();
    return seen;
  };
}

for (const preservePaintedNodes of [false, true]) {
  test(`a ${preservePaintedNodes ? "preserving" : "replacing"} Inbox body drawn again after its open moves and rewrites no timed element`, async () => {
    const draw = (reply: string) => (
      <InboxOpenPaintScope threadId="thread-1">
        <MarkdownBody
          markdown={`The turn opens with its first words.\n\n${reply}`}
          preservePaintedNodes={preservePaintedNodes}
        />
      </InboxOpenPaintScope>
    );
    const view = render(draw("A reply the refresh changes."));
    try {
      await taskEnds();
      const body = bodyOf(view.container);
      const target = witness(body);
      releaseRenewal?.();
      releaseRenewal = undefined;
      expect(target.isConnected).toBe(true);
      const mutations = timedMutations(body);
      view.rerender(draw("A reply the refresh changed."));
      await waitFor(() => expect(body.textContent).toContain("refresh changed."));
      await taskEnds();
      expect(mutations()).toEqual([]);
      expect(target.hasAttribute("elementtiming")).toBe(false);
      expect(body.querySelector("[elementtiming]")).toBeNull();
    } finally {
      view.unmount();
    }
  });
}
