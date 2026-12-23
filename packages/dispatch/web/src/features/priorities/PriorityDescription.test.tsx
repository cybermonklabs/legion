import { afterEach, beforeAll, expect, jest, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { BeforeEffects, stepBeforeEffects } from "../../__tests__/before-effects";
import { countEngineParses, displayTree } from "../../__tests__/display-trees";
import { jump, onFakeClock, settle } from "../../__tests__/fake-clock";
import { recordedEditors, selectText, writeAtEnd } from "../../__tests__/recorded-editors";
import { api } from "../../api/client";
import type { DisplayTree, ReferenceTarget } from "../../api/types";
import type { CreateEditor } from "../doc/editor";
import { EDITOR_BOXES } from "../doc/editor-attributes";
import { DocumentRuntime } from "../doc/runtime";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  flushTasks,
  installFakeParseWorker,
  restoreParseWorker,
} from "../refs/parse-worker-fixture";
import type { WriteAnswer } from "./field-arrival";
import { SAVE_AFTER_MS } from "./InPlaceField";
import { PriorityDescription } from "./PriorityDescription";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(restoreParseWorker);

const OUTLINE = "# Why\n\n- Every machine runs the daemon\n- Nothing waits on the old build";
const OUTLINE_READ_BACK =
  "# Why\n\n* Every machine runs the daemon\n* Nothing waits on the old build\n";

const unmounts: (() => void)[] = [];
afterEach(() => {
  for (const unmount of unmounts.splice(0)) unmount();
});

function described(
  description: string,
  canWrite = true,
  tree?: DisplayTree,
  exact?: boolean,
  built?: Promise<void>,
  references?: readonly ReferenceTarget[]
) {
  const editors = recordedEditors();
  const imports: number[] = [];
  const pickers: boolean[] = [];
  const undrawable = new Set<string>();
  const createEditor: CreateEditor = async (root, options) => {
    await built;
    const handle = await editors.runtime.createEditor(root, options);
    const setMarkdown = handle.setMarkdown;
    handle.setMarkdown = (markdown, load) => {
      if (undrawable.has(markdown)) throw new Error('this editor cannot create node "undrawn" yet');
      imports.push(markdown.length);
      setMarkdown.call(handle, markdown, load);
    };
    const setReferencePicker = handle.setReferencePicker;
    handle.setReferencePicker = (picker) => {
      pickers.push(picker !== null);
      setReferencePicker.call(handle, picker);
    };
    return handle;
  };
  const runtime = { ...editors.runtime, createEditor };
  const onSave = mock(
    (_next: string, _from: string): Promise<WriteAnswer> => new Promise<WriteAnswer>(() => {})
  );
  const madeOn: string[] = [];
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const { beforeEffects, step } = stepBeforeEffects();
  const page = (
    text: string,
    writer: boolean,
    reading: DisplayTree | undefined,
    readingExact: boolean | undefined
  ): ReactNode => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={runtime}>
          <PriorityDescription
            canWrite={writer}
            description={text}
            descriptionTree={reading}
            descriptionTreeExact={readingExact}
            label="Description of P1"
            references={references}
            onSave={(next, from, on) => {
              madeOn.push(on);
              return onSave(next, from);
            }}
          />
          <BeforeEffects step={step} />
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(page(description, canWrite, tree, exact));
  unmounts.push(() => {
    view.unmount();
    client.clear();
  });
  return {
    answering: () => {
      const answers: ((answer: WriteAnswer) => void)[] = [];
      onSave.mockImplementation(() => {
        const answer = Promise.withResolvers<WriteAnswer>();
        answers.push(answer.resolve);
        return answer.promise;
      });
      return (at: number, answer: WriteAnswer) =>
        act(async () => {
          answers[at]?.(answer);
          await settle();
        });
    },
    beforeEffects,
    editor: () => editors.named("Description of P1", view.container),
    imports,
    madeOn,
    onSave,
    pickers,
    rerender: (text: string, writer = canWrite, reading?: DisplayTree, readingExact?: boolean) =>
      view.rerender(page(text, writer, reading, readingExact)),
    scope: within(view.container),
    undrawable,
    view,
  };
}

test("the description is the documents' editor, named for it, drawn as the markdown it is", async () => {
  const { editor } = described(`${OUTLINE}\n\nRead [the runbook](https://example.com/rb).`);
  const { box } = await editor();
  expect(box.classList.contains("ProseMirror")).toBe(true);
  expect(box.getAttribute("contenteditable")).toBe("true");
  expect(box.getAttribute("aria-multiline")).toBe("true");
  expect(box.getAttribute("aria-readonly")).toBeNull();
  expect(within(box).getByRole("heading", { name: "Why" })).toBeDefined();
  expect(
    within(box)
      .getAllByRole("listitem")
      .map((item) => item.textContent)
  ).toEqual(["Every machine runs the daemon", "Nothing waits on the old build"]);
  const link = within(box).getByRole("link", { name: "the runbook" });
  expect(link.getAttribute("href")).toBe("https://example.com/rb");
});

test("a requirement in the description is drawn with no slot", async () => {
  const { editor } = described(":::requirement{#r1}\nEvery machine runs the daemon.\n:::");
  const { handle } = await editor();
  const requirement = await waitFor(() => {
    const drawn = handle.view.dom.querySelector(
      '[data-proof-block-type="requirement"][data-block-id="r1"]'
    );
    if (drawn === null) throw new Error("the editor drew no requirement r1");
    return drawn;
  });
  expect(requirement.textContent).toContain("Every machine runs the daemon.");
  expect(requirement.querySelectorAll("[data-requirement-slot]")).toHaveLength(0);
});

