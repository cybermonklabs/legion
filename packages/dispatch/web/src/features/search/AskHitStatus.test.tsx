import { afterEach, beforeAll, expect, test } from "bun:test";
import { cleanup, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import type { DisplayTree, SearchAsk } from "../../api/types";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { EMPTY_CUT, WHOLE_TEXT } from "../refs/task-comments";
import { COMMENT, formTree, withoutFormComments } from "../refs/task-form-drawing-fixture";
import { treeHead } from "../refs/tree-fragment";
import { ANSWER_PREVIEW_CHARS, AskHitStatus } from "./AskHitStatus";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

// A hit's `Chose …` draws each label from the tree the hit carries beside it, at the label's own
// index (`search-ask-chosen-options`), and parses nothing: the trees here read `Bronze` and
// `Iron` where the labels' markdown says `Brass` and `Steel`, so a line that parsed its labels,
// or took one label's tree for another, would show other words.
test("an ask hit's chosen options are drawn from the trees of their labels", async () => {
  const ask = {
    answer: {
      at: "2026-10-08T03:00:00Z",
      selected: ["**Brass** it", "Steel"],
      selected_trees: [displayTree("**Bronze** it"), displayTree("Iron")],
      text: null,
      user: "alice",
    },
    state: "answered",
  } as unknown as SearchAsk;
  const view = render(
    <MemoryRouter>
      <AskHitStatus ask={ask} muted={false} />
    </MemoryRouter>
  );
  try {
    await waitFor(() => expect(view.container.textContent).toContain("Chose Bronze it, Iron"));
    expect(view.container.querySelector("strong")?.textContent).toBe("Bronze");
  } finally {
    view.unmount();
  }
});

/** A paragraph of words `length` characters long, for an answer whose head the cut ends in. */
function wordsParagraph(length: number): DisplayTree {
  const text = "word ".repeat(Math.ceil(length / 5)).slice(0, length);
  return { content: [{ text, type: "text" }], type: "paragraph" };
}

/** A document holding `blocks`, each a run of top-level blocks, one run after another. */
function documentOf(...blocks: DisplayTree[][]): DisplayTree {
  return { content: blocks.flat(), type: "doc" };
}

/** The top-level blocks of the tree pmdoc's generator recorded for the file `name`. */
function blocksOf(name: string): DisplayTree[] {
  return formTree(name).content as DisplayTree[];
}

/** The markup of the first preview under `container`, once it holds any text. */
function previewMarkup(container: HTMLElement): Promise<string> {
  return waitFor(() => {
    const found = container.querySelector("[data-markdown-preview]");
    expect(found?.textContent ?? "").not.toBe("");
    return (found as HTMLElement).innerHTML;
  });
}

/** What an answered ask hit whose answer reads `whole` draws as the start of its answer, and
 *  whether `whole` reads as it did before. */
async function answerPreview(whole: DisplayTree): Promise<{ html: string; kept: boolean }> {
  const before = structuredClone(whole);
  const answer = {
    at: "2026-10-08T03:00:00Z",
    selected: [],
    text: "An answer.",
    text_tree: whole,
    user: "alice",
  };
  const ask = { answer, state: "answered" } as unknown as SearchAsk;
  const view = render(
    <MemoryRouter>
      <AskHitStatus ask={ask} muted={false} />
    </MemoryRouter>
  );
  try {
    const html = await previewMarkup(view.container);
    return { html, kept: Bun.deepEquals(whole, before, true) };
  } finally {
    view.unmount();
  }
}

/** What a preview draws of `tree`, the reference of a row: as a whole text, or as a cut whose
 *  scope names no comment. */
async function referencePreview(tree: DisplayTree, cut: boolean): Promise<string> {
  const view = render(
    <MemoryRouter>
      <MarkdownPreview
        lines={3}
        markdown="An answer."
        taskComments={cut ? EMPTY_CUT : WHOLE_TEXT}
        tree={tree}
      />
    </MemoryRouter>
  );
  try {
    return await previewMarkup(view.container);
  } finally {
    view.unmount();
  }
}

// The start of an answer is a cut of its text (`treeHead`), which can drop the task around a
// comment or the words after it. So the hit classifies the whole answer, and hides only those of
// the form's comments that the head still holds (`useAnswerHeadScope`).
test("an ask hit's answer of the task form draws the task with its comment hidden", async () => {
  const whole = formTree("task-form-checked-heading");
  expect(treeHead(whole, ANSWER_PREVIEW_CHARS)).toBe(whole);
  const drawn = await answerPreview(whole);
  expect(drawn.html).toBe(await referencePreview(withoutFormComments(whole), false));
  expect(drawn.html).not.toContain("&lt;!--");
  expect(drawn.kept, "the answer's tree reads as it did before").toBe(true);
});

test("an ask hit's answer whose head keeps a comment and cuts the words after it draws the comment", async () => {
  // A paragraph that fills the head but one character, then `- [x] <!-- --> AFTER`: the head keeps
  // the comment alone in the task's paragraph and drops ` AFTER`, so the head looks like the form,
  // and the whole answer says it is not.
  const whole = documentOf(
    [wordsParagraph(ANSWER_PREVIEW_CHARS - 1)],
    blocksOf("inline-drawing-after-checked")
  );
  const head = treeHead(whole, ANSWER_PREVIEW_CHARS);
  expect(JSON.stringify(head)).not.toContain("AFTER");
  expect(JSON.stringify(head)).toContain(COMMENT);
  const drawn = await answerPreview(whole);
  expect(drawn.html).toBe(await referencePreview(head, true));
  expect(drawn.html, "the head read as a whole text would hide it").not.toBe(
    await referencePreview(head, false)
  );
  expect(drawn.html).toContain("&lt;!-- --&gt;");
  expect(drawn.kept).toBe(true);
});

test("an ask hit's answer hides the form's comment its head keeps, and draws nothing of one the head cuts out", async () => {
  // The form's task, a paragraph that ends the head, and the form's task again: the whole answer
  // holds two of the form's comments, and the head the first alone.
  const whole = documentOf(
    blocksOf("task-form-checked-heading"),
    [wordsParagraph(ANSWER_PREVIEW_CHARS + 40)],
    blocksOf("task-form-unchecked-quote")
  );
  const head = treeHead(whole, ANSWER_PREVIEW_CHARS);
  expect(JSON.stringify(head).split(COMMENT)).toHaveLength(2);
  const drawn = await answerPreview(whole);
  expect(drawn.html).toBe(
    await referencePreview(treeHead(withoutFormComments(whole), ANSWER_PREVIEW_CHARS), false)
  );
  expect(drawn.html).not.toContain("&lt;!--");
  expect(drawn.html).not.toContain("quoted CHARLIE");
  expect(drawn.kept).toBe(true);
});
