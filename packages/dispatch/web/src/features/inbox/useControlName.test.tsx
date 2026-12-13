import { afterEach, beforeAll, expect, test } from "bun:test";
import { cleanup, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { renderWithQueries as render } from "../../__tests__/query-provider";
import { answerQuestionOf, NAMED_QUESTION } from "../../__tests__/question-answers";
import {
  READING_MATH_TEXT,
  READING_MATH_TEXT_TREE,
  READING_MATH_TREE,
} from "../../__tests__/reading-math";
import type { DisplayTree } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { NamedAsk } from "./ask-name";
import { useControlName } from "./useControlName";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

/** A control named as an Inbox row's controls are. */
function Named({ ask }: { ask: NamedAsk }): ReactNode {
  const { name, reads } = useControlName(ask, undefined);
  return (
    <>
      {reads}
      <button aria-label={name} type="button" />
    </>
  );
}

// A control's name carries its ask's question, and the ask is the record the question is, so a
// `#id` in it names the question of the ask's document, as it does on the card. Handed no
// record, the name keeps `#q2`.
test("a #id in an Inbox row's question names the question of its ask in the controls' name", async () => {
  const answers = answerQuestionOf("ask", "ask-7");
  const ask = {
    document: undefined,
    id: "ask-7",
    issue: { key: "CORE-1", title: "Ship the cache" },
    issue_key: "CORE-1",
    question: "Decide #q2 now?",
  } as unknown as NamedAsk;
  const view = render(
    <MemoryRouter>
      <Named ask={ask} />
    </MemoryRouter>
  );
  try {
    expect(
      await screen.findByRole("button", { name: `CORE-1: Decide ${NAMED_QUESTION} now?` })
    ).toBeDefined();
  } finally {
    view.unmount();
    answers.restore();
  }
});

/** A control named after an ask on CORE-1 whose question is the math fixture's text, read into
 *  `tree`, which notes the name it is drawn with at each render in `names`. */
function MathNamed({ names, tree }: { names: string[]; tree: DisplayTree }): ReactNode {
  const ask = {
    document: undefined,
    id: "ask-8",
    issue: { key: "CORE-1", title: "Ship the cache" },
    issue_key: "CORE-1",
    question: READING_MATH_TEXT,
    question_tree: tree,
  } as unknown as NamedAsk & { readonly question_tree: DisplayTree };
  const { name, reads } = useControlName(ask, undefined);
  names.push(name);
  return (
    <>
      {reads}
      <button aria-label={name} type="button" />
    </>
  );
}

// A control's name is cut at 48 characters, even inside a formula's source. The stored math
// projection reaches the equation's `x`; the ordinary tree and the written load state reach its
// `\begin`. The fence is past every cut.
test("inbox-control-name: a question's stored formula sources and written load state are cut at the control name's bound", async () => {
  for (const [tree, name] of [
    [READING_MATH_TREE, "CORE-1: Compare x^2 first. \\frac{a}{b} \\begin{equation}x…"],
    [READING_MATH_TEXT_TREE, "CORE-1: Compare $x^2$ first. $$ \\frac{a}{b} $$ $$ \\begin…"],
  ] as const) {
    const names: string[] = [];
    const view = render(
      <MemoryRouter>
        <MathNamed names={names} tree={tree} />
      </MemoryRouter>
    );
    try {
      expect(await screen.findByRole("button", { name })).toHaveAttribute("aria-label", name);
      expect(names[0]).toBe("CORE-1: Compare $x^2$ first. $$ \\frac{a}{b} $$ $$ \\begin…");
    } finally {
      view.unmount();
    }
  }
});
