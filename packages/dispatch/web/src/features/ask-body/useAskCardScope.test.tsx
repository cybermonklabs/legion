import { expect, mock, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { KeymapProvider } from "../../components/KeymapProvider";
import type { AskCardActions } from "../inbox/ask-card-keys";
import { useAskCardScope } from "./useAskCardScope";

function recorded(): { actions: AskCardActions; calls: string[] } {
  const calls: string[] = [];
  const call = (name: string) => mock(() => void calls.push(name));
  return {
    actions: {
      askBack: call("askBack"),
      canDefine: () => false,
      decline: call("decline"),
      define: () => false,
      handOn: call("handOn"),
      hasSelection: () => false,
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
    await user.keyboard("rb{Shift>}A{/Shift}n");
    expect({ nested, outer }).toEqual({
      nested: ["rewrite", "askBack", "handOn", "decline"],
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

test("Ctrl+Enter while writing in the question's document sends no answer", async () => {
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

test("Ctrl+Enter from a button in the question's document sends no answer, and from the question's own option sends it", async () => {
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

function CardInItsDocument({
  actions,
  children,
}: {
  actions: AskCardActions;
  children: ReactNode;
}) {
  const [root, setRoot] = useState<HTMLElement | null>(null);
  useAskCardScope(root, actions, true);
  return (
    <article data-ask-card="own" tabIndex={-1}>
      <div data-ask-documents="">
        {children}
        <section data-ask-answering="" ref={setRoot}>
          <button data-ask-option="" data-ask-option-key="1" type="button">
            own option
          </button>
        </section>
      </div>
    </article>
  );
}

test("the letter keys of a question answered in its document act on it when another question stands before it there", async () => {
  const user = userEvent.setup();
  const own = recorded();
  const other = recorded();
  const { unmount } = render(
    <KeymapProvider>
      <CardInItsDocument actions={own.actions}>
        <Card actions={other.actions} id="other" />
      </CardInItsDocument>
    </KeymapProvider>
  );
  try {
    screen.getByRole("button", { name: "own option" }).focus();
    await user.keyboard("rb{Shift>}A{/Shift}n");
    expect({ other: other.calls, own: own.calls }).toEqual({
      other: [],
      own: ["rewrite", "askBack", "handOn", "decline"],
    });
  } finally {
    unmount();
  }
});
