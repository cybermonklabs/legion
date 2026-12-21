import { afterEach, expect, test } from "bun:test";
import { Window } from "happy-dom";
import { inboxOpenResultSelector } from "../../web/src/features/inbox/inbox-open-timing";
import {
  pressAskThreadClause,
  pressBlockClause,
  pressEndedLineClause,
  pressReferencedByClause,
  pressRequestStateClause,
  pressResultSelector,
  RESULT_COUNTS_SCRIPT,
  RESULT_SHOWN_SCRIPT,
} from "../inbox-open-press-record";

// The selector the lab reads a press's result by (the seed's rows, the probes' scope, the
// snapshots at the mark and at the bound) is the application's own, so the probe reaches every
// part the application times, an approval's Approve in the pane's head among them, with the parts
// of the same words `main` draws outside it: an Agent thread's ended line after the thread, the
// decision block whose footer holds the card, where `main` draws the question, a phone's request
// state, an ask's thread and a settled card's Referenced by.

afterEach(() => {
  Reflect.deleteProperty(globalThis, "CSS");
});

/** Runs `check` over a page holding `html`, with the browser's `CSS.escape` the application's
 *  selector calls. */
async function onPage(html: string, check: (page: Window) => void): Promise<void> {
  const page = new Window();
  try {
    Object.defineProperty(globalThis, "CSS", {
      configurable: true,
      value: { escape: (value: string) => page.CSS.escape(value) },
    });
    page.document.body.innerHTML = html;
    check(page);
  } finally {
    await page.happyDOM.abort();
  }
}

const ids = (page: Window, selector: string) =>
  [...page.document.querySelectorAll(selector)].map((element) => element.id);

test("a press's result is the application's, with main's ended line after an Agent thread, the decision block around an ask's card or by its own id, main's phone line of a request's state, and main's thread and Referenced by of an ask", async () => {
  await onPage("", (page) => {
    // The application escapes the ID; an ID that starts with a letter escapes to itself.
    for (const id of ["thread-1", "ask-1", "a1b2c3d4-0000-4000-8000-000000000001"]) {
      expect(page.CSS.escape(id)).toBe(id);
      expect(pressResultSelector(id, "thread")).toBe(
        `${inboxOpenResultSelector(id, "thread")}, ${pressEndedLineClause(id)}`
      );
      const askParts = `${pressRequestStateClause(id)}, ${pressAskThreadClause(id)}, ${pressReferencedByClause(id)}`;
      expect(pressResultSelector(id, "ask")).toBe(
        `${inboxOpenResultSelector(id, "ask")}, ${pressBlockClause(id)}, ${askParts}`
      );
      expect(pressResultSelector(id, "ask", "press-first")).toBe(
        `${inboxOpenResultSelector(id, "ask")}, ${pressBlockClause(id, "press-first")}, ${askParts}`
      );
    }
  });
});

/** The reading pane with the Agent thread `thread-1` inside `QuotableText`'s box and `line` after
 *  that box, as `ThreadBody.tsx` draws an Agent thread whose session is not in the live list. */
const endedAgentThread = (line: string) =>
  `<section id="inbox-pane"><section data-inbox-pane-scroller=""><div class="contents"><div data-inbox-thread="thread-1" id="thread"><p>The message</p></div></div>${line}</section></section>`;

