import { afterEach, expect, test } from "bun:test";
import { Window } from "happy-dom";
import { inboxOpenResultSelector } from "../../web/src/features/inbox/inbox-open-timing";
import {
  pressBlockClause,
  pressResultSelector,
  RESULT_SHOWN_SCRIPT,
} from "../inbox-open-press-record";

// The selector the lab reads a press's result by (the seed's rows, the probes' scope, the
// snapshots at the mark and at the bound) is the application's own, so the probe reaches every
// part the application times, an approval's Approve in the pane's head among them; for an ask it
// adds the decision block whose footer holds the card, where `main` draws the question.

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

test("a press's result is the application's, with the decision block around an ask's card or by its own id", async () => {
  await onPage("", (page) => {
    // The application escapes the ID; an ID that starts with a letter escapes to itself.
    for (const id of ["thread-1", "ask-1", "a1b2c3d4-0000-4000-8000-000000000001"]) {
      expect(page.CSS.escape(id)).toBe(id);
      expect(pressResultSelector(id, "thread")).toBe(inboxOpenResultSelector(id, "thread"));
      expect(pressResultSelector(id, "ask")).toBe(
        `${inboxOpenResultSelector(id, "ask")}, ${pressBlockClause(id)}`
      );
      expect(pressResultSelector(id, "ask", "press-first")).toBe(
        `${inboxOpenResultSelector(id, "ask")}, ${pressBlockClause(id, "press-first")}`
      );
    }
  });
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