test("a selection in it offers no comment, suggestion or ask, and writes no mark", async () => {
  const { editor, onSave, view } = described(OUTLINE);
  const { handle } = await editor();
  handle.view.focus();
  selectText(handle, "Every machine");
  expect(handle.view.state.selection.empty).toBe(false);
  expect(document.querySelector(".dispatch-action-bar")).toBeNull();
  expect(document.querySelector(".mark-popover")).toBeNull();
  for (const name of ["Comment", "Suggest", "Ask"]) {
    expect(within(view.container).queryByRole("button", { name })).toBeNull();
  }
  expect(handle.commentOnSelection()).toBe(false);
  act(() => handle.view.dom.blur());
  expect(onSave).not.toHaveBeenCalled();
});

test("an edit is written as markdown once the typing rests, once, with no Save button", async () => {
  const { editor, onSave, view } = described(OUTLINE);
  const { handle } = await editor();
  handle.view.focus();
  await onFakeClock(async () => {
    writeAtEnd(handle, " and is gone", "gone");
    expect(onSave).not.toHaveBeenCalled();
    act(() => jest.advanceTimersByTime(SAVE_AFTER_MS - 1));
    expect(onSave).not.toHaveBeenCalled();
    act(() => jest.advanceTimersByTime(1));
  });
  expect(onSave.mock.calls).toEqual([
    [
      "# Why\n\n* Every machine runs the daemon\n* Nothing waits on the old build and is **gone**\n",
      OUTLINE,
    ],
  ]);
  expect(within(view.container).queryByRole("button", { name: /save/i })).toBeNull();
  act(() => handle.view.dom.blur());
  expect(onSave).toHaveBeenCalledTimes(1);
});

test("leaving the editor writes what it holds at once", async () => {
  const { editor, onSave } = described("Speedruns run again.");
  const { handle } = await editor();
  handle.view.focus();
  writeAtEnd(handle, " More.");
  act(() => handle.view.dom.blur());
  expect(onSave.mock.calls).toEqual([["Speedruns run again. More.\n", "Speedruns run again."]]);
});

test("the editor's own reading of the text is no edit, and writes nothing", async () => {
  const { editor, onSave } = described(OUTLINE);
  const { handle } = await editor();
  expect(handle.getMarkdown()).toBe(OUTLINE_READ_BACK);
  handle.view.focus();
  act(() => handle.view.dom.blur());
  await onFakeClock(() => jump(SAVE_AFTER_MS));
  expect(onSave).not.toHaveBeenCalled();
});

test("closing the editor while a write waits for the typing to rest writes it", async () => {
  const { editor, onSave, view } = described("Speedruns run again.");
  const { handle } = await editor();
  writeAtEnd(handle, " More.");
  view.unmount();
  expect(onSave.mock.calls).toEqual([["Speedruns run again. More.\n", "Speedruns run again."]]);
});

test("the server's text replaces the editor's; under the reader's unwritten change it is shown, and theirs kept beside it until they use it", async () => {
  const { editor, madeOn, onSave, rerender, scope } = described("Speedruns run again.");
  const { box, handle } = await editor();
  rerender("Written elsewhere.");
  await waitFor(() => expect(box.textContent).toBe("Written elsewhere."));

  handle.view.focus();
  writeAtEnd(handle, " Mine.");
  rerender("Written elsewhere, again.");
  expect(box.textContent).toBe("Written elsewhere, again.");
  const notice = scope.getByRole("alert", { name: "Description of P1, changed by another person" });
  expect(notice.textContent).toContain("Another person changed this while you wrote. Your text:");
  expect(within(notice).getByText("Written elsewhere. Mine.")).toBeDefined();
  act(() => handle.view.dom.blur());
  expect(onSave).not.toHaveBeenCalled();
  await userEvent.setup().click(within(notice).getByRole("button", { name: "Use my text" }));
  expect(box.textContent).toBe("Written elsewhere. Mine.");
  expect(onSave).toHaveBeenCalledTimes(1);
  expect(onSave).toHaveBeenLastCalledWith(
    "Written elsewhere. Mine.\n",
    "Written elsewhere, again."
  );
  expect(madeOn).toEqual(["Written elsewhere, again.\n"]);
  expect(scope.queryByRole("alert", { name: /changed by another person/ })).toBeNull();
  rerender("Written elsewhere. Mine.\n");
  expect(box.textContent).toBe("Written elsewhere. Mine.");
  expect(onSave).toHaveBeenCalledTimes(1);
});

test("leaving the editor with nothing written takes in the text written elsewhere while the reader was in it", async () => {
  const { editor, onSave, rerender } = described("Speedruns run again.");
  const { box, handle } = await editor();
  handle.view.focus();
  rerender("Written elsewhere.");
  act(() => handle.view.dom.blur());
  expect(onSave).not.toHaveBeenCalled();
  await waitFor(() => expect(box.textContent).toBe("Written elsewhere."));
  handle.view.focus();
  writeAtEnd(handle, " Mine.");
  act(() => handle.view.dom.blur());
  expect(onSave.mock.calls).toEqual([["Written elsewhere. Mine.\n", "Written elsewhere."]]);
});

test("keeping the other person's text lets the reader's go, and writes nothing", async () => {
  const { editor, onSave, rerender, scope } = described("Speedruns run again.");
  const { box, handle } = await editor();
  handle.view.focus();
  writeAtEnd(handle, " Mine.");
  rerender("Written elsewhere.");
  const notice = scope.getByRole("alert", { name: "Description of P1, changed by another person" });
  await userEvent.setup().click(within(notice).getByRole("button", { name: "Keep their text" }));
  expect(scope.queryByRole("alert", { name: /changed by another person/ })).toBeNull();
  expect(box.textContent).toBe("Written elsewhere.");
  expect(onSave).not.toHaveBeenCalled();
});