test("an Agent thread's result holds the line after it that its session ended: on main's markup by the pane, on the candidate's by the application's own mark", async () => {
  await onPage(
    endedAgentThread(
      `<p class="mt-2 text-xs" data-testid="agent-session-ended" id="ended">Not in the live session list — it may have ended.</p>`
    ),
    (page) => {
      expect(ids(page, inboxOpenResultSelector("thread-1", "thread"))).toEqual(["thread"]);
      expect(ids(page, pressResultSelector("thread-1", "thread"))).toEqual(["thread", "ended"]);
      expect(ids(page, pressResultSelector("thread-2", "thread"))).toEqual([]);
    }
  );
  await onPage(
    endedAgentThread(
      `<div class="mt-2 text-xs" data-inbox-open-text="" data-inbox-thread-ended="thread-1" data-testid="agent-session-ended" id="ended">Not in the live session list — it may have ended.</div>`
    ),
    (page) => {
      const application = ids(page, inboxOpenResultSelector("thread-1", "thread"));
      expect(application).toEqual(["thread", "ended"]);
      expect(ids(page, pressResultSelector("thread-1", "thread"))).toEqual(application);
      expect(ids(page, inboxOpenResultSelector("thread-2", "thread"))).toEqual([]);
      expect(ids(page, pressResultSelector("thread-2", "thread"))).toEqual([]);
    }
  );
});

test("a result shows only where a piece of it other than the pane's head is visible", async () => {
  // The head stands outside the pane's scroller, so the page's own rule finds it visible whenever
  // the question is in the page, hidden or scrolled out of the scroller.
  await onPage(
    `<section id="inbox-pane"><header id="head"><button data-approval-request-approve="">Approve</button></header><section data-inbox-pane-scroller=""><div data-inbox-approval-question="ask-1" id="question"><p>Approve spec.md?</p></div></section></section>`,
    (page) => {
      new Function("window", RESULT_SHOWN_SCRIPT)(page);
      const shown: unknown = Reflect.get(page, "__resultShown");
      if (typeof shown !== "function") throw new Error("RESULT_SHOWN_SCRIPT installed nothing");
      const results = [...page.document.querySelectorAll(pressResultSelector("ask-1", "ask"))];
      expect(results.map((element) => element.id)).toEqual(["head", "question"]);
      const visibleIn = (ids: readonly string[]) => (element: { id: string }) =>
        ids.includes(element.id);
      expect(shown(results, visibleIn(["head"]))).toBe(false);
      expect(shown(results, visibleIn(["head", "question"]))).toBe(true);
      expect(shown(results, visibleIn(["question"]))).toBe(true);
      expect(shown([], visibleIn(["head"]))).toBe(false);
    }
  );
});

test("on main's markup an approval's result holds its question and the pane's head, where Approve stands", async () => {
  // `PaneDocument.tsx`'s `#inbox-pane` section with the head (`PaneHead`'s `<header>`) as its
  // child, and `ReadingPane.tsx`'s approval question.
  await onPage(
    `<section id="inbox-pane"><header id="head"><button data-approval-request-approve="" id="approve">Approve</button></header><section data-inbox-pane-scroller=""><div data-inbox-approval-question="ask-1" id="question"><p id="words">Approve spec.md?</p></div></section></section>`,
    (page) => {
      const result = pressResultSelector("ask-1", "ask");
      expect(ids(page, result)).toEqual(["head", "question"]);
      expect(page.document.querySelector("#approve")?.closest(result)?.id).toBe("head");
      expect(page.document.querySelector("#words")?.closest(result)?.id).toBe("question");
      expect(ids(page, pressResultSelector("ask-2", "ask"))).toEqual([]);
    }
  );
});

/** A phone's approval pane: no head, the request's question, and under the replies the box that
 *  holds the request's state line (`line`) above the document. */
const phoneApproval = (line: string) =>
  `<section id="inbox-pane"><section data-inbox-pane-scroller=""><div data-inbox-pane-content=""><div data-inbox-approval-question="ask-1" id="question"><p>Approve spec.md?</p></div><div class="min-w-0" data-approval-held=""><div>${line}<div id="document"><p>The spec.</p></div></div></div></div></section></section>`;

