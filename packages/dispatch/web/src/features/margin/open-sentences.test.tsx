import { afterEach, expect, test } from "bun:test";
import { act, cleanup, render, screen } from "@testing-library/react";

import {
  type MarkedSentence,
  mayAccept,
  reportSentences,
  useDocumentOpen,
  useOpenSentence,
} from "./open-sentences";

const spoken = (marked: string): MarkedSentence => ({
  kind: "replace",
  before: "Ana rests on ",
  marked,
  quoted: marked,
  after: ".",
});
const marks = (entries: Record<string, string>) =>
  new Map(Object.entries(entries).map(([id, marked]) => [id, spoken(marked)]));

const pageEditor = {};
const paneEditor = {};
const report = (
  editor: object,
  sentences: ReadonlyMap<string, MarkedSentence> | undefined,
  connected = true,
  artifact = "spec"
) => act(() => reportSentences(editor, artifact, sentences, connected));

let drawn: Record<string, number> = {};
function Card({ mark }: { mark: string }) {
  drawn[mark] = (drawn[mark] ?? 0) + 1;
  const open = useOpenSentence({ artifact_id: "spec", mark_id: mark });
  return (
    <p data-testid={mark}>
      {open === undefined ? "none" : `${open.marked}${open.connected ? "" : " (not connected)"}`}
    </p>
  );
}
function Opened({ artifact }: { artifact: string }) {
  return <p data-testid={artifact}>{useDocumentOpen(artifact) ? "open" : "closed"}</p>;
}
const shown = (id: string) => screen.getByTestId(id).textContent;

afterEach(() => {
  cleanup();
  reportSentences(pageEditor, "spec", undefined, false);
  reportSentences(paneEditor, "spec", undefined, false);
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
  ["first", pageEditor, paneEditor],
  ["last", paneEditor, pageEditor],
])("the connected one of two open documents counts when it reports %s", (_, connected, lost) => {
  render(<Card mark="a" />);
  report(pageEditor, marks({ a: "Friday" }), connected === pageEditor);
  report(paneEditor, marks({ a: "Sunday" }), connected === paneEditor);
  const live = connected === pageEditor ? "Friday" : "Sunday";
  expect(shown("a")).toBe(live);

  report(connected, marks({ a: live }), false);
  expect(shown("a")).toContain("(not connected)");

  report(lost, marks({ a: "Monday" }));
  expect(shown("a")).toBe("Monday");
});

test.each([
  [true, "Friday"],
  [false, "Friday (not connected)"],
])(
  "another document with the same mark says nothing, with its own connected: %p",
  (connected, own) => {
    render(<Card mark="a" />);
    report(pageEditor, marks({ a: "Sunday" }), true, "plan");
    expect(shown("a")).toBe("none");

    report(paneEditor, marks({ a: "Friday" }), connected);
    expect(shown("a")).toBe(own);

    report(paneEditor, undefined);
    expect(shown("a")).toBe("none");
  }
);

test.each([
  ["equal words", "Friday", "Friday", true],
  ["several spaces in the text", "every  Friday", "every Friday", false],
  ["one of two spaces that lost its mark", " ", "  ", false],
  ["a no-break space in the text", "every\u00a0Friday", "every Friday", false],
  ["a line break of code in the text", "every\nFriday", "every Friday", false],
  ["a word at the edge that lost its mark", "every", "every Friday", false],
  ["a letter typed into the words", "Fridays", "Friday", false],
])("%s: the words %p may be accepted for the quote %p: %p", (_, marked, quote, may) => {
  const comment = { anchor: { quote } } as Parameters<typeof mayAccept>[0];

  expect(mayAccept(comment, { ...spoken(marked), connected: true })).toBe(may);
  expect(mayAccept(comment, { ...spoken(marked), connected: false })).toBe(false);
  expect(mayAccept(comment, undefined)).toBe(false);
});