test("the answer to an earlier write of the same text leaves Use my text's write out, and that write's landing is the reader's own", async () => {
  const { answering, editor, onSave, rerender, scope } = described("Speedruns run again.");
  const answer = answering();
  const { box, handle } = await editor();
  handle.view.focus();
  writeAtEnd(handle, " Mine.");
  act(() => handle.view.dom.blur());
  rerender("Written elsewhere.");
  const notice = scope.getByRole("alert", { name: "Description of P1, changed by another person" });
  await userEvent.setup().click(within(notice).getByRole("button", { name: "Use my text" }));
  handle.view.focus();
  writeAtEnd(handle, " More.");
  act(() => handle.view.dom.blur());
  expect(onSave.mock.calls.map(([next]) => next)).toEqual([
    "Speedruns run again. Mine.\n",
    "Speedruns run again. Mine.\n",
    "Speedruns run again. Mine. More.\n",
  ]);
  await answer(0, "refused");
  rerender("Speedruns run again. Mine.\n");
  expect(scope.queryByRole("alert", { name: /changed by another person/ })).toBeNull();
  expect(box.textContent).toBe("Speedruns run again. Mine. More.");
});

function pressUndo(handle: { view: { dom: HTMLElement } }): void {
  act(() => {
    handle.view.dom.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ctrlKey: true, key: "z" })
    );
  });
}

test("one Undo after Use my text gives back the text the editor held before it", async () => {
  const { editor, rerender, scope } = described("Speedruns run again.");
  const { box, handle } = await editor();
  handle.view.focus();
  writeAtEnd(handle, " Mine.");
  rerender("Written elsewhere.");
  const notice = scope.getByRole("alert", { name: "Description of P1, changed by another person" });
  await userEvent.setup().click(within(notice).getByRole("button", { name: "Use my text" }));
  expect(box.textContent).toBe("Speedruns run again. Mine.");
  handle.view.focus();
  pressUndo(handle);
  expect(box.textContent).toBe("Written elsewhere.");
});

test("after Use my text has landed and a newer text arrives, one Undo keeps the newer text", async () => {
  const { answering, editor, rerender, scope } = described("Speedruns run again.");
  const answer = answering();
  const { box, handle } = await editor();
  handle.view.focus();
  writeAtEnd(handle, " Mine.");
  rerender("Written elsewhere.");
  const notice = scope.getByRole("alert", { name: "Description of P1, changed by another person" });
  await userEvent.setup().click(within(notice).getByRole("button", { name: "Use my text" }));
  await answer(0, "landed");
  rerender("Speedruns run again. Mine.\n");
  rerender("Newer, from elsewhere.");
  await waitFor(() => expect(box.textContent).toBe("Newer, from elsewhere."));
  handle.view.focus();
  pressUndo(handle);
  expect(box.textContent).toBe("Newer, from elsewhere.");
});

test("Use my text with no editor drawn names the newest text the server sent, though the editor could draw neither", async () => {
  const { editor, madeOn, onSave, rerender, scope, undrawable } = described("Speedruns run again.");
  undrawable.add("Written elsewhere.").add("Written elsewhere, again.");
  const { handle } = await editor();
  handle.view.focus();
  writeAtEnd(handle, " Mine.");
  const failed = () => scope.queryByText(/This description could not be drawn/);
  rerender("Written elsewhere.");
  await waitFor(() => expect(failed()).not.toBeNull());
  rerender("Written elsewhere, again.");
  expect(failed()).toBeNull();
  await waitFor(() => expect(failed()).not.toBeNull());
  expect(scope.queryByRole("textbox", { name: "Description of P1" })).toBeNull();
  const notice = scope.getByRole("alert", { name: "Description of P1, changed by another person" });
  await userEvent.setup().click(within(notice).getByRole("button", { name: "Use my text" }));
  expect(onSave.mock.calls).toEqual([
    ["Speedruns run again. Mine.\n", "Written elsewhere, again."],
  ]);
  expect(madeOn).toEqual(["Written elsewhere, again."]);
});

test("each write hands on the text the editor held as its edit began, in the form it writes", async () => {
  const { answering, editor, madeOn, onSave, rerender, scope } = described("Speedruns run again.");
  const answer = answering();
  const { handle } = await editor();
  const writeAndLeave = (text: string) => {
    handle.view.focus();
    writeAtEnd(handle, text);
    act(() => handle.view.dom.blur());
  };
  writeAndLeave(" More.");
  await answer(0, "refused");
  writeAndLeave(" Again.");
  await answer(1, "refused");
  rerender("Written elsewhere.");
  writeAndLeave(" Mine.");
  rerender("Bob.");
  const notice = scope.getByRole("alert", { name: "Description of P1, changed by another person" });
  await userEvent.setup().click(within(notice).getByRole("button", { name: "Use my text" }));
  expect(onSave.mock.calls.map(([written]) => written)).toEqual([
    "Speedruns run again. More.\n",
    "Speedruns run again. More. Again.\n",
    "Written elsewhere. Mine.\n",
    "Written elsewhere. Mine.\n",
  ]);
  expect(madeOn).toEqual([
    "Speedruns run again.\n",
    "Speedruns run again. More.\n",
    "Written elsewhere.\n",
    "Written elsewhere.\n",
  ]);
});