test("on main's markup a phone's approval result holds the request's state line, by the chip or the pill it holds, and not the document", async () => {
  // `ReadingPane.tsx`'s phone line at `main`: the first block under the replies, holding the
  // compact chip (`ApprovalChip`'s inline box around its button) or `RequestAwaits`' pill.
  for (const state of [
    `<div class="inline-flex flex-wrap items-center gap-2"><button aria-haspopup="dialog" class="inline-flex rounded-full" type="button">Approved v4</button></div>`,
    `<span class="inline-flex rounded-full" data-request-awaits="" title="Spec v4 awaits you">Spec v4</span>`,
  ]) {
    await onPage(
      phoneApproval(`<div class="mb-3 flex flex-wrap empty:hidden" id="line">${state}</div>`),
      (page) => {
        expect(ids(page, pressResultSelector("ask-1", "ask"))).toEqual(["question", "line"]);
        expect(ids(page, pressResultSelector("ask-2", "ask"))).toEqual([]);
      }
    );
  }
});

test("on the candidate's markup a phone's request state line is the application's, and main's clause adds nothing", async () => {
  await onPage(
    phoneApproval(
      `<div class="mb-3 flex flex-wrap empty:hidden" data-inbox-request-state="ask-1" id="line"><span class="inline-flex rounded-full" data-inbox-open-text="" data-request-awaits="">Spec v4</span></div>`
    ),
    (page) => {
      const application = ids(page, inboxOpenResultSelector("ask-1", "ask"));
      expect(application).toEqual(["question", "line"]);
      expect(ids(page, pressResultSelector("ask-1", "ask"))).toEqual(application);
      expect(ids(page, pressRequestStateClause("ask-1"))).toEqual([]);
    }
  );
});

test("on main's markup a decision's result is its block, the question beside the card included, and no other block: by the card it holds, or by its own id before the card comes", async () => {
  // `renderAskBlockShell`: the header and footer slots the card portals into, and the content
  // that holds the question; the node view stamps the block's id (`data-dispatch-ask-block`).
  const block = (name: string, card: string) =>
    `<section data-proof-block-type="ask" data-dispatch-ask-block="${name}" id="${name}"><div data-dispatch-ask-header=""></div><div data-proof-block-content=""><p id="${name}-question">Which reading ships?</p></div><div data-dispatch-ask-footer="">${card}</div></section>`;
  await onPage(
    `<section id="inbox-pane"><section data-inbox-pane-scroller="">${block("b1", `<article data-ask-card="ask-1" id="b1-card"></article>`)}${block("b2", `<article data-ask-card="ask-2" id="b2-card"></article>`)}</section></section>`,
    (page) => {
      const result = pressResultSelector("ask-1", "ask");
      expect(ids(page, result)).toEqual(["b1", "b1-card"]);
      expect(page.document.querySelector("#b1-question")?.closest(result)?.id).toBe("b1");
      expect(page.document.querySelector("#b2-question")?.closest(result)).toBeNull();
    }
  );
  await onPage(
    `<section id="inbox-pane"><section data-inbox-pane-scroller="">${block("b1", "")}${block("b2", "")}</section></section>`,
    (page) => {
      const result = pressResultSelector("ask-1", "ask", "b1");
      expect(ids(page, result)).toEqual(["b1"]);
      expect(page.document.querySelector("#b1-question")?.closest(result)?.id).toBe("b1");
      expect(page.document.querySelector("#b2-question")?.closest(result)).toBeNull();
      expect(ids(page, pressResultSelector("ask-1", "ask"))).toEqual([]);
    }
  );
});

