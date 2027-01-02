import { expect, mock, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { createPortal } from "react-dom";
import { KeymapProvider } from "../../components/KeymapProvider";
import type { AskCardActions } from "../inbox/ask-card-keys";
import { useAskCardScope } from "./useAskCardScope";

function recorded(): { actions: AskCardActions; calls: string[] } {
  const calls: string[] = [];
  const call = (name: string) => mock(() => void calls.push(name));
  return {
    actions: {
      answer: call("answer"),
      canDefine: () => false,
      decline: call("decline"),
      define: () => false,
      handOn: call("handOn"),
      hasSelection: () => false,
      reply: call("reply"),
      rewrite: call("rewrite"),
      send: call("send"),
    },
    calls,
  };
}

function Card({
  actions,
  children,
  focusOnMount = false,
  id,
}: {
  actions: AskCardActions;
  children?: ReactNode;
  focusOnMount?: boolean;
  id: string;
}): ReactNode {
  const [root, setRoot] = useState<HTMLElement | null>(null);
  useAskCardScope(root, actions, true);
  return (
    <article data-ask-card={id} tabIndex={-1}>
      <section data-ask-answering="" ref={setRoot}>
        <button
          data-ask-option=""
          data-ask-option-key="1"
          ref={focusOnMount ? (option) => option?.focus() : undefined}
          type="button"
        >
          {`${id} option`}
        </button>
        <textarea aria-label={`${id} answer`} data-ask-answer="" />
        <div data-ask-documents="">{children}</div>
      </section>
    </article>
  );
}

function drawOuterThenNested(): { nested: string[]; outer: string[]; unmount: () => void } {
  const outer = recorded();
  const nested = recorded();
  const drawn = (block: ReactNode) => (
    <KeymapProvider>
      <Card actions={outer.actions} id="outer">
        {/* biome-ignore lint/a11y/useSemanticElements: stands for the document's editor, a contenteditable */}
        <div
          aria-label="document"
          contentEditable
          role="textbox"
          suppressContentEditableWarning
          tabIndex={0}
        />
        <button type="button">Comment</button>
        {block}
      </Card>
    </KeymapProvider>
  );
  const view = render(drawn(null));
  view.rerender(drawn(<Card actions={nested.actions} id="nested" />));
  return { nested: nested.calls, outer: outer.calls, unmount: view.unmount };
}

test("Rewrite works when a decision option took focus during mount", async () => {
  const user = userEvent.setup();
  const { actions, calls } = recorded();
  const view = render(
    <KeymapProvider>
      <Card actions={actions} focusOnMount id="decision" />
    </KeymapProvider>
  );
  try {
    expect(screen.getByRole("button", { name: "decision option" })).toHaveFocus();
    await user.keyboard("r");
    expect(calls).toEqual(["rewrite"]);
  } finally {
    view.unmount();
  }
});

test("the letter keys of a question drawn in another question's document act on that question alone", async () => {
  const user = userEvent.setup();
  const { nested, outer, unmount } = drawOuterThenNested();
  try {
    screen.getByRole("button", { name: "nested option" }).focus();
    await user.keyboard("rban");
    expect({ nested, outer }).toEqual({
      nested: ["rewrite", "reply", "handOn", "decline"],
      outer: [],
    });
  } finally {
    unmount();
  }
});

test("a digit and Enter in a question drawn in another question's document keep to that question", async () => {
  const user = userEvent.setup();
  const { unmount } = drawOuterThenNested();
  try {
    const pressed: string[] = [];
    for (const name of ["outer option", "nested option"])
      screen.getByRole("button", { name }).addEventListener("click", () => pressed.push(name));
    screen.getByRole("button", { name: "nested option" }).focus();
    await user.keyboard("1");
    expect(pressed).toEqual(["nested option"]);
    await user.keyboard("{Enter}");
    expect(screen.getByRole("textbox", { name: "nested answer" })).toHaveFocus();
  } finally {
    unmount();
  }
});

test("Ctrl+Enter in a question drawn in another question's document sends that question alone", async () => {
  const user = userEvent.setup();
  const { nested, outer, unmount } = drawOuterThenNested();
  try {
    screen.getByRole("textbox", { name: "nested answer" }).focus();
    await user.keyboard("{Control>}{Enter}{/Control}");
    expect({ nested, outer }).toEqual({ nested: ["send"], outer: [] });
  } finally {
    unmount();
  }
});

test("Ctrl+Enter while writing in the question's document sends nothing", async () => {
  const user = userEvent.setup();
  const { nested, outer, unmount } = drawOuterThenNested();
  try {
    screen.getByRole("textbox", { name: "document" }).focus();
    await user.keyboard("{Control>}{Enter}{/Control}");
    expect({ nested, outer }).toEqual({ nested: [], outer: [] });
    screen.getByRole("textbox", { name: "outer answer" }).focus();
    await user.keyboard("{Control>}{Enter}{/Control}");
    expect({ nested, outer }).toEqual({ nested: [], outer: ["send"] });
  } finally {
    unmount();
  }
});

test("Ctrl+Enter from a button in the question's document sends nothing, and from the question's own option sends", async () => {
  const user = userEvent.setup();
  const { nested, outer, unmount } = drawOuterThenNested();
  try {
    screen.getByRole("button", { name: "Comment" }).focus();
    await user.keyboard("{Control>}{Enter}{/Control}");
    expect({ nested, outer }).toEqual({ nested: [], outer: [] });
    screen.getByRole("button", { name: "outer option" }).focus();
    await user.keyboard("{Control>}{Enter}{/Control}");
    expect({ nested, outer }).toEqual({ nested: [], outer: ["send"] });
  } finally {
    unmount();
  }
});

test("Ctrl+Shift+Enter in a question drawn in another question's document answers that question alone", async () => {
  const user = userEvent.setup();
  const { nested, outer, unmount } = drawOuterThenNested();
  try {
    screen.getByRole("textbox", { name: "nested answer" }).focus();
    await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
    expect({ nested, outer }).toEqual({ nested: ["answer"], outer: [] });
    screen.getByRole("textbox", { name: "document" }).focus();
    await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
    expect({ nested, outer }).toEqual({ nested: ["answer"], outer: [] });
  } finally {
    unmount();
  }
});

function TreeCard({ actions, slot }: { actions: AskCardActions; slot: HTMLElement }): ReactNode {
  const [root, setRoot] = useState<HTMLElement | null>(null);
  useAskCardScope(root, actions, true, slot);
  return (
    <article data-ask-card="tree" tabIndex={-1}>
      <section data-ask-answering="" ref={setRoot}>
        <button data-ask-option="" data-ask-option-key="1" type="button">
          tree option
        </button>
        <textarea aria-label="tree answer" data-ask-answer="" />
        {createPortal(
          <>
            <button type="button">Reply</button>
            <button type="button">Answer</button>
          </>,
          slot
        )}
      </section>
    </article>
  );
}

function drawTreeRow(): { calls: string[]; unmount: () => void } {
  const { actions, calls } = recorded();
  function Row(): ReactNode {
    const [slot, setSlot] = useState<HTMLSpanElement | null>(null);
    return (
      <div>
        {slot === null ? null : <TreeCard actions={actions} slot={slot} />}
        <span data-tree-answer-actions="" ref={setSlot} />
        <button type="button">Elsewhere</button>
      </div>
    );
  }
  const view = render(
    <KeymapProvider>
      <Row />
    </KeymapProvider>
  );
  return { calls, unmount: view.unmount };
}

for (const name of ["Reply", "Answer"]) {
  test(`the question's letter keys act on it while the focus is on its ${name}, drawn in the tree's row outside the card`, async () => {
    const user = userEvent.setup();
    const { calls, unmount } = drawTreeRow();
    try {
      act(() => screen.getByRole("button", { name }).focus());
      await user.keyboard("b");
      expect(calls, "b replies from the row's button").toEqual(["reply"]);
      await user.keyboard("ran");
      expect(calls).toEqual(["reply", "rewrite", "handOn", "decline"]);
    } finally {
      unmount();
    }
  });
}

test("a digit and the send keys from the question's Answer in the tree's row act on the question", async () => {
  const user = userEvent.setup();
  const { calls, unmount } = drawTreeRow();
  try {
    const pressed: string[] = [];
    screen
      .getByRole("button", { name: "tree option" })
      .addEventListener("click", () => pressed.push("option"));
    act(() => screen.getByRole("button", { name: "Answer" }).focus());
    await user.keyboard("1");
    expect(pressed).toEqual(["option"]);
    act(() => screen.getByRole("button", { name: "Answer" }).focus());
    await user.keyboard("{Control>}{Enter}{/Control}");
    await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
    expect(calls).toEqual(["send", "answer"]);
  } finally {
    unmount();
  }
});

test("the question's keys end once the focus leaves its buttons in the tree's row for the page", async () => {
  const user = userEvent.setup();
  const { calls, unmount } = drawTreeRow();
  try {
    act(() => screen.getByRole("button", { name: "Reply" }).focus());
    await user.keyboard("b");
    await user.tab();
    await user.tab();
    expect(screen.getByRole("button", { name: "Elsewhere" })).toHaveFocus();
    await user.keyboard("b");
    expect(calls).toEqual(["reply"]);
  } finally {
    unmount();
  }
});