test("a read that answers an earlier write while the reader's typing waits leaves that typing made on the text it began on", async () => {
  const { answering, editor, madeOn, onSave, rerender } = described("Speedruns run again.");
  const answer = answering();
  const { handle } = await editor();
  handle.view.focus();
  writeAtEnd(handle, " A");
  act(() => handle.view.dom.blur());
  await answer(0, "landed");
  handle.view.focus();
  writeAtEnd(handle, " B");
  act(() => handle.view.dom.blur());
  await answer(1, "refused");
  handle.view.focus();
  writeAtEnd(handle, " C");
  rerender("Speedruns run again. A\n");
  act(() => handle.view.dom.blur());
  expect(onSave.mock.calls.map(([written]) => written)).toEqual([
    "Speedruns run again. A\n",
    "Speedruns run again. A B\n",
    "Speedruns run again. A B C\n",
  ]);
  expect(madeOn).toEqual([
    "Speedruns run again.\n",
    "Speedruns run again. A\n",
    "Speedruns run again. A B\n",
  ]);
});

test("the page going while a write waits for the typing to rest writes it, once", async () => {
  const { editor, onSave } = described("Speedruns run again.");
  const { handle } = await editor();
  handle.view.focus();
  await onFakeClock(async () => {
    writeAtEnd(handle, " More.");
    expect(onSave).not.toHaveBeenCalled();
    act(() => {
      window.dispatchEvent(new Event("pagehide"));
    });
    expect(onSave.mock.calls).toEqual([["Speedruns run again. More.\n", "Speedruns run again."]]);
    await jump(SAVE_AFTER_MS);
  });
  expect(onSave).toHaveBeenCalledTimes(1);
});

test("the keyboard reaches the editor as it reaches any field", async () => {
  const { editor, view } = described(OUTLINE);
  const { box } = await editor();
  const before = view.container.ownerDocument.createElement("button");
  view.container.prepend(before);
  before.focus();
  await userEvent.setup().tab();
  expect(document.activeElement).toBe(box);
});

test("a reader who may not write reads it in the same editor, read-only", async () => {
  const { editor, onSave } = described(OUTLINE, false);
  const { box, handle } = await editor();
  expect(box.classList.contains("ProseMirror")).toBe(true);
  expect(box.getAttribute("contenteditable")).toBe("false");
  expect(box.getAttribute("aria-readonly")).toBe("true");
  expect(within(box).getByRole("heading", { name: "Why" })).toBeDefined();
  expect(handle.view.editable).toBe(false);
  expect(onSave).not.toHaveBeenCalled();
});

test("an empty description says none is written: above the empty editor for a writer, alone for a reader", async () => {
  const writer = described("");
  const { box } = await writer.editor();
  expect(writer.scope.getByText("No description is written. Write one below.")).toBeDefined();
  expect(box.textContent).toBe("");
  writer.view.unmount();

  const reader = described("", false);
  expect(await reader.scope.findByText("No description is written.")).toBeDefined();
  expect(reader.scope.queryByRole("textbox")).toBeNull();
});

test("an empty description reveals the editor's root once the editor is built", async () => {
  const { scope } = described("");
  const box = await scope.findByRole("textbox", { hidden: true, name: "Description of P1" });
  const root = box.closest<HTMLElement>(".proof-editor");
  expect(root).not.toBeNull();
  expect(root?.style.display).not.toBe("none");
});

test("until its editor is built the description is drawn in the editor's boxes, and the editor takes its place in one commit", async () => {
  const build = Promise.withResolvers<void>();
  const { editor, scope, view } = described(OUTLINE, true, undefined, undefined, build.promise);
  const box = view.container.querySelector<HTMLElement>(".dispatch-description");
  if (box === null) throw new Error("the description drew no box");
  const root = box.firstElementChild;
  if (!(root instanceof HTMLElement)) throw new Error("the description's box holds no root");
  const drawnText = () =>
    [...box.querySelectorAll<HTMLElement>(`.${EDITOR_BOXES.root}`)].find(
      (candidate) => candidate !== root && candidate.querySelector("[contenteditable]") === null
    );

  const drawn = await waitFor(() => {
    const found = drawnText();
    if (found === undefined) throw new Error("no text is drawn in the editor's boxes");
    return found;
  });
  const container = drawn.firstElementChild;
  const content = container?.firstElementChild;
  expect(container?.className).toBe(EDITOR_BOXES.container);
  expect(content?.className).toBe(EDITOR_BOXES.view);
  expect(within(drawn).getByRole("heading", { name: "Why" })).toBeDefined();
  expect(
    within(drawn)
      .getAllByRole("listitem")
      .map((item) => item.textContent)
  ).toEqual(["Every machine runs the daemon", "Nothing waits on the old build"]);
  expect(scope.queryByRole("textbox", { hidden: true, name: "Description of P1" })).toBeNull();
  const drawnTags = [...(content?.querySelectorAll("*") ?? [])].map((element) => element.tagName);

  const faults: string[] = [];
  const watch = new MutationObserver(() => {
    const shown = root.querySelector("[contenteditable]") !== null && root.style.display !== "none";
    const standing = drawnText() !== undefined;
    if (shown === standing) faults.push(shown ? "both" : "neither");
  });
  watch.observe(box, { attributes: true, childList: true, subtree: true });
  build.resolve();
  const { handle } = await editor();
  watch.disconnect();
  expect(faults, "a moment held both the editor and the drawn text, or neither").toEqual([]);
  expect(drawnText()).toBeUndefined();

  expect(root.classList.contains(EDITOR_BOXES.root)).toBe(true);
  expect(handle.view.dom.parentElement?.classList.contains(EDITOR_BOXES.container)).toBe(true);
  for (const name of EDITOR_BOXES.view.split(" ")) {
    expect(handle.view.dom.classList.contains(name), `the editor's view is classed ${name}`).toBe(
      true
    );
  }
  expect([...handle.view.dom.querySelectorAll("*")].map((element) => element.tagName)).toEqual(
    drawnTags
  );
});

