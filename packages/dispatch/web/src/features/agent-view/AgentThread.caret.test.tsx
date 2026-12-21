import { beforeAll, expect, test } from "bun:test";
import {
  type AssistantRuntime,
  AssistantRuntimeProvider,
  type ThreadComposerRuntime,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import { act, type RenderResult } from "@testing-library/react";
import { createRef, type ReactNode, type Ref, useImperativeHandle, useState } from "react";

import { renderWithQueries as render } from "../../__tests__/query-provider";
import { NO_SESSION_SENDS } from "../conversation/useSessionSends";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentThread } from "./AgentThread";

// The thread draws through the shared renderer, whose Markdown engine loads lazily, and rows run
// in random order.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

interface Controls {
  readonly composer: ThreadComposerRuntime;
  readonly queueParentRender: () => void;
}

interface HarnessProps {
  readonly afterInput: (composer: ThreadComposerRuntime) => void;
  readonly controls: Ref<Controls>;
}

const MESSAGES: ThreadMessageLike[] = [];
const CONTENT_IDS: string[] = [];

function Harness(props: HarnessProps): ReactNode {
  const runtime = useExternalStoreRuntime({
    convertMessage: (message: ThreadMessageLike) => message,
    isRunning: false,
    messages: MESSAGES,
    onNew: async () => undefined,
  });
  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <ThreadHarness {...props} runtime={runtime} />
    </AssistantRuntimeProvider>
  );
}

// The notice is state below the provider, so its change renders AgentThread and not the runtime.
function ThreadHarness({
  afterInput,
  controls,
  runtime,
}: HarnessProps & { readonly runtime: AssistantRuntime }): ReactNode {
  const [notice, setNotice] = useState<string>();
  useImperativeHandle(controls, () => ({
    composer: runtime.thread.composer,
    queueParentRender: () => setNotice("The session is quiet."),
  }));
  return (
    // React's change event bubbles here after the input's own handler has set the composer's
    // text, and before the event's render publishes it.
    <div onChange={() => afterInput(runtime.thread.composer)}>
      <AgentThread
        commands={undefined}
        composer={runtime.thread.composer}
        contentIds={CONTENT_IDS}
        empty="Nothing yet."
        front
        held={false}
        initialPlace={null}
        modes={["steer"]}
        messages={[]}
        notice={notice}
        onOpenSubagent={() => {}}
        onPickMode={() => {}}
        onPlace={() => {}}
        openedSubagent={undefined}
        ownSendCount={0}
        pills={false}
        sessionName="session-1"
        wide={false}
        placeholder="Message the session…"
        replayCount={0}
        resetKey="session-1"
        sends={NO_SESSION_SENDS}
        sessionId="session-1"
      />
    </div>
  );
}

interface ComposerResize {
  /** Calls each observer of `target` with one entry `width` px wide, outside `act`. */
  readonly resize: (target: Element, width: number) => void;
  readonly restore: () => void;
}

// `installResizeObserver` in `__tests__/scroll-box.ts` calls back with no entry and inside `act`;
// the box's width state needs an entry, and the race needs the update queued outside `act`.
function installComposerResizeObserver(): ComposerResize {
  const original = globalThis.ResizeObserver;
  const live = new Set<ObserverStub>();

  class ObserverStub implements ResizeObserver {
    readonly targets = new Set<Element>();
    readonly callback: ResizeObserverCallback;

    constructor(callback: ResizeObserverCallback) {
      this.callback = callback;
      live.add(this);
    }

    observe(target: Element): void {
      this.targets.add(target);
    }

    unobserve(target: Element): void {
      this.targets.delete(target);
    }

    disconnect(): void {
      live.delete(this);
    }
  }

  globalThis.ResizeObserver = ObserverStub;
  return {
    resize: (target, width) => {
      const size = [{ blockSize: 44, inlineSize: width }];
      const entry: ResizeObserverEntry = {
        borderBoxSize: size,
        contentBoxSize: size,
        contentRect: new DOMRect(0, 0, width, 44),
        devicePixelContentBoxSize: size,
        target,
      };
      const watching = [...live].filter((observer) => observer.targets.has(target));
      if (watching.length === 0) throw new Error("No ResizeObserver watches the message box.");
      for (const observer of watching) observer.callback([entry], observer);
    },
    restore: () => {
      globalThis.ResizeObserver = original;
    },
  };
}

