import { afterEach, expect, test } from "bun:test";
import { act, cleanup, render, screen } from "@testing-library/react";

import {
  acceptSentence,
  type MarkedSentence,
  reportSentences,
  useDocumentOpen,
  useOpenSentence,
} from "./open-sentences";

const spoken = (marked: string): MarkedSentence => ({
  kind: "replace",
  before: "Ana rests on ",
  marked,
  after: ".",
});
const marks = (entries: Record<string, string>) =>
  new Map(Object.entries(entries).map(([id, marked]) => [id, spoken(marked)]));

const pageEditor = {};
const paneEditor = {};
const report = (editor: object, sentences: ReadonlyMap<string, MarkedSentence> | undefined) =>
  act(() => reportSentences(editor, "spec", sentences));

let drawn: Record<string, number> = {};
function Card({ mark }: { mark: string }) {
  drawn[mark] = (drawn[mark] ?? 0) + 1;
  return <p data-testid={mark}>{useOpenSentence(mark)?.marked ?? "none"}</p>;
}
function Opened({ artifact }: { artifact: string }) {
  return <p data-testid={artifact}>{useDocumentOpen(artifact) ? "open" : "closed"}</p>;
}
const shown = (id: string) => screen.getByTestId(id).textContent;

afterEach(() => {
  cleanup();
  reportSentences(pageEditor, "spec", undefined);
  reportSentences(paneEditor, "spec", undefined);
  drawn = {};
});

test("a card draws again for the sentence of its own mark alone", () => {
  render(
    <>
      <Card mark="a" />
      <Card mark="b" />
    </>
  );
  report(pageEditor, marks({ a: "Friday", b: "Monday" }));
  const before = { ...drawn };

  report(pageEditor, marks({ a: "Sunday", b: "Monday" }));

  expect([shown("a"), shown("b")]).toEqual(["Sunday", "Monday"]);
  expect(drawn).toEqual({ a: before.a + 1, b: before.b });
});

test.each([
  ["the page's", pageEditor, paneEditor],
  ["the pane's", paneEditor, pageEditor],
])("while %s editor is hidden, the other one's sentence stays", (_, hidden, visible) => {
  render(
    <>
      <Card mark="a" />
      <Opened artifact="spec" />
      <Opened artifact="plan" />
    </>
  );
  report(hidden, marks({ a: "Friday" }));
  report(visible, marks({ a: "Friday" }));

  report(hidden, undefined);
  report(visible, marks({ a: "Sunday" }));
  report(hidden, undefined);
  expect([shown("a"), shown("spec"), shown("plan")]).toEqual(["Sunday", "open", "closed"]);

  report(hidden, new Map());
  expect(shown("a")).toBe("Sunday");

  report(visible, new Map());
  expect([shown("a"), shown("spec")]).toEqual(["none", "open"]);

  report(hidden, undefined);
  report(visible, undefined);
  expect([shown("a"), shown("spec")]).toEqual(["none", "closed"]);
});

test.each([
  ["equal words", "Friday", "Friday", true],
  ["a line break in the text", "every\nFriday", "every Friday", true],
  ["two paragraphs", "rests.\n\nBo reads", "rests. Bo reads", true],
  ["several spaces in the text", "every  Friday", "every Friday", true],
  ["a word at the edge that lost its mark", "every", "every Friday", false],
  ["a letter typed into the words", "Fridays", "Friday", false],
])("%s: the sentence is accepted from %p for the quote %p: %p", (_, marked, quote, offered) => {
  const comment = { anchor: { quote }, suggestion: { replace_with: "Monday" } } as Parameters<
    typeof acceptSentence
  >[0];
  const open = spoken(marked);

  expect(acceptSentence(comment, open)).toBe(offered ? open : undefined);
  expect(acceptSentence(comment, undefined)).toBeUndefined();
});