const CITING =
  "Ship dispatch://CORE-2 first, then CORE-2 again, as dispatch://CORE-1/ask/ask-1 asks and " +
  "dispatch://CORE-1/artifact/design writes down.";

const CITED: readonly ReferenceTarget[] = [
  {
    gone: false,
    kind: "issue",
    name: "Fix the thing",
    ref: "dispatch://CORE-2",
    status: "in_progress",
  },
  {
    author: { id: "alice", kind: "user" },
    gone: false,
    kind: "ask",
    name: "Which way round?",
    ref: "dispatch://CORE-1/ask/ask-1",
  },
  { gone: false, kind: "artifact", name: "design.md", ref: "dispatch://CORE-1/artifact/design" },
];

function titlesIn(element: Element): string[] {
  return Array.from(
    element.querySelectorAll(".dispatch-reference"),
    (title) =>
      `${title.getAttribute("data-dispatch-href")} | ${title.getAttribute("aria-label")} | ${title.textContent}`
  );
}

test("the titles the priorities read answers stand in the drawn text and in the first commit that shows the editor, and no reference is read", async () => {
  const targetsRead = spyOn(api, "getReferenceTargets");
  const readsRead = spyOn(api, "getReferenceReads");
  try {
    const build = Promise.withResolvers<void>();
    const { editor, view } = described(CITING, true, undefined, undefined, build.promise, CITED);
    const box = view.container.querySelector<HTMLElement>(".dispatch-description");
    if (box === null) throw new Error("the description drew no box");
    const root = box.firstElementChild;
    if (!(root instanceof HTMLElement)) throw new Error("the description's box holds no root");
    const drawn = await waitFor(() => {
      const found = [...box.querySelectorAll<HTMLElement>(`.${EDITOR_BOXES.root}`)].find(
        (candidate) => candidate !== root && candidate.querySelector("[contenteditable]") === null
      );
      if (found === undefined) throw new Error("no text is drawn in the editor's boxes");
      return found;
    });
    const titles = titlesIn(drawn);
    expect(titles).toEqual([
      "dispatch://CORE-2 | CORE-2, In progress, Fix the thing |  CORE-2",
      "dispatch://CORE-2 | CORE-2, In progress, Fix the thing |  CORE-2",
      "dispatch://CORE-1/ask/ask-1 | null | CORE-1 · question by alice",
      "dispatch://CORE-1/artifact/design | null | design.md",
    ]);

    const shown: string[][] = [];
    const watch = new MutationObserver(() => {
      if (root.querySelector("[contenteditable]") !== null && root.style.display !== "none") {
        shown.push(titlesIn(root));
      }
    });
    watch.observe(box, { attributes: true, childList: true, subtree: true });
    build.resolve();
    await editor();
    watch.disconnect();
    expect(shown.length, "no change of the box showed the editor").toBeGreaterThan(0);
    expect(shown[0], "the first commit that shows the editor draws other titles").toEqual(titles);
    expect(shown.filter((each) => each.join() !== titles.join())).toEqual([]);
    expect(targetsRead).not.toHaveBeenCalled();
    expect(readsRead).not.toHaveBeenCalled();
  } finally {
    targetsRead.mockRestore();
    readsRead.mockRestore();
  }
});

test("the server's text in the editor's own reading of the text the edit started from is no change, and leaves the reader's typing", async () => {
  const { editor, onSave, rerender, scope } = described(OUTLINE);
  const { box, handle } = await editor();
  handle.view.focus();
  writeAtEnd(handle, " Mine.");
  rerender(OUTLINE_READ_BACK);
  expect(scope.queryByRole("alert", { name: /changed by another person/ })).toBeNull();
  expect(box.textContent).toContain("old build Mine.");
  act(() => handle.view.dom.blur());
  expect(onSave.mock.calls).toEqual([
    [
      "# Why\n\n* Every machine runs the daemon\n* Nothing waits on the old build Mine.\n",
      OUTLINE_READ_BACK,
    ],
  ]);
});

const NESTED = `${"*a ".repeat(4_000)}b${" c*".repeat(4_000)}`;

const NESTED_TREE = asText(NESTED);

const NOT_MARKDOWN =
  "Dispatch cannot read this description as markdown, so it cannot be edited on this page.";

const PLAN = "# Why\n\n- first host\n- second host\n\nShip **every** host, *then* check.";

const PLAN_WRITTEN =
  "# Why\n\n* first host\n* second host\n\nShip **every** host, *then* check. Done.\n";

function asText(markdown: string): DisplayTree {
  const paragraph = (part: string) => ({
    content: part
      .split("\n")
      .flatMap((line, at) => [
        ...(at === 0 ? [] : [{ attrs: { isInline: false }, type: "hardbreak" }]),
        { text: line, type: "text" },
      ]),
    type: "paragraph",
  });
  return { content: markdown.trimEnd().split("\n\n").map(paragraph), type: "doc" };
}

const PLAN_AS_TEXT = asText(PLAN);

const ELSEWHERE = "# Why\n\n- first host\n\nShip one host first.";

function drawsReading(box: HTMLElement, markdown: string): void {
  expect(box.textContent).toBe(markdown.trimEnd().split(/\n+/).join(""));
  expect(within(box).queryByRole("heading")).toBeNull();
  expect(box.getAttribute("contenteditable")).toBe("false");
  const why = box.getAttribute("aria-describedby");
  expect(why === null ? null : document.getElementById(why)?.textContent).toBe(NOT_MARKDOWN);
}