interface ValueWrites {
  /** Every value written through the element's own `value` setter, in order. */
  readonly writes: string[];
  readonly restore: () => void;
}

/** Records each write of `input.value` and passes it on to React's value tracker, which owns
 *  the element's own accessor. */
function watchValueWrites(input: HTMLTextAreaElement): ValueWrites {
  const tracker = Object.getOwnPropertyDescriptor(input, "value");
  if (tracker?.get === undefined || tracker.set === undefined) {
    throw new Error("The message box has no value tracker of React's.");
  }
  const { get, set } = tracker;
  const writes: string[] = [];
  Object.defineProperty(input, "value", {
    ...tracker,
    get(this: HTMLTextAreaElement) {
      return get.call(this);
    },
    set(this: HTMLTextAreaElement, value: string) {
      writes.push(value);
      set.call(this, value);
    },
  });
  return { restore: () => Object.defineProperty(input, "value", tracker), writes };
}

/** Types `text` over the selection as a browser does: the prototype's setter, which React's
 *  tracker does not see, the caret after the text, then a native `input` event. */
function typeText(input: HTMLTextAreaElement, text: string, isComposing = false): void {
  const native = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value");
  if (native?.set === undefined) throw new Error("HTMLTextAreaElement has no value setter.");
  const start = input.selectionStart;
  native.set.call(
    input,
    input.value.slice(0, start) + text + input.value.slice(input.selectionEnd)
  );
  input.setSelectionRange(start + text.length, start + text.length);
  input.dispatchEvent(
    new InputEvent("input", {
      bubbles: true,
      data: text,
      inputType: isComposing ? "insertCompositionText" : "insertText",
      isComposing,
    })
  );
}

const reactGlobals = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };

/** Runs `queue` outside `act`, so React schedules what it queues as a browser does rather than
 *  in act's own queue, and lets React's scheduler finish it before act's rule comes back. Under
 *  Bun the scheduler's tasks are immediates. */
async function outsideAct(queue: () => void): Promise<void> {
  const acting = reactGlobals.IS_REACT_ACT_ENVIRONMENT;
  reactGlobals.IS_REACT_ACT_ENVIRONMENT = false;
  try {
    queue();
    for (let turn = 0; turn < 10; turn += 1) {
      const { promise, resolve } = Promise.withResolvers<void>();
      setImmediate(resolve);
      await promise;
    }
  } finally {
    reactGlobals.IS_REACT_ACT_ENVIRONMENT = acting;
  }
}

interface Composer {
  readonly composer: ThreadComposerRuntime;
  readonly input: HTMLTextAreaElement;
  readonly queueParentRender: () => void;
  readonly resize: (width: number) => void;
  readonly writes: readonly string[];
}

/** Mounts the thread with `draft` typed into its box and the caret at `caret`, then runs `body`
 *  with the box's value writes recorded from there on. */
async function withComposer(
  draft: string,
  caret: number,
  body: (composer: Composer) => Promise<void>,
  afterInput: (composer: ThreadComposerRuntime) => void = () => {}
): Promise<void> {
  const sizes = installComposerResizeObserver();
  const controls = createRef<Controls>();
  let view: RenderResult | undefined;
  let watched: ValueWrites | undefined;
  try {
    view = render(<Harness afterInput={afterInput} controls={controls} />);
    const input = view.getByRole("textbox", { name: "Message the session…" });
    const mounted = controls.current;
    if (!(input instanceof HTMLTextAreaElement) || mounted === null) {
      throw new Error("The thread's composer did not mount.");
    }
    await act(async () => {
      input.focus();
      if (draft !== "") typeText(input, draft);
      input.setSelectionRange(caret, caret);
    });
    expect(mounted.composer.getState().text).toBe(draft);
    expect(input.value).toBe(draft);
    watched = watchValueWrites(input);
    await body({
      composer: mounted.composer,
      input,
      queueParentRender: mounted.queueParentRender,
      resize: (width) => sizes.resize(input, width),
      writes: watched.writes,
    });
  } finally {
    try {
      watched?.restore();
      view?.unmount();
    } finally {
      sizes.restore();
    }
  }
}

