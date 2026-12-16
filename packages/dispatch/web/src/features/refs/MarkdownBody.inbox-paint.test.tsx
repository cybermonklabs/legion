import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, skipToken, useQuery } from "@tanstack/react-query";
import { act, type RenderResult, waitFor, within } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";
import { Profiler, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { displayTree } from "../../__tests__/display-trees";
import { stepPageTasks } from "../../__tests__/page-tasks";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import type { DisplayTree } from "../../api/types";
import {
  claimInboxOpenRenewal,
  InboxOpenInlinePaintOwner,
  InboxOpenPaintScope,
  recoverInboxOpenBodies,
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
import { WHOLE_TEXT } from "./task-comments";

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
      <MarkdownBody taskComments={WHOLE_TEXT} markdown="Selected **content**." />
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
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={markdown}
          preservePaintedNodes={preservePaintedNodes}
          tree={tree}
        />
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
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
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
              taskComments={WHOLE_TEXT}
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
          <MarkdownBody taskComments={WHOLE_TEXT} markdown="Inline **words**" variant="inline" />
        </InboxOpenInlinePaintOwner>
      </div>
      <MarkdownBody taskComments={WHOLE_TEXT} markdown="[Only link](https://example.com/read)" />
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
      <PostBody
        taskComments={WHOLE_TEXT}
        deleted={{ at: "2026-12-12T00:00:00Z", by: null }}
        markdown="Removed secret"
      />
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
        <MarkdownBody taskComments={WHOLE_TEXT} markdown="**literal**" />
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
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      elementTiming="existing-surface"
      markdown="Ordinary **body**"
    />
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

test("a sliced image-only Inbox body attaches real images only in the final portal commit, and its renewal tags them", async () => {
  const page = window as unknown as HappyDOMWindow;
  const originalURL = location.href;
  page.happyDOM.setURL("https://dispatch.test/");
  const markdown = "![shot.png](dispatch://CORE-1/artifact/shot-png@v1)\n\n".repeat(300);
  const tree = displayTree(markdown);
  const tasks = stepPageTasks();
  const view = render(
    <InboxOpenPaintScope threadId="thread-1">
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} tree={tree} />
    </InboxOpenPaintScope>
  );
  try {
    const body = bodyOf(view.container);
    tasks.stepUntil(() => body.querySelector("[data-dispatch-picture]") !== null);
    expect(body).toHaveAttribute("data-markdown-pending");
    expect(body.querySelector("img, [elementtiming]")).toBeNull();
    tasks.stepUntil(() => !body.hasAttribute("data-markdown-pending"));
    expect(body.querySelectorAll("img").length).toBe(300);
    expect(body.textContent).toBe("");
    // A body with no words to time renews its pictures, at the end of the task it completed in.
    await taskEnds();
    const images = body.querySelectorAll("img");
    expect(images.length).toBe(300);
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
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={text}
          preservePaintedNodes
          tree={displayTree(text)}
        />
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
      <MarkdownBody taskComments={WHOLE_TEXT} markdown="Same cached text." />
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
          <PostBody taskComments={WHOLE_TEXT} deleted={deleted} markdown="" />
        </div>
      </section>
      <InboxOpenPaintScope threadId="thread-1">
        <section data-testid="scoped">
          <div>
            <PostBody taskComments={WHOLE_TEXT} deleted={deleted} markdown="" />
          </div>
        </section>
        <section data-testid="preview">
          <PostPreview taskComments={WHOLE_TEXT} deleted={deleted} lines={1} markdown="" />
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
      <MarkdownBody taskComments={WHOLE_TEXT} markdown="Selected first words." />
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
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} tree={displayTree(markdown)} />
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
          taskComments={WHOLE_TEXT}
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

/** A reply as the selected thread's read holds it in the query cache: its words and the reading
 *  the server made of them. */
interface CachedReply {
  readonly markdown: string;
  readonly tree: DisplayTree | undefined;
}

const REPLY_KEY = ["inbox-paint", "reply"];

function cachedReply(markdown: string): CachedReply {
  return { markdown, tree: displayTree(markdown) };
}

/** A query cache that holds the selected thread's reply as `markdown`. */
function replyCache(markdown: string): QueryClient {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(REPLY_KEY, cachedReply(markdown));
  return client;
}

/** A live refresh's edit of the reply: it writes the cache, and TanStack Query tells the reply's
 *  observer, whose update React renders at once (`useSyncExternalStore`). */
function refresh(client: QueryClient, markdown: string): void {
  act(() => {
    client.setQueryData(REPLY_KEY, cachedReply(markdown));
  });
}

/** The reply drawn from the query cache, as the Inbox draws each reply of the selected thread. */
function ReplyFromCache({ preservePaintedNodes }: { preservePaintedNodes: boolean }): ReactNode {
  const { data } = useQuery<CachedReply>({ queryFn: skipToken, queryKey: REPLY_KEY });
  if (data === undefined) return null;
  return (
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={data.markdown}
      preservePaintedNodes={preservePaintedNodes}
      tree={data.tree}
    />
  );
}

function selectedReply(client: QueryClient, reply: ReactNode) {
  return (
    <QueryClientProvider client={client}>
      <InboxOpenPaintScope threadId="thread-1">{reply}</InboxOpenPaintScope>
    </QueryClientProvider>
  );
}

for (const preservePaintedNodes of [false, true]) {
  const paint = preservePaintedNodes ? "preserving" : "replacing";

  test(`a ${paint} Inbox body that a refresh edits while no open waits draws its new words in the refresh's one commit, and the next open renews them`, async () => {
    releaseRenewal?.();
    releaseRenewal = undefined;
    const client = replyCache("A reply before its edit.");
    const commits: string[] = [];
    const view = render(
      selectedReply(
        client,
        <Profiler
          id="reply"
          onRender={() =>
            commits.push(document.querySelector(".dispatch-markdown")?.textContent ?? "")
          }
        >
          <ReplyFromCache preservePaintedNodes={preservePaintedNodes} />
        </Profiler>
      )
    );
    try {
      await taskEnds();
      const body = bodyOf(view.container);
      expect(body.textContent).toBe("A reply before its edit.");
      const before = commits.length;
      refresh(client, "A reply after its edit.");
      await taskEnds();
      expect(commits.slice(before)).toEqual(["A reply after its edit."]);
      expect(bodyOf(view.container) === body).toBe(true);
      expect(body.querySelector("[elementtiming]")).toBeNull();
      releaseRenewal = claimInboxOpenRenewal();
      await rescan(body);
      expect(witness(body).textContent).toBe("A reply after its edit.");
    } finally {
      view.unmount();
    }
  });

  test(`a picture that a refresh brings into a ${paint} Inbox body while no open waits stays React's through the next open's renewal, so a later refresh removes it`, async () => {
    releaseRenewal?.();
    releaseRenewal = undefined;
    const page = window as unknown as HappyDOMWindow;
    const originalURL = location.href;
    page.happyDOM.setURL("https://dispatch.test/");
    const client = replyCache("A reply before its picture.");
    const view = render(
      selectedReply(client, <ReplyFromCache preservePaintedNodes={preservePaintedNodes} />)
    );
    try {
      await taskEnds();
      refresh(client, "![shot.png](dispatch://CORE-1/artifact/shot-png@v1)");
      await taskEnds();
      const body = bodyOf(view.container);
      expect(body.querySelectorAll("img").length).toBe(1);
      releaseRenewal = claimInboxOpenRenewal();
      await rescan(body);
      expect(body.querySelector("img")?.getAttribute("elementtiming")).toStartWith(
        "inbox-open:thread-1:"
      );
      releaseRenewal();
      releaseRenewal = undefined;
      // React removes the img it drew; a renewal that copied the picture out of its hands leaves
      // React removing an img that is no longer in the page.
      refresh(client, "A reply after its picture.");
      await taskEnds();
      expect(body.querySelector("img")).toBeNull();
      expect(body.textContent).toBe("A reply after its picture.");
    } finally {
      view.unmount();
      page.happyDOM.setURL(originalURL);
    }
  });
}

/** The next open's wait: the open before it has ended, and a new one claims renewal. */
function nextWait(): void {
  releaseRenewal?.();
  releaseRenewal = claimInboxOpenRenewal();
}

let layoutChanges = 0;
/** The rescan a result watch asks for once it has armed and finds `body` shown without a visible
 *  witness, after a page change it counted, run to the end of its batch. */
function rescan(body: Element): Promise<void> {
  layoutChanges++;
  return act(async () => recoverInboxOpenBodies([{ body }], layoutChanges));
}

const DELETED = { at: "2026-12-12T00:00:00Z", by: null };

function post(deleted: typeof DELETED | null) {
  return (
    <InboxOpenPaintScope threadId="thread-1">
      <PostBody
        taskComments={WHOLE_TEXT}
        deleted={deleted}
        markdown={deleted === null ? "Words before the delete." : ""}
      />
    </InboxOpenPaintScope>
  );
}

function deletedLine(container: HTMLElement): { body: HTMLElement; line: HTMLElement } {
  const line = container.querySelector<HTMLElement>("[data-post-deleted]");
  const body = line?.closest<HTMLElement>("[data-inbox-open-body]");
  if (line === null || body === null || body === undefined) {
    throw new Error("The deleted line did not mount in its body.");
  }
  return { body, line };
}

/** How many deleted lines left the page under `root`, until the returned read. */
function removedLines(root: HTMLElement): () => number {
  let removed = 0;
  const count = (records: MutationRecord[]) => {
    for (const record of records) {
      for (const node of record.removedNodes) {
        if (
          node instanceof Element &&
          (node.matches("[data-post-deleted]") ||
            node.querySelector("[data-post-deleted]") !== null)
        ) {
          removed++;
        }
      }
    }
  };
  const observer = new MutationObserver(count);
  observer.observe(root, { childList: true, subtree: true });
  return () => {
    count(observer.takeRecords());
    observer.disconnect();
    return removed;
  };
}

test("a deleted line that appears while no open waits carries no tag, and a renewal writes none", async () => {
  releaseRenewal?.();
  releaseRenewal = undefined;
  const view = render(post(null));
  try {
    await waitFor(() => expect(view.container.textContent).toBe("Words before the delete."));
    const timed = timedMutations(view.container);
    const removed = removedLines(view.container);
    view.rerender(post(DELETED));
    const { body, line } = deletedLine(view.container);
    expect(view.container.querySelector("[elementtiming]")).toBeNull();
    renewInboxOpenBodies([body]);
    await rescan(body);
    expect(deletedLine(view.container).line === line).toBe(true);
    expect(view.container.querySelector("[elementtiming]")).toBeNull();
    expect(removed()).toBe(0);
    expect(timed()).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a deleted line tagged while an open waits is untagged in place by the last release", async () => {
  const view = render(post(DELETED));
  try {
    const { line } = deletedLine(view.container);
    expect(line.getAttribute("elementtiming")).toStartWith("inbox-open:thread-1:");
    releaseRenewal?.();
    releaseRenewal = undefined;
    expect(line.hasAttribute("elementtiming")).toBe(false);
    expect(deletedLine(view.container).line === line).toBe(true);
  } finally {
    view.unmount();
  }
});

test("a reopen of a still-mounted deleted line renews it through the rescan, with no stale tag", async () => {
  const view = render(post(DELETED));
  try {
    const { body, line: first } = deletedLine(view.container);
    nextWait();
    expect(body.querySelector("[elementtiming]")).toBeNull();
    await rescan(body);
    const { body: after, line: fresh } = deletedLine(view.container);
    expect(after === body).toBe(true);
    expect(fresh === first).toBe(false);
    expect(first.isConnected).toBe(false);
    expect(fresh.getAttribute("elementtiming")).toStartWith("inbox-open:thread-1:");
    expect(fresh.textContent).toBe(first.textContent);
  } finally {
    view.unmount();
  }
});

test("repeated waits renew a still-mounted deleted line once each and add no elements", async () => {
  const view = render(post(DELETED));
  try {
    const { body, line } = deletedLine(view.container);
    const elements = body.querySelectorAll("*").length;
    let previous = line;
    for (let wait = 0; wait < 3; wait++) {
      nextWait();
      await rescan(body);
      const fresh = deletedLine(view.container).line;
      expect(fresh === previous).toBe(false);
      expect(fresh.hasAttribute("elementtiming")).toBe(true);
      await rescan(body);
      expect(deletedLine(view.container).line === fresh).toBe(true);
      expect(body.querySelectorAll("*").length).toBe(elements);
      previous = fresh;
    }
  } finally {
    view.unmount();
  }
});

function optionRow(label: string) {
  return (
    <InboxOpenPaintScope threadId="thread-1">
      <AskChoiceRow
        checked={false}
        multiple={false}
        name="option"
        onChange={() => {}}
        option={{ label }}
        renderText={markdownText}
      />
    </InboxOpenPaintScope>
  );
}

/** An open ask's option row, once its text completed while an open waited. */
async function completedOption(view: RenderResult) {
  const input = view.getByRole("radio");
  await waitFor(() =>
    expect(input.nextElementSibling?.getAttribute("elementtiming")).toStartWith(
      "inbox-open:thread-1:"
    )
  );
  const row = input.closest<HTMLElement>("[data-inbox-open-body]");
  if (row === null) throw new Error("The option row is no Inbox body.");
  return { holder: input.nextElementSibling as HTMLElement, input, row };
}

test("an option whose words change while no open waits keeps its text holder and writes no tag", async () => {
  const view = render(optionRow("First choice"));
  try {
    const { holder, input } = await completedOption(view);
    releaseRenewal?.();
    releaseRenewal = undefined;
    view.rerender(optionRow("Changed choice"));
    await waitFor(() => expect(input.nextElementSibling?.textContent).toBe("Changed choice"));
    await act(async () => {});
    expect(input.nextElementSibling === holder).toBe(true);
    expect(view.container.querySelector("[elementtiming]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a reopen of a still-mounted open ask renews its option's text holder through the rescan", async () => {
  const view = render(optionRow("First choice"));
  try {
    const { holder: first, input, row } = await completedOption(view);
    nextWait();
    expect(row.querySelector("[elementtiming]")).toBeNull();
    await rescan(row);
    const fresh = input.nextElementSibling;
    expect(fresh === first).toBe(false);
    expect(first.isConnected).toBe(false);
    expect(fresh?.getAttribute("elementtiming")).toStartWith("inbox-open:thread-1:");
    expect(fresh?.textContent).toBe("First choice");
    expect(view.getByRole("radio") === input).toBe(true);
  } finally {
    view.unmount();
  }
});

test("repeated waits renew a still-mounted option's text holder once each and add no elements", async () => {
  const view = render(optionRow("First choice"));
  try {
    const { holder, input, row } = await completedOption(view);
    const elements = row.querySelectorAll("*").length;
    let previous: Element | null = holder;
    for (let wait = 0; wait < 3; wait++) {
      nextWait();
      await rescan(row);
      const fresh = input.nextElementSibling;
      expect(fresh === previous).toBe(false);
      expect(fresh?.hasAttribute("elementtiming")).toBe(true);
      await rescan(row);
      expect(input.nextElementSibling === fresh).toBe(true);
      expect(row.querySelectorAll("*").length).toBe(elements);
      previous = fresh;
    }
  } finally {
    view.unmount();
  }
});

/** A result that the Inbox's selection holds or has left, as a decision block of a document is
 *  drawn whichever decision is selected: one scope element, with no thread while unselected. */
function selectable(selected: boolean, result: ReactNode) {
  return (
    <InboxOpenPaintScope threadId={selected ? "thread-1" : undefined}>{result}</InboxOpenPaintScope>
  );
}

const TWO_PARAGRAPHS = "The question opens here.\n\nIts second paragraph.";

test("a body the selection leaves keeps its painted nodes and loses only its open's marker", async () => {
  const view = render(
    selectable(true, <MarkdownBody taskComments={WHOLE_TEXT} markdown={TWO_PARAGRAPHS} />)
  );
  try {
    await taskEnds();
    const body = bodyOf(view.container);
    expect(witness(body).textContent).toBe("The question opens here.");
    const painted = [...body.childNodes];
    nextWait();
    view.rerender(
      selectable(false, <MarkdownBody taskComments={WHOLE_TEXT} markdown={TWO_PARAGRAPHS} />)
    );
    await taskEnds();
    expect(bodyOf(view.container) === body).toBe(true);
    expect(body.childNodes.length).toBe(painted.length);
    expect([...body.childNodes].every((node, index) => node === painted[index])).toBe(true);
    expect(view.container.querySelector("[data-inbox-open-body], [elementtiming]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a body the selection comes back to takes one fresh target and paints nothing again", async () => {
  const view = render(
    selectable(true, <MarkdownBody taskComments={WHOLE_TEXT} markdown={TWO_PARAGRAPHS} />)
  );
  try {
    await taskEnds();
    const body = bodyOf(view.container);
    const [opening, second] = [...body.querySelectorAll("p")];
    nextWait();
    view.rerender(
      selectable(false, <MarkdownBody taskComments={WHOLE_TEXT} markdown={TWO_PARAGRAPHS} />)
    );
    await taskEnds();
    nextWait();
    view.rerender(
      selectable(true, <MarkdownBody taskComments={WHOLE_TEXT} markdown={TWO_PARAGRAPHS} />)
    );
    await taskEnds();
    expect(body.hasAttribute("data-inbox-open-body")).toBe(true);
    await rescan(body);
    const targets = body.querySelectorAll('[elementtiming^="inbox-open:thread-1:"]');
    expect(targets.length).toBe(1);
    expect(targets[0] === opening).toBe(false);
    expect(targets[0]?.isConnected).toBe(true);
    expect(targets[0]?.textContent).toBe("The question opens here.");
    expect(body.querySelectorAll("p")[1] === second).toBe(true);
  } finally {
    view.unmount();
  }
});

test("a body painted before the selection first reaches it takes its completion's renewal then", async () => {
  const view = render(
    selectable(false, <MarkdownBody taskComments={WHOLE_TEXT} markdown={TWO_PARAGRAPHS} />)
  );
  try {
    await waitFor(() => expect(view.container.querySelectorAll("p").length).toBe(2));
    const [opening, second] = [...view.container.querySelectorAll("p")];
    expect(view.container.querySelector("[data-inbox-open-body], [elementtiming]")).toBeNull();
    view.rerender(
      selectable(true, <MarkdownBody taskComments={WHOLE_TEXT} markdown={TWO_PARAGRAPHS} />)
    );
    await taskEnds();
    const body = bodyOf(view.container);
    const targets = body.querySelectorAll('[elementtiming^="inbox-open:thread-1:"]');
    expect(targets.length).toBe(1);
    expect(targets[0] === opening).toBe(false);
    expect(targets[0]?.textContent).toBe("The question opens here.");
    expect(body.querySelectorAll("p")[1] === second).toBe(true);
  } finally {
    view.unmount();
  }
});

test("an option the selection leaves and comes back to keeps its row, and its holder renews once", async () => {
  const row = (selected: boolean) =>
    selectable(
      selected,
      <AskChoiceRow
        checked={false}
        multiple={false}
        name="option"
        onChange={() => {}}
        option={{ label: "First choice" }}
        renderText={markdownText}
      />
    );
  const view = render(row(true));
  try {
    const { holder, input, row: label } = await completedOption(view);
    const words = [...holder.childNodes];
    nextWait();
    view.rerender(row(false));
    await taskEnds();
    expect(input.closest("label") === label).toBe(true);
    expect(input.nextElementSibling === holder).toBe(true);
    expect([...holder.childNodes].every((node, index) => node === words[index])).toBe(true);
    expect(view.container.querySelector("[data-inbox-open-body], [elementtiming]")).toBeNull();
    nextWait();
    view.rerender(row(true));
    await taskEnds();
    expect(input.nextElementSibling === holder).toBe(true);
    expect(holder.hasAttribute("elementtiming")).toBe(false);
    await rescan(label);
    const fresh = input.nextElementSibling;
    expect(input.closest("label") === label).toBe(true);
    expect(fresh === holder).toBe(false);
    expect(fresh?.getAttribute("elementtiming")).toStartWith("inbox-open:thread-1:");
    expect(label.querySelectorAll('[elementtiming^="inbox-open:thread-1:"]').length).toBe(1);
  } finally {
    view.unmount();
  }
});

// A press claims renewal before the open it replaces lets go, so moving from A to B and back to A
// overlaps three opens: no moment between them has no claim.
test("a body the selection leaves while the next open waits drops its tag at once, and its own next open renews it", async () => {
  const view = render(
    selectable(true, <MarkdownBody taskComments={WHOLE_TEXT} markdown={TWO_PARAGRAPHS} />)
  );
  let releaseB: (() => void) | undefined;
  try {
    await taskEnds();
    const body = bodyOf(view.container);
    const first = witness(body);
    releaseB = claimInboxOpenRenewal();
    view.rerender(
      selectable(false, <MarkdownBody taskComments={WHOLE_TEXT} markdown={TWO_PARAGRAPHS} />)
    );
    await taskEnds();
    releaseRenewal?.();
    expect(body.querySelector("[elementtiming]")).toBeNull();
    releaseRenewal = claimInboxOpenRenewal();
    view.rerender(
      selectable(true, <MarkdownBody taskComments={WHOLE_TEXT} markdown={TWO_PARAGRAPHS} />)
    );
    await taskEnds();
    releaseB();
    releaseB = undefined;
    expect(body.querySelector("[elementtiming]")).toBeNull();
    await rescan(body);
    const targets = body.querySelectorAll('[elementtiming^="inbox-open:thread-1:"]');
    expect(targets.length).toBe(1);
    expect(targets[0] === first).toBe(false);
    expect(targets[0]?.textContent).toBe("The question opens here.");
  } finally {
    releaseB?.();
    view.unmount();
  }
});

test("an option the selection leaves and comes back to while the opens overlap renews its holder on its own next open", async () => {
  const row = (selected: boolean) =>
    selectable(
      selected,
      <AskChoiceRow
        checked={false}
        multiple={false}
        name="option"
        onChange={() => {}}
        option={{ label: "First choice" }}
        renderText={markdownText}
      />
    );
  const view = render(row(true));
  let releaseB: (() => void) | undefined;
  try {
    const { holder, input, row: label } = await completedOption(view);
    releaseB = claimInboxOpenRenewal();
    view.rerender(row(false));
    await taskEnds();
    releaseRenewal?.();
    releaseRenewal = claimInboxOpenRenewal();
    view.rerender(row(true));
    await taskEnds();
    releaseB();
    releaseB = undefined;
    expect(label.querySelector("[elementtiming]")).toBeNull();
    await rescan(label);
    const fresh = input.nextElementSibling;
    expect(fresh === holder).toBe(false);
    expect(fresh?.getAttribute("elementtiming")).toStartWith("inbox-open:thread-1:");
    expect(input.closest("label") === label).toBe(true);
  } finally {
    releaseB?.();
    view.unmount();
  }
});

test("a renewal while an Inbox body's preserving repaint is still attaching moves none of its nodes, so all of the repaint's words reach the page", async () => {
  const before = "First paragraph.\n\nAfter.";
  // More inline nodes than one task attaches, so the paragraph's new words reach it across tasks.
  const after = `${"*a* ".repeat(400).trim()}\n\nAfter.`;
  const tasks = stepPageTasks();
  const draw = (text: string) => (
    <InboxOpenPaintScope threadId="thread-1">
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={text}
        preservePaintedNodes
        tree={displayTree(text)}
      />
    </InboxOpenPaintScope>
  );
  const view = render(draw(before));
  try {
    const body = bodyOf(view.container);
    await taskEnds();
    expect(witness(body).textContent).toBe("First paragraph.");
    view.rerender(draw(after));
    const emphasis = () => body.querySelector("p")?.querySelectorAll("em").length ?? 0;
    tasks.stepUntil(() => emphasis() > 0 && emphasis() < 400);
    expect(body).toHaveAttribute("data-markdown-pending");
    // A byline settling renews the result's bodies while this one is still attaching.
    renewInboxOpenBodies([body]);
    await taskEnds();
    tasks.stepUntil(() => !body.hasAttribute("data-markdown-pending"));
    await taskEnds();
    expect([body.querySelectorAll("p").length, emphasis()]).toEqual([2, 400]);
  } finally {
    view.unmount();
    tasks.restore();
  }
});