test.each([
  ["a reader who may not write it", false],
  ["a person who may write it", true],
] as const)(
  "a description the server cannot read as markdown is drawn from its tree for %s, read-only, with the line that says why, and nothing parses it or is written from it",
  async (_reader, canWrite) => {
    const worker = installFakeParseWorker();
    const parses = countEngineParses();
    try {
      const { editor, imports, onSave, scope, view } = described(
        NESTED,
        canWrite,
        NESTED_TREE,
        false
      );
      const { box, handle } = await editor();
      expect(box.getAttribute("contenteditable")).toBe("false");
      expect(box.getAttribute("aria-readonly")).toBe("true");
      expect(box.textContent).toBe(NESTED);
      expect(box.querySelector("em, strong")).toBeNull();
      const why = scope.getByText(NOT_MARKDOWN);
      expect(box.getAttribute("aria-describedby")).toBe(why.id);
      await act(() => flushTasks());
      expect(worker.requests.map((request) => request.markdown.length)).toEqual([]);
      expect(parses.count()).toBe(0);
      expect(imports).toEqual([]);
      await onFakeClock(async () => {
        writeAtEnd(handle, " x");
        await jump(SAVE_AFTER_MS);
      });
      act(() => {
        window.dispatchEvent(new Event("pagehide"));
      });
      view.unmount();
      expect(onSave).not.toHaveBeenCalled();
    } finally {
      parses.restore();
    }
  }
);

test("another person's text the server cannot read as markdown arrives in a writer's editor from its tree, read-only from then on, and nothing parses it or is written from it", async () => {
  const stored = "Speedruns run again.";
  const { editor, imports, onSave, rerender, scope } = described(
    stored,
    true,
    displayTree(stored),
    true
  );
  const { box, handle } = await editor();
  expect(box.getAttribute("contenteditable")).toBe("true");
  const parses = countEngineParses();
  try {
    handle.view.focus();
    rerender(NESTED, true, NESTED_TREE, false);
    await waitFor(() => expect(box.textContent).toBe(NESTED));
    expect(box.getAttribute("contenteditable")).toBe("false");
    expect(box.getAttribute("aria-readonly")).toBe("true");
    expect(scope.getByText(NOT_MARKDOWN)).toBeDefined();
    expect(box.querySelector("em, strong")).toBeNull();
    expect(parses.count()).toBe(0);
    expect(imports).toEqual([stored.length]);
    writeAtEnd(handle, " x");
    act(() => handle.view.dom.blur());
    expect(onSave).not.toHaveBeenCalled();
  } finally {
    parses.restore();
  }
});

test("a writer's editor takes in, as its markdown, a description the server's parser takes whole, and a one-word edit writes its heading, its list and its stars back with nothing escaped", async () => {
  const { editor, imports, onSave, scope } = described(PLAN, true, displayTree(PLAN), true);
  const { box, handle } = await editor();
  expect(box.getAttribute("contenteditable")).toBe("true");
  expect(imports).toEqual([PLAN.length]);
  expect(within(box).getByRole("heading", { name: "Why" })).toBeDefined();
  expect(scope.queryByText(NOT_MARKDOWN)).toBeNull();
  handle.view.focus();
  writeAtEnd(handle, " Done.");
  act(() => handle.view.dom.blur());
  expect(onSave.mock.calls).toEqual([[PLAN_WRITTEN, PLAN]]);
});

test("an answer that says nothing of its reading, a pod's of the build before this one, fills a writer's editor from the markdown and a reader's who may not write from the tree", async () => {
  const writer = described(PLAN, true, PLAN_AS_TEXT);
  const { box, handle } = await writer.editor();
  expect(box.getAttribute("contenteditable")).toBe("true");
  expect(writer.imports).toEqual([PLAN.length]);
  expect(within(box).getByRole("heading", { name: "Why" })).toBeDefined();
  expect(writer.scope.queryByText(NOT_MARKDOWN)).toBeNull();
  handle.view.focus();
  writeAtEnd(handle, " Done.");
  act(() => handle.view.dom.blur());
  expect(writer.onSave.mock.calls).toEqual([[PLAN_WRITTEN, PLAN]]);
  writer.view.unmount();

  const reader = described(PLAN, false, PLAN_AS_TEXT);
  const { box: read } = await reader.editor();
  expect(read.getAttribute("contenteditable")).toBe("false");
  expect(reader.imports).toEqual([]);
  expect(within(read).queryByRole("heading")).toBeNull();
  expect(read.textContent).toContain("# Why");
  expect(reader.scope.queryByText(NOT_MARKDOWN)).toBeNull();
});

test("an editor drawn from the reading of a text the server said it cannot read as markdown takes the text in as markdown once an answer that says nothing of it lets the writer write, so no keystroke writes the reading", async () => {
  const { editor, imports, onSave, rerender, scope } = described(PLAN, true, PLAN_AS_TEXT, false);
  const { box, handle } = await editor();
  expect(box.getAttribute("contenteditable")).toBe("false");
  expect(imports).toEqual([]);
  rerender(PLAN, true, PLAN_AS_TEXT, undefined);
  await waitFor(() => expect(box.getAttribute("contenteditable")).toBe("true"));
  expect(imports).toEqual([PLAN.length]);
  expect(within(box).getByRole("heading", { name: "Why" })).toBeDefined();
  expect(scope.queryByText(NOT_MARKDOWN)).toBeNull();
  handle.view.focus();
  writeAtEnd(handle, " Done.");
  act(() => handle.view.dom.blur());
  expect(onSave.mock.calls).toEqual([[PLAN_WRITTEN, PLAN]]);
});

