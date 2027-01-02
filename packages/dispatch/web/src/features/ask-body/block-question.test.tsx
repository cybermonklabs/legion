import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Ask, TextRewrite } from "@legion/contracts";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { act, render, renderHook } from "@testing-library/react";
import { createPortal } from "react-dom";
import { renderWithEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  HandBackScroll,
  useBlockDraws,
  useBlockQuestionPlacement,
  useBlockReceiptDrawn,
} from "./block-question";
import { QuestionScroll } from "./question-scroll";

beforeAll(warmMarkdownRenderer);

function blockFrame(text: string): { frame: HTMLElement; content: HTMLElement } {
  const frame = document.createElement("section");
  const content = document.createElement("div");
  content.setAttribute("data-proof-block-content", "");
  content.innerHTML = `<p>${text}</p>`;
  frame.append(content);
  document.body.append(frame);
  return { content, frame };
}

const ORIGINAL = "Should the flip audit run before the ledger moves?";
const REWRITTEN = "Run the flip audit first, or move the ledger first and audit after?";

test("off a decision block the text counts as drawn", () => {
  const { result } = renderHook(() => useBlockDraws(null, REWRITTEN));
  expect(result.current).toBe(true);
});

test("the block's text draws the rewrite only once its words are there", async () => {
  const { content, frame } = blockFrame(ORIGINAL);
  try {
    const { result } = renderHook(() => useBlockDraws(frame, REWRITTEN));
    expect(result.current).toBe(false);
    await act(async () => {
      content.innerHTML = `<p>${REWRITTEN.replace("audit", "<strong>audit</strong>")}</p>`;
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("a rewrite that only reorders the words is drawn once the block holds them in its order", async () => {
  const reordered = "the ledger moves before the flip audit should run?";
  const { content, frame } = blockFrame(ORIGINAL);
  try {
    const { result } = renderHook(() => useBlockDraws(frame, reordered));
    expect(result.current).toBe(false);
    await act(async () => {
      content.innerHTML = `<p>${reordered}</p>`;
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("a link's address and a picture are not words the block must draw", () => {
  const linked =
    "Read [the flip audit's report](https://example.test/r) ![chart](https://example.test/c.png) first.";
  const { frame } = blockFrame("Read the flip audit's report first.");
  try {
    const { result } = renderHook(() => useBlockDraws(frame, linked));
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("a change of one short number is not drawn until the block holds that number", async () => {
  const before = "Should the hold last 10 days?";
  const after = "Should the hold last 90 days?";
  const { content, frame } = blockFrame(before);
  try {
    const { result } = renderHook(() => useBlockDraws(frame, after));
    expect(result.current).toBe(false);
    await act(async () => {
      content.innerHTML = "<p>Should the hold last 90 days?</p>";
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("a change of one short word is not drawn while the old word is still there", async () => {
  const before = "Run the audit now or let it wait?";
  const after = "Run the audit now or let it run?";
  const { content, frame } = blockFrame(before);
  try {
    const { result } = renderHook(() => useBlockDraws(frame, after));
    expect(result.current).toBe(false);
    await act(async () => {
      content.innerHTML = "<p>Run the audit now or let it run?</p>";
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("the editor's new content node must draw the saved question before hand-back", async () => {
  const { frame, content } = blockFrame(ORIGINAL);
  try {
    const { result } = renderHook(() => useBlockDraws(frame, REWRITTEN));
    expect(result.current).toBe(false);
    await act(async () => {
      const replacement = content.cloneNode(false) as HTMLElement;
      replacement.textContent = REWRITTEN;
      content.replaceWith(replacement);
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("the block's options cannot make its stale question look saved", async () => {
  const before = "Should we go ahead?";
  const after = "Ship the release now?";
  const { frame, content } = blockFrame(before);
  content.insertAdjacentHTML(
    "beforeend",
    "<ul><li>Ship the release now: the export is done.</li></ul>"
  );
  try {
    const { result } = renderHook(() => useBlockDraws(frame, after));
    expect(result.current).toBe(false);
    await act(async () => {
      const replacement = content.cloneNode(true) as HTMLElement;
      const question = replacement.querySelector("p");
      if (question === null) throw new Error("the decision block has no question paragraph");
      question.textContent = after;
      content.replaceWith(replacement);
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("the current decision node must lose the repeated clause before hand-back", async () => {
  const after = "Run the *flip-audit* now. Ref: dispatch://DEMO-1";
  const before = "Run the *flip-audit* now. Run the *flip-audit* now. Ref: DEMO-1";
  const saved = "Run the *flip-audit* now. Ref: DEMO-1";
  const { frame, content } = blockFrame(saved);
  try {
    const { rerender, result } = renderHook(
      ({ editorQuestion }) => useBlockDraws(frame, after, editorQuestion),
      { initialProps: { editorQuestion: before } }
    );
    expect(result.current).toBe(false);
    await act(async () => {
      const replacement = content.cloneNode(true);
      content.replaceWith(replacement);
      rerender({ editorQuestion: saved });
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

test("shorter wording made of existing words waits for that exact order", async () => {
  const prefix = "Finding from the tester. ";
  const suffix = " Ref: dispatch://DEMO-1";
  const before = "Audit the flip first, or move the ledger first and audit after?";
  const after = "Audit first, or move first?";
  const { frame, content } = blockFrame(`${prefix}${before} Ref: DEMO-1`);
  try {
    const { result } = renderHook(() => useBlockDraws(frame, prefix + after + suffix));
    expect(result.current).toBe(false);
    await act(async () => {
      content.textContent = `${prefix}${after} Ref: DEMO-1`;
    });
    expect(result.current).toBe(true);
  } finally {
    frame.remove();
  }
});

function decisionQuestion(markdown: string): ProseMirrorNode {
  let document: ProseMirrorNode | undefined;
  const cancel = renderWithEngine(markdown, undefined, "space", "text", ({ parsed }) => {
    document = parsed;
  });
  cancel();
  if (document === undefined) throw new Error("the seeded decision question did not parse");
  return document;
}

test("an unchanged Rewrite's exact rich wording or a causal successor can take over", () => {
  const start = "2026-12-28T12:20:00.123456Z";
  const before = decisionQuestion("Read [the audit](https://example.test/old).");
  const saved = decisionQuestion("Read [the audit](https://example.test/saved).");
  const newer = decisionQuestion("Read [the audit](https://example.test/newer).");
  const ask = { block_id: "ledger", multiple: false, options: [] };
  const editor = {
    blockId: "ledger",
    document: before,
    multiple: false,
    options: [],
    text: "Read the audit.",
    witness: undefined,
  };
  const receipt = {
    block_id: "ledger",
    run_at: start,
    saved: "Read [the audit](https://example.test/saved).",
    snapshot: "AAEBAQ==",
    unchanged: true,
  };
  const { rerender, result } = renderHook(
    ({ document, applied, runAt }) =>
      useBlockReceiptDrawn(
        ask,
        {
          ...editor,
          document,
          witness: applied
            ? { contains: (snapshot) => snapshot === "AAEBAQ==", subscribe: () => () => {} }
            : undefined,
        },
        receipt,
        runAt
      ),
    { initialProps: { document: before, applied: false, runAt: start } }
  );
  expect(result.current).toBe(false);
  rerender({ document: saved, applied: false, runAt: start });
  expect(result.current).toBe(true);
  rerender({ document: newer, applied: true, runAt: "2026-12-28T12:20:00.123457Z" });
  expect(result.current).toBe(false);
  rerender({ document: newer, applied: true, runAt: start });
  expect(result.current).toBe(true);
});

type PlacementInput = Parameters<typeof useBlockQuestionPlacement>[0];

const SETTLED_AT = "2026-10-08T00:01:00Z";
const RUN_AT = "2026-10-08T00:04:00Z";
const REWRITTEN_AT = "2026-10-08T00:05:00Z";
const SNAPSHOT = "AAEBAQ==";
const AGENT_WORDS = "R3 flip audit: go with B per the train?";
const DRAFT = "Audit the flip first?";
const OPTIONS = [{ label: "Audit first" }, { label: "Move first" }];

function decisionAsk(): Ask {
  return {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: "q1",
    created_at: "2026-10-08T00:00:00Z",
    edited_at: SETTLED_AT,
    id: "ask-1",
    issue_key: "CORE-1",
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: OPTIONS,
    question: ORIGINAL,
    state: "open",
    urgency: "blocking",
    waiting_on: "human",
    waiting_on_person: "alice",
  };
}

function rewritten(at: string): TextRewrite {
  return {
    at,
    block_receipt: {
      block_id: "q1",
      run_at: RUN_AT,
      saved: REWRITTEN,
      snapshot: SNAPSHOT,
      unchanged: false,
    },
    by: "person",
    original: { body: AGENT_WORDS, options: OPTIONS },
    state: "rewritten",
  };
}

function placementPage(): { box: HTMLElement; frame: HTMLElement; settled: PlacementInput } {
  const { frame } = blockFrame(ORIGINAL);
  const slot = document.createElement("div");
  frame.append(slot);
  const box = document.createElement("div");
  box.append(document.createElement("p"));
  slot.append(box);
  return {
    box,
    frame,
    settled: {
      ask: decisionAsk(),
      draft: undefined,
      editor: {
        blockId: "q1",
        document: decisionQuestion(ORIGINAL),
        multiple: false,
        options: OPTIONS,
        text: ORIGINAL,
        witness: undefined,
      },
      growing: false,
      original: undefined,
      reducedMotion: false,
      rewrite: undefined,
      root: null,
      runAt: undefined,
      slot,
    },
  };
}

function saidBy(input: PlacementInput): PlacementInput {
  if (input.editor === undefined) throw new Error("the seeded decision has no editor question");
  return {
    ...input,
    editor: {
      ...input.editor,
      witness: { contains: (snapshot) => snapshot === SNAPSHOT, subscribe: () => () => {} },
    },
    rewrite: rewritten(REWRITTEN_AT),
  };
}

function place(first: PlacementInput) {
  return renderHook((input: PlacementInput) => useBlockQuestionPlacement(input), {
    initialProps: first,
  });
}

test("a read newer than the settled decision's stages its saved question, and a read no newer does not", () => {
  const page = placementPage();
  const placement = place(page.settled);
  try {
    expect(placement.result.current.savedQuestion).toBeUndefined();
    placement.rerender({ ...page.settled, rewrite: rewritten(SETTLED_AT) });
    expect(placement.result.current.savedQuestion).toBeUndefined();
    placement.rerender({ ...page.settled, rewrite: rewritten(REWRITTEN_AT) });
    expect(placement.result.current.savedQuestion?.words).toBe(REWRITTEN);
    expect(placement.result.current.wording).toBeUndefined();
  } finally {
    placement.unmount();
    page.frame.remove();
  }
});

test("a saved question drawn under reduced motion paints at once, and stays so when the preference changes", () => {
  const page = placementPage();
  const staged = { ...page.settled, reducedMotion: true, rewrite: rewritten(REWRITTEN_AT) };
  const placement = place(page.settled);
  try {
    placement.rerender(staged);
    expect(placement.result.current.showSaved).toBe(false);
    act(() => placement.result.current.onSavedRendered());
    expect(placement.result.current.showSaved).toBe(true);
    expect(placement.result.current.saved).toBe(true);
    placement.rerender({ ...staged, reducedMotion: false });
    expect(placement.result.current.saved).toBe(true);
  } finally {
    placement.unmount();
    page.frame.remove();
  }
});

test("a running Rewrite keeps its last frame's words through a render with no frame, and forgets them when its slot goes", () => {
  const page = placementPage();
  const running = { ...page.settled, growing: true, runAt: RUN_AT };
  const placement = place({ ...running, draft: DRAFT });
  try {
    expect(placement.result.current.wording).toBe(DRAFT);
    placement.rerender(running);
    expect(placement.result.current.wording).toBe(DRAFT);
    placement.rerender({ ...running, slot: null });
    placement.rerender(running);
    expect(placement.result.current.wording).toBeUndefined();
  } finally {
    placement.unmount();
    page.frame.remove();
  }
});

test("a finished run whose saved words the editor holds keeps drawing the run's last words until the saved ones paint", () => {
  const page = placementPage();
  const placement = place({ ...page.settled, draft: DRAFT, growing: true, runAt: RUN_AT });
  try {
    expect(placement.result.current.wording).toBe(DRAFT);
    act(() => placement.result.current.ref(page.box));
    placement.rerender(saidBy(page.settled));
    expect(placement.result.current.showSaved).toBe(false);
    expect(placement.result.current.wording).toBe(DRAFT);
  } finally {
    placement.unmount();
    page.frame.remove();
  }
});

test("under reduced motion a finished run whose saved words the editor holds hands the question back at once", () => {
  const page = placementPage();
  const placement = place({
    ...page.settled,
    draft: DRAFT,
    growing: true,
    reducedMotion: true,
    runAt: RUN_AT,
  });
  try {
    act(() => placement.result.current.ref(page.box));
    expect(placement.result.current.wording).toBe(DRAFT);
    placement.rerender({ ...saidBy(page.settled), reducedMotion: true });
    expect(placement.result.current.wording).toBeUndefined();
    expect(placement.result.current.savedQuestion).toBeUndefined();
  } finally {
    placement.unmount();
    page.frame.remove();
  }
});

test("a held question locks its options at their height once the card is there, and lets them go when the hold ends", () => {
  const page = placementPage();
  const root = document.createElement("div");
  const optionBox = document.createElement("div");
  optionBox.innerHTML = `<fieldset><input data-ask-option="" type="radio"></fieldset>`;
  optionBox.getBoundingClientRect = () => new DOMRect(0, 0, 320, 48);
  root.append(optionBox);
  document.body.append(root);
  const held = { ...page.settled, original: { body: AGENT_WORDS, options: OPTIONS } };
  const placement = place(held);
  try {
    expect(optionBox.style.overflow).toBe("");
    placement.rerender({ ...held, root });
    expect(optionBox.style.height).toBe("48px");
    expect(optionBox.style.overflow).toBe("clip");
    placement.rerender({ ...page.settled, root });
    expect(optionBox.style.height).toBe("");
    expect(optionBox.style.overflow).toBe("");
  } finally {
    placement.unmount();
    root.remove();
    page.frame.remove();
  }
});

test("options that come while the question is held are locked at their height, and let go when the hold ends", () => {
  const page = placementPage();
  const root = document.createElement("div");
  const optionBox = document.createElement("div");
  optionBox.innerHTML = `<fieldset><input data-ask-option="" type="radio"></fieldset>`;
  optionBox.getBoundingClientRect = () => new DOMRect(0, 0, 320, 48);
  document.body.append(root);
  const held = { ...page.settled, original: { body: AGENT_WORDS, options: OPTIONS }, root };
  const placement = place(held);
  try {
    root.append(optionBox);
    placement.rerender({ ...held });
    expect(optionBox.style.height).toBe("48px");
    expect(optionBox.style.overflow).toBe("clip");
    placement.rerender({ ...page.settled, root });
    expect(optionBox.style.height).toBe("");
    expect(optionBox.style.overflow).toBe("");
  } finally {
    placement.unmount();
    root.remove();
    page.frame.remove();
  }
});

function PlacedQuestion(input: PlacementInput): React.ReactNode {
  const { handBack, onSavedRendered, ref, savedQuestion, showSaved, wording } =
    useBlockQuestionPlacement(input);
  const { slot } = input;
  return (
    <>
      <HandBackScroll {...handBack} />
      <button onClick={onSavedRendered} type="button">
        saved question drawn
      </button>
      {slot === null
        ? null
        : createPortal(
            <>
              {wording === undefined ? null : (
                <div data-ask-question="" ref={ref}>
                  <p>{wording}</p>
                </div>
              )}
              {savedQuestion === undefined ? null : (
                <div
                  data-ask-question={showSaved ? "" : undefined}
                  data-ask-saved-question=""
                  hidden={!showSaved}
                  ref={showSaved ? ref : undefined}
                >
                  <p>{savedQuestion.words}</p>
                </div>
              )}
            </>,
            slot
          )}
    </>
  );
}

interface ShorteningPane {
  readonly pane: HTMLElement;
  readonly done: () => void;
}

function shorteningPane(frame: HTMLElement): ShorteningPane {
  const pane = document.createElement("div");
  pane.style.overflowY = "auto";
  pane.append(frame);
  document.body.append(pane);
  const tailHeight = (): number =>
    [...pane.children].reduce(
      (sum, child) =>
        child.getAttribute("aria-hidden") === "true"
          ? sum + (Number.parseFloat((child as HTMLElement).style.height) || 0)
          : sum,
      0
    );
  const scrollHeight = (): number =>
    (pane.querySelector("[data-ask-question]") === null ? 600 : 1000) + tailHeight();
  let top = 0;
  const clamped = (): number => {
    top = Math.min(top, Math.max(0, scrollHeight() - 200));
    return top;
  };
  Object.defineProperty(pane, "clientHeight", { configurable: true, get: () => 200 });
  Object.defineProperty(pane, "scrollHeight", { configurable: true, get: scrollHeight });
  Object.defineProperty(pane, "scrollTop", {
    configurable: true,
    get: clamped,
    set: (value: number) => {
      top = value;
      clamped();
    },
  });
  pane.scrollTo = ((options: ScrollToOptions) => {
    pane.scrollTop = options.top ?? pane.scrollTop;
  }) as typeof pane.scrollTo;
  const drawnHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get(this: HTMLElement) {
      return Number.parseFloat(this.style.height) || 0;
    },
  });
  return {
    pane,
    done: () => {
      if (drawnHeight === undefined) {
        Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
      } else {
        Object.defineProperty(HTMLElement.prototype, "offsetHeight", drawnHeight);
      }
      pane.remove();
    },
  };
}

async function nextFrames(): Promise<void> {
  await act(async () => {
    for (let frame = 0; frame < 3; frame += 1) {
      const { promise, resolve } = Promise.withResolvers<void>();
      requestAnimationFrame(() => resolve());
      await promise;
    }
  });
}

test("an instant hand-back near the end of a pane that gets shorter keeps the scroll top it had before the box left", async () => {
  const page = placementPage();
  page.box.remove();
  const { pane, done } = shorteningPane(page.frame);
  const running = {
    ...page.settled,
    draft: DRAFT,
    growing: true,
    reducedMotion: true,
    runAt: RUN_AT,
  };
  const view = render(<PlacedQuestion {...running} />);
  try {
    expect(pane.querySelector("[data-ask-question]")?.textContent).toBe(DRAFT);
    pane.scrollTop = 700;
    expect(pane.scrollTop).toBe(700);
    view.rerender(<PlacedQuestion {...saidBy(page.settled)} reducedMotion />);
    expect(pane.querySelector("[data-ask-question]")).toBeNull();
    expect(pane.scrollTop).toBe(700);
    await nextFrames();
    expect(pane.scrollTop).toBe(700);
  } finally {
    view.unmount();
    done();
  }
});

test("an animated hand-back and a swap from the saved question to a new run's words take no scroll capture", async () => {
  const captures = spyOn(QuestionScroll.prototype, "capture");
  const animated = placementPage();
  animated.box.remove();
  const running = { ...animated.settled, draft: DRAFT, growing: true, runAt: RUN_AT };
  const handBack = render(<PlacedQuestion {...running} />);
  try {
    expect(animated.frame.querySelector("[data-ask-question]")?.textContent).toBe(DRAFT);
    handBack.rerender(<PlacedQuestion {...saidBy(animated.settled)} />);
    await nextFrames();
    expect(animated.frame.querySelector("[data-ask-question]")).toBeNull();
    expect(captures).toHaveBeenCalledTimes(0);
  } finally {
    handBack.unmount();
    animated.frame.remove();
  }
  const swapped = placementPage();
  swapped.box.remove();
  const staged = { ...swapped.settled, rewrite: rewritten(REWRITTEN_AT) };
  const swap = render(<PlacedQuestion {...swapped.settled} />);
  try {
    swap.rerender(<PlacedQuestion {...staged} />);
    act(() => swap.getByRole("button", { name: "saved question drawn" }).click());
    expect(captures).toHaveBeenCalledTimes(1);
    expect(swapped.frame.querySelector("[data-ask-question]")?.textContent).toBe(REWRITTEN);
    swap.rerender(
      <PlacedQuestion {...staged} draft={DRAFT} growing runAt="2026-10-08T00:06:00Z" />
    );
    expect(swapped.frame.querySelector("[data-ask-question]")?.textContent).toBe(DRAFT);
    expect(captures).toHaveBeenCalledTimes(1);
  } finally {
    swap.unmount();
    swapped.frame.remove();
    captures.mockRestore();
  }
});