test("on the candidate's markup the decision block, by its card or its own id, adds nothing to what the application's result names", async () => {
  // The candidate marks the placed block itself (`data-inbox-decision`) and its early form; while
  // the early form stands, the document's block of the same id is no part of the result.
  const pages = {
    early: `<section id="inbox-pane"><header id="head"></header><section data-inbox-pane-scroller=""><div data-inbox-pane-early=""><section data-inbox-decision="ask-1" id="early"><div data-ask-question=""><p>Which reading ships?</p></div></section></div><section data-proof-block-type="ask" data-dispatch-ask-block="press-first" id="document"><div data-dispatch-ask-header=""></div><div data-proof-block-content=""><p>Which reading ships?</p></div><div data-dispatch-ask-footer=""></div></section></section></section>`,
    placed: `<section id="inbox-pane"><header id="head"></header><section data-inbox-pane-scroller=""><div data-inbox-pane-early=""><section data-inbox-decision="ask-1" id="early"><div data-ask-question=""><p>Which reading ships?</p></div></section></div><section data-proof-block-type="ask" data-dispatch-ask-block="press-first" data-inbox-decision="ask-1" id="placed"><div data-dispatch-ask-header=""></div><div data-proof-block-content="" hidden=""><p>Which reading ships?</p></div><div data-dispatch-ask-footer=""><article data-ask-card="ask-1" id="card"></article></div></section></section></section>`,
  };
  const expected = { early: ["early"], placed: ["early", "placed", "card"] };
  for (const [form, html] of Object.entries(pages) as [keyof typeof pages, string][]) {
    await onPage(html, (page) => {
      const application = ids(page, inboxOpenResultSelector("ask-1", "ask"));
      expect(application, form).toEqual(expected[form]);
      expect(ids(page, pressResultSelector("ask-1", "ask")), form).toEqual(application);
      expect(ids(page, pressResultSelector("ask-1", "ask", "press-first")), form).toEqual(
        application
      );
    });
  }
});

/** A settled card of the ask `ask-1` as Done's plain row draws it in the reading pane: the record,
 *  a notice the card's read was not refreshed, the Referenced by block `references` and the thread
 *  `thread`, beside one another in Done's own box (`AskCard`'s settled return), the reply's words
 *  `#reply` and the reply box's Send `#send` in the thread. */
const settledCard = (references: string, thread: string) =>
  `<section id="inbox-pane"><section data-inbox-pane-scroller=""><div data-answer-card="ask-1" id="done"><article data-ask-record="ask-1" data-testid="ask-ask-1" id="record"><p>Answered</p></article><div class="flex flex-wrap items-center gap-3 text-sm" id="notice"><p class="whitespace-pre-line">Not refreshed.</p></div>${references}${thread}</div></section></section>`;

/** `AskThread`'s section for the ask `ask-1`, carrying `mark`, with one reply and the reply box. */
const askThread = (mark: string) =>
  `<section aria-label="Replies" class="mt-4 space-y-3 border-t pt-4" data-ask-thread="" data-testid="thread-ask-1" id="thread"${mark}><ul class="space-y-2"><li data-reply=""><p id="reply">Looked at it.</p></li></ul><form><fieldset><button id="send" type="submit">Send</button></fieldset></form></section>`;

/** `AskCard`'s Referenced by block, carrying `mark`, with its toggle and its open panel. */
const referencedBy = (mark: string) =>
  `<div class="mt-3" id="references"${mark}><button aria-controls="r1" aria-expanded="true" type="button">Referenced by (1)</button><section aria-label="Referenced by" id="r1"><ul><li><p id="citing">Roll out the release train</p></li></ul></section></div>`;

test("on main's markup a settled card's result holds its Referenced by and its thread beside its record, and not the notice between them", async () => {
  await onPage(settledCard(referencedBy(""), askThread("")), (page) => {
    const result = pressResultSelector("ask-1", "ask");
    expect(ids(page, result)).toEqual(["record", "references", "thread"]);
    for (const [part, holder] of [
      ["citing", "references"],
      ["reply", "thread"],
      ["send", "thread"],
    ]) {
      expect(page.document.querySelector(`#${part}`)?.closest(result)?.id, part).toBe(holder);
    }
    expect(page.document.querySelector("#notice")?.closest(result)).toBeNull();
    expect(ids(page, pressResultSelector("ask-2", "ask"))).toEqual([]);
  });
});