test("a description the reader has just written is drawn from its own text, never from the tree of the stored one", async () => {
  const stored = "The **old** plan.";
  const { editor, onSave } = described(stored, true, displayTree(stored), true);
  const { box, handle } = await editor();
  expect(within(box).getByText("old").tagName).toBe("STRONG");
  handle.view.focus();
  selectText(handle, "old");
  const { view } = handle;
  const emphasis = view.state.schema.marks.emphasis;
  if (emphasis === undefined) throw new Error("the editor has no emphasis mark");
  view.dispatch(
    view.state.tr.replaceSelectionWith(view.state.schema.text("new", [emphasis.create()]), false)
  );
  act(() => handle.view.dom.blur());
  expect(onSave.mock.calls).toEqual([["The *new* plan.\n", stored]]);
  expect(within(box).getByText("new").tagName).toBe("EM");
  expect(within(box).queryByText("old")).toBeNull();
});

test("a writer's write answered after the server said it cannot read the old text as markdown leaves the editor on the answer's reading, and no reading is ever offered or written as the writer's text", async () => {
  const { editor, onSave, rerender, scope, view } = described(PLAN, true, displayTree(PLAN), true);
  const { box, handle } = await editor();
  handle.view.focus();
  await onFakeClock(async () => {
    writeAtEnd(handle, " Done.");
    await jump(SAVE_AFTER_MS);
    expect(onSave.mock.calls).toEqual([[PLAN_WRITTEN, PLAN]]);
    rerender(PLAN, true, PLAN_AS_TEXT, false);
    rerender(PLAN_WRITTEN, true, asText(PLAN_WRITTEN), false);
    rerender(ELSEWHERE, true, asText(ELSEWHERE), false);
    const offered = scope.queryByRole("alert", { name: /changed by another person/ });
    if (offered !== null) {
      act(() => within(offered).getByRole("button", { name: "Use my text" }).click());
    }
    expect(onSave.mock.calls.flat().filter((written) => /\\[#*-]/.test(written))).toEqual([]);
    expect(onSave.mock.calls).toEqual([[PLAN_WRITTEN, PLAN]]);
    expect(offered).toBeNull();
    drawsReading(box, ELSEWHERE);
    act(() => handle.view.dom.blur());
    act(() => {
      window.dispatchEvent(new Event("pagehide"));
    });
  });
  view.unmount();
  expect(onSave).toHaveBeenCalledTimes(1);
});

test("a writer's editor draws the reading of a text the server cannot read as markdown only once the typing in it is written and answered, and writes that typing once, as typed", async () => {
  const { editor, onSave, rerender } = described(PLAN, true, displayTree(PLAN), true);
  const { box, handle } = await editor();
  handle.view.focus();
  await onFakeClock(async () => {
    writeAtEnd(handle, " Done.");
    rerender(PLAN, true, PLAN_AS_TEXT, false);
    expect(within(box).getByRole("heading", { name: "Why" })).toBeDefined();
    expect(box.textContent).toContain("check. Done.");
    expect(onSave).not.toHaveBeenCalled();
    await jump(SAVE_AFTER_MS);
    expect(onSave.mock.calls).toEqual([[PLAN_WRITTEN, PLAN]]);
    rerender(PLAN_WRITTEN, true, asText(PLAN_WRITTEN), false);
    drawsReading(box, PLAN_WRITTEN);
    act(() => handle.view.dom.blur());
    await jump(SAVE_AFTER_MS);
  });
  expect(onSave).toHaveBeenCalledTimes(1);
});

test("a writer's write that ends without landing, after the server said it cannot read the stored text as markdown, leaves the editor on that text's reading", async () => {
  const { editor, onSave, rerender } = described(PLAN, true, displayTree(PLAN), true);
  const answer = Promise.withResolvers<WriteAnswer>();
  onSave.mockImplementation(() => answer.promise);
  const { box, handle } = await editor();
  handle.view.focus();
  await onFakeClock(async () => {
    writeAtEnd(handle, " Done.");
    await jump(SAVE_AFTER_MS);
    expect(onSave.mock.calls).toEqual([[PLAN_WRITTEN, PLAN]]);
    rerender(PLAN, true, PLAN_AS_TEXT, false);
    expect(box.textContent).toContain("check. Done.");
    await act(async () => {
      answer.resolve("refused");
      await answer.promise;
    });
    drawsReading(box, PLAN);
    act(() => handle.view.dom.blur());
    await jump(SAVE_AFTER_MS);
  });
  expect(onSave).toHaveBeenCalledTimes(1);
});

test("a writer's write answered after the editor drew another person's reading is taken in, and the text kept beside the editor as theirs is the one they wrote, never a reading", async () => {
  const { editor, onSave, rerender, scope } = described(PLAN, true, displayTree(PLAN), true);
  const { box, handle } = await editor();
  handle.view.focus();
  await onFakeClock(async () => {
    writeAtEnd(handle, " Done.");
    await jump(SAVE_AFTER_MS);
    expect(onSave.mock.calls).toEqual([[PLAN_WRITTEN, PLAN]]);
    rerender(PLAN, true, PLAN_AS_TEXT, false);
    rerender(ELSEWHERE, true, asText(ELSEWHERE), false);
    drawsReading(box, ELSEWHERE);
    const notice = scope.getByRole("alert", {
      name: "Description of P1, changed by another person",
    });
    expect(notice.textContent).toContain(PLAN_WRITTEN);
    expect(notice.textContent).not.toMatch(/\\[#*-]/);
    rerender(PLAN_WRITTEN, true, asText(PLAN_WRITTEN), false);
    drawsReading(box, PLAN_WRITTEN);
    expect(scope.queryByRole("alert", { name: /changed by another person/ })).toBeNull();
  });
  expect(onSave.mock.calls).toEqual([[PLAN_WRITTEN, PLAN]]);
});

test("Use my text beside an editor the reader does not write in, drawn from the server's reading, writes the kept text as it is, and nothing drawn from the reading", async () => {
  const { editor, madeOn, onSave, rerender, scope } = described(
    PLAN,
    true,
    displayTree(PLAN),
    true
  );
  const { box, handle } = await editor();
  handle.view.focus();
  await onFakeClock(async () => {
    writeAtEnd(handle, " Done.");
    await jump(SAVE_AFTER_MS);
    rerender(PLAN, true, PLAN_AS_TEXT, false);
    rerender(ELSEWHERE, true, asText(ELSEWHERE), false);
    drawsReading(box, ELSEWHERE);
  });
  const reading = handle.getMarkdown();
  const notice = scope.getByRole("alert", { name: "Description of P1, changed by another person" });
  act(() => within(notice).getByRole("button", { name: "Use my text" }).click());
  expect(onSave.mock.calls.map(([written]) => written)).not.toContain(reading);
  expect(onSave.mock.calls.flat().filter((written) => /\\[#*-]/.test(written))).toEqual([]);
  expect(onSave.mock.calls).toEqual([
    [PLAN_WRITTEN, PLAN],
    [PLAN_WRITTEN, ELSEWHERE],
  ]);
  const [first] = madeOn;
  expect(madeOn).toEqual([first, first]);
});

test("a change to an editor that holds the server's reading is never written, whatever made it", async () => {
  const { editor, onSave, rerender, view } = described(PLAN, true, displayTree(PLAN), true);
  const { box, handle } = await editor();
  handle.view.focus();
  rerender(ELSEWHERE, true, asText(ELSEWHERE), false);
  drawsReading(box, ELSEWHERE);
  await onFakeClock(async () => {
    writeAtEnd(handle, " Done.");
    expect(handle.getMarkdown()).toContain("Done.");
    act(() => handle.view.dom.blur());
    await jump(SAVE_AFTER_MS);
    act(() => {
      window.dispatchEvent(new Event("pagehide"));
    });
  });
  view.unmount();
  expect(onSave).not.toHaveBeenCalled();
});

test.each([
  ["one the server's parser takes whole", true],
  ["one the server's parser does not take whole", false],
] as const)(
  "a write made once the page drew another person's text, %s, and before the editor took it in, names the text the editor started from",
  async (_text, exact) => {
    const { beforeEffects, editor, onSave, rerender, scope } = described(
      PLAN,
      true,
      displayTree(PLAN),
      true
    );
    const { box, handle } = await editor();
    handle.view.focus();
    await onFakeClock(async () => {
      writeAtEnd(handle, " Done.");
      beforeEffects(() => jest.advanceTimersByTime(SAVE_AFTER_MS));
      rerender(ELSEWHERE, true, exact ? displayTree(ELSEWHERE) : asText(ELSEWHERE), exact);
      await jump(SAVE_AFTER_MS);
    });
    expect(onSave.mock.calls).toEqual([[PLAN_WRITTEN, PLAN]]);
    expect(box.textContent).toContain("Ship one host first.");
    expect(box.textContent).not.toContain("Done.");
    const notice = scope.getByRole("alert", {
      name: "Description of P1, changed by another person",
    });
    expect(notice.textContent).toContain(PLAN_WRITTEN);
    act(() => handle.view.dom.blur());
    expect(onSave).toHaveBeenCalledTimes(1);
  }
);

test("a refused description stays the reader's text in the editor, and the next leave leaves it to the shell's Retry", async () => {
  const { answering, editor, onSave } = described("Speedruns run again.");
  const answer = answering();
  const { box, handle } = await editor();
  handle.view.focus();
  writeAtEnd(handle, " More.");
  act(() => handle.view.dom.blur());
  expect(onSave.mock.calls).toEqual([["Speedruns run again. More.\n", "Speedruns run again."]]);
  await answer(0, "refused");
  expect(box.textContent).toBe("Speedruns run again. More.");
  handle.view.focus();
  act(() => handle.view.dom.blur());
  expect(onSave).toHaveBeenCalledTimes(1);
});

test("the answer to an earlier description write landing under the reader writes the later text once", async () => {
  const { editor, onSave, rerender } = described("");
  const { box, handle } = await editor();
  handle.view.focus();
  await onFakeClock(async () => {
    writeAtEnd(handle, "A");
    await jump(SAVE_AFTER_MS);
    writeAtEnd(handle, "B");
    await jump(SAVE_AFTER_MS);
  });
  expect(onSave.mock.calls).toEqual([
    ["A\n", ""],
    ["AB\n", ""],
  ]);
  rerender("A\n");
  expect(box.textContent).toBe("AB");
  act(() => handle.view.dom.blur());
  expect(onSave).toHaveBeenCalledTimes(2);
});

test("a description is drawn from the tree the priorities read sends", async () => {
  const tree = displayTree("Ship the **daemon** first.");
  const parses = countEngineParses();
  try {
    const { editor, imports } = described("Ship the **daemon**.", false, tree);
    const { box } = await editor();
    expect(box.textContent).toBe("Ship the daemon first.");
    expect(box.querySelector("strong")?.textContent).toBe("daemon");
    expect(imports).toEqual([]);
    expect(parses.count()).toBe(0);
  } finally {
    parses.restore();
  }
});

test("a writer's editor hosts the reference picker under the description's row of the writing list, and a reader's does not", async () => {
  const writer = described("Speedruns run again.");
  await writer.editor();
  await waitFor(() => expect(writer.pickers).toEqual([true]));
  writer.view.unmount();

  const reader = described("Speedruns run again.", false);
  await reader.editor();
  expect(reader.pickers).toEqual([]);
});
