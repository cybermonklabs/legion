import { afterEach, expect, test } from "bun:test";
import { hashKey } from "@tanstack/react-query";
import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect, useRef, useState } from "react";

import { KeymapProvider } from "../../components/KeymapProvider";
import { useKeymapScope } from "../../hooks/keymap";
import {
  type QuoteTarget,
  quotableSelection,
  quoteInto,
  quoteSelection,
  quoteWaiting,
  useQuoteIntake,
  useQuoteTarget,
  useSelectionBarKeys,
} from "./quote-reply";

afterEach(() => {
  window.getSelection()?.removeAllRanges();
  cleanup();
});

function Text({
  children,
  define,
  id,
  quote,
}: {
  children: ReactNode;
  define?: () => (() => void) | undefined;
  id: string;
  quote: ((blocks: readonly string[]) => void) | null;
}): ReactNode {
  const ref = useRef<HTMLDivElement>(null);
  const target: QuoteTarget | null =
    quote === null ? null : define === undefined ? { quote } : { define, quote };
  useQuoteTarget(ref, target);
  return (
    <div className="dispatch-markdown" data-testid={id} ref={ref}>
      {children}
    </div>
  );
}

function selectIn(container: HTMLElement, id: string): void {
  const element = container.querySelector(`[data-testid="${id}"]`);
  if (element === null) throw new Error(`no ${id}`);
  const range = document.createRange();
  range.selectNodeContents(element);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
}

test("a selection inside a text a reader may quote hands that text its Markdown blocks", () => {
  const quoted: (readonly string[])[] = [];
  const { container } = render(
    <Text id="comment" quote={(blocks) => quoted.push(blocks)}>
      <p>
        Ship <strong>now</strong>.
      </p>
      <p>
        Run <code>__tests__</code> first.
      </p>
    </Text>
  );
  selectIn(container, "comment");
  expect(quotableSelection()?.blocks).toEqual(["Ship **now**.", "Run `__tests__` first."]);
  expect(quoteSelection()).toBe(true);
  expect(quoted).toEqual([["Ship **now**.", "Run `__tests__` first."]]);
});

test("no selection, and a selection outside every such text, quotes nothing", () => {
  const { container } = render(
    <div>
      <p data-testid="outside">Not a thread.</p>
      <Text id="comment" quote={() => {}}>
        <p>A comment.</p>
      </Text>
    </div>
  );
  expect(quotableSelection()).toBeNull();
  selectIn(container, "outside");
  expect(quotableSelection()).toBeNull();
  expect(quoteSelection()).toBe(false);
});

test("a thread that takes no reply now offers none, whatever text stands around it", () => {
  const outer: (readonly string[])[] = [];
  const { container } = render(
    <Text id="page" quote={(blocks) => outer.push(blocks)}>
      <p>The page's own words.</p>
      <Text id="decided" quote={null}>
        <p>A decided suggestion.</p>
      </Text>
    </Text>
  );
  selectIn(container, "decided");
  expect(quotableSelection()).toBeNull();
  expect(quoteSelection()).toBe(false);
  expect(outer).toEqual([]);
});

test("text inside a document stays out, read or edited", () => {
  const { container } = render(
    <Text id="pane" quote={() => {}}>
      <div className="ProseMirror">
        <p data-testid="read">A document's paragraph.</p>
      </div>
      <div contentEditable suppressContentEditableWarning>
        <p data-testid="edited">A document being edited.</p>
      </div>
    </Text>
  );
  selectIn(container, "read");
  expect(quotableSelection()).toBeNull();
  selectIn(container, "edited");
  expect(quotableSelection()).toBeNull();
});

test("a thread drawn in a document's own column still quotes its words", () => {
  const { container } = render(
    <div className="ProseMirror">
      <p>The document's paragraph.</p>
      <Text id="thread" quote={() => {}}>
        <p>A comment on it.</p>
      </Text>
    </div>
  );
  selectIn(container, "thread");
  expect(quotableSelection()?.blocks).toEqual(["A comment on it."]);
});

test("while a field has the focus, the words selected are the reader's own", () => {
  const { container } = render(
    <div>
      <Text id="comment" quote={() => {}}>
        <p>A comment.</p>
      </Text>
      <textarea data-testid="box" />
      <input data-testid="option" type="radio" />
    </div>
  );
  selectIn(container, "comment");
  container.querySelector<HTMLTextAreaElement>('[data-testid="box"]')?.focus();
  expect(quotableSelection()).toBeNull();
  container.querySelector<HTMLInputElement>('[data-testid="option"]')?.focus();
  selectIn(container, "comment");
  expect(quotableSelection()).not.toBeNull();
});

function Page({ children }: { children: ReactNode }): ReactNode {
  useKeymapScope("issue");
  useSelectionBarKeys("issue");
  return children;
}

test("on a page, d defines the selected words of an ask wherever the focus is, and of nothing else", async () => {
  const user = userEvent.setup();
  const defined: string[] = [];
  const { container } = render(
    <KeymapProvider>
      <Page>
        <Text define={() => () => defined.push("ask")} id="ask" quote={() => {}}>
          <p>Ship the release today?</p>
        </Text>
        <Text define={() => undefined} id="anchored-quote" quote={() => {}}>
          <p>Quoted document text.</p>
        </Text>
        <Text id="comment" quote={() => {}}>
          <p>A comment.</p>
        </Text>
        <button data-testid="elsewhere" type="button">
          Elsewhere
        </button>
      </Page>
    </KeymapProvider>
  );
  act(() => container.querySelector<HTMLButtonElement>('[data-testid="elsewhere"]')?.focus());
  selectIn(container, "ask");
  await user.keyboard("d");
  expect(defined).toEqual(["ask"]);
  selectIn(container, "anchored-quote");
  expect(quotableSelection()?.define).toBeUndefined();
  await user.keyboard("d");
  expect(defined).toEqual(["ask"]);
  selectIn(container, "comment");
  await user.keyboard("d");
  expect(defined).toEqual(["ask"]);
});

test("useQuoteIntake takes a waiting quote on mount, takes later quotes through its ref, and runs after earlier effects", () => {
  const key = ["intake-test", "one"];
  const name = hashKey(key);
  const log: string[] = [];

  function Box({ label }: { label: string }): ReactNode {
    const [turn, setTurn] = useState(0);
    useEffect(() => {
      if (turn > 0) log.push(`before:${quoteWaiting(name)}`);
    }, [turn]);
    useQuoteIntake(name, (blocks) => {
      log.push(`${label}:${blocks.join("/")}`);
    });
    return (
      <button
        onClick={() => {
          setTurn((n) => n + 1);
          quoteInto(key, ["second quote"]);
        }}
        type="button"
      >
        Quote
      </button>
    );
  }

  quoteInto(key, ["first quote"]);
  const view = render(<Box label="v1" />);
  expect(log).toEqual(["v1:first quote"]);

  view.rerender(<Box label="v2" />);
  act(() => {
    screen.getByRole("button", { name: "Quote" }).click();
  });
  expect(log).toEqual(["v1:first quote", "before:true", "v2:second quote"]);
});