test("on main's markup an approval's result holds the replies under its question", async () => {
  await onPage(
    `<section id="inbox-pane"><section data-inbox-pane-scroller=""><div data-inbox-pane-content=""><div data-inbox-approval-question="ask-1" id="question"><p>Approve spec.md?</p></div><div class="mb-3 flow-root border-b pb-3">${askThread("")}</div><div class="min-w-0" data-approval-held=""><div><div id="document"><p>The spec.</p></div></div></div></div></section></section>`,
    (page) => {
      const result = pressResultSelector("ask-1", "ask");
      expect(ids(page, result)).toEqual(["question", "thread"]);
      expect(page.document.querySelector("#reply")?.closest(result)?.id).toBe("thread");
      expect(page.document.querySelector("#document")?.closest(result)).toBeNull();
      expect(ids(page, pressResultSelector("ask-2", "ask"))).toEqual([]);
    }
  );
});

test("on the candidate's markup a settled card's Referenced by and thread are the application's, and main's clauses add nothing", async () => {
  await onPage(
    settledCard(
      referencedBy(' data-inbox-ask-references="ask-1"'),
      askThread(' data-inbox-ask-thread="ask-1"')
    ),
    (page) => {
      const application = ids(page, inboxOpenResultSelector("ask-1", "ask"));
      expect(application).toEqual(["record", "references", "thread"]);
      expect(ids(page, pressResultSelector("ask-1", "ask"))).toEqual(application);
      expect(ids(page, pressAskThreadClause("ask-1"))).toEqual([]);
      expect(ids(page, pressReferencedByClause("ask-1"))).toEqual([]);
    }
  );
});

/** An open card of the ask `ask-1` holding its Referenced by toggle, shut at two citing posts, and
 *  its thread, marked as the application marks it inside an Inbox scope, with three replies behind
 *  its shut fold, one reply drawn and one stand-in for a reply still to draw. */
const openCard = `<article data-ask-card="ask-1" id="card"><div class="mt-3" id="references"><button aria-controls="r1" aria-expanded="false" type="button">Referenced by (2)</button></div><section aria-label="Replies" data-ask-thread="" data-inbox-ask-thread="ask-1" id="thread"><button aria-controls="fold" aria-expanded="false" type="button">Show 3 earlier replies</button><ul><li data-reply=""><p>Looked at it.</p></li></ul><div data-inbox-open-later=""></div></section></article>`;

test("a press whose ask thread stands inside its open card or a decision's block counts its folds, turns and stand-ins once, and only the earlier-replies fold", async () => {
  const pages = {
    block: `<section id="inbox-pane"><section data-inbox-pane-scroller=""><section data-proof-block-type="ask" data-dispatch-ask-block="ask-1" data-inbox-decision="ask-1" id="block"><div data-dispatch-ask-footer="">${openCard}</div></section></section></section>`,
    card: `<section id="inbox-pane"><section data-inbox-pane-scroller="">${openCard}</section></section>`,
  };
  const pieces = { block: ["block", "card", "thread"], card: ["card", "thread"] };
  for (const [form, html] of Object.entries(pages) as [keyof typeof pages, string][]) {
    await onPage(html, (page) => {
      new Function("window", RESULT_COUNTS_SCRIPT)(page);
      const counts: unknown = Reflect.get(page, "__resultCounts");
      if (typeof counts !== "function") throw new Error("RESULT_COUNTS_SCRIPT installed nothing");
      const results = [...page.document.querySelectorAll(pressResultSelector("ask-1", "ask"))];
      expect(
        results.map((element) => element.id),
        form
      ).toEqual(pieces[form]);
      expect(counts(results), form).toEqual({ folded: 3, standIns: 1, turns: [] });
      // A thread's turns inside a piece that another piece holds are listed once too.
      const thread = page.document.querySelector("#thread");
      thread?.insertAdjacentHTML(
        "beforeend",
        `<div data-inbox-thread-turn="t1"></div><div data-inbox-thread-turn="t2"></div>`
      );
      expect(counts(results).turns, form).toEqual(["t1", "t2"]);
    });
  }
});