test("composer caret: a width render queued before a keystroke writes no older text", async () => {
  await withComposer("abcd", 2, async ({ composer, input, resize, writes }) => {
    await outsideAct(() => {
      resize(480);
      typeText(input, "x");
    });

    expect(writes).toEqual([]);
    expect(composer.getState().text).toBe("abxcd");
    expect(input.value).toBe("abxcd");
    expect([input.selectionStart, input.selectionEnd]).toEqual([3, 3]);
  });
});

test("composer caret: a parent render queued before a keystroke writes no older text", async () => {
  await withComposer("abcd", 2, async ({ composer, input, queueParentRender, writes }) => {
    await outsideAct(() => {
      queueParentRender();
      typeText(input, "x");
    });

    expect(writes).toEqual([]);
    expect(composer.getState().text).toBe("abxcd");
    expect(input.value).toBe("abxcd");
    expect([input.selectionStart, input.selectionEnd]).toEqual([3, 3]);
  });
});

// happy-dom has no `execCommand`, so the box's history writes an undo and a redo back through the
// composer's `setText`, as a browser does where the native edit command is unavailable. Neither
// caret it restores is the end of the box.
test("composer caret: an undo and a redo written back through the composer write no older text", async () => {
  await withComposer("abcd", 2, async ({ composer, input, writes }) => {
    // A press and its release in the box end the draft's typed run and settle the caret where the
    // draft left it, so the undo takes back the `x` alone and puts the caret before it.
    await act(async () => {
      input.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      input.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
      typeText(input, "x");
    });
    expect(input.value).toBe("abxcd");

    const readings = [];
    for (const key of ["z", "y"]) {
      const from = writes.length;
      await outsideAct(() => {
        input.dispatchEvent(
          new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ctrlKey: true, key })
        );
      });
      readings.push({
        caret: [input.selectionStart, input.selectionEnd],
        composer: composer.getState().text,
        value: input.value,
        writes: writes.slice(from),
      });
    }

    expect(readings).toEqual([
      { caret: [2, 2], composer: "abcd", value: "abcd", writes: ["abcd"] },
      { caret: [3, 3], composer: "abxcd", value: "abxcd", writes: ["abxcd"] },
    ]);
  });
});

test.each([
  { draft: "", caret: 0, typed: "a", name: "clears a one-character draft back to empty" },
  { draft: "abcd", caret: 2, typed: "x", name: "restores the draft from before the keystroke" },
])(
  "composer caret: a composer that $name in the keystroke's own task keeps its text",
  async ({ caret, draft, typed }) => {
    const typedText = draft.slice(0, caret) + typed + draft.slice(caret);
    const seen: string[] = [];
    let armed = false;
    await withComposer(
      draft,
      caret,
      async ({ composer, input, resize, writes }) => {
        armed = true;
        await act(async () => typeText(input, typed));

        expect(seen).toEqual([typedText]);
        expect(composer.getState().text).toBe(draft);
        expect(input.value).toBe(draft);
        expect(writes).not.toContain(typedText);

        await act(async () => resize(480));
        expect(composer.getState().text).toBe(draft);
        expect(input.value).toBe(draft);
        expect(writes).not.toContain(typedText);
      },
      (composer) => {
        if (!armed) return;
        armed = false;
        seen.push(composer.getState().text);
        composer.setText(draft);
      }
    );
  }
);

// happy-dom carries no input method: the row dispatches the events a composition sends and reads
// what the page does with them, and proves nothing of a real IME's own state.
test("composer caret: a width render queued inside a composition writes no older text", async () => {
  await withComposer("abcd", 2, async ({ composer, input, resize, writes }) => {
    await act(async () => {
      input.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }));
      typeText(input, "日", true);
      input.setSelectionRange(2, 3);
    });
    expect(composer.getState().text).toBe("ab日cd");

    await outsideAct(() => {
      resize(480);
      typeText(input, "日本", true);
    });
    await act(async () => {
      input.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "日本" }));
    });

    expect(writes).toEqual([]);
    expect(composer.getState().text).toBe("ab日本cd");
    expect(input.value).toBe("ab日本cd");
    expect([input.selectionStart, input.selectionEnd]).toEqual([4, 4]);
  });
});
