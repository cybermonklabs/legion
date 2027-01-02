import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen } from "@testing-library/react";
import { type ReactNode, useLayoutEffect, useState } from "react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { userOnFakeClock } from "../../__tests__/user";
import { type HeldItem, heldPressWords } from "../inbox/held-press-words";
import { useAskSubmitGuard, useHeldPress, useItemPress, useNotedPresses } from "./second-press";

const SPOT = { clientX: 300, clientY: 200 };

interface Outbox {
  readonly landing: Map<string, () => void>;
  readonly sent: string[];
}

const outbox = (): Outbox => ({ landing: new Map(), sent: [] });

function Card({
  askId,
  documents,
  held = false,
  landing,
  sent,
  version,
}: Outbox & {
  askId: string;
  documents?: string | undefined;
  held?: boolean;
  version?: string | undefined;
}): ReactNode {
  const drawn = documents ?? version;
  const submitGuard = useAskSubmitGuard(askId, held, version, drawn);
  const heldPress = useHeldPress(askId);
  const words = heldPressWords(heldPress, {
    changes: false,
    documents: drawn === undefined ? [] : [{ name: "spec.md", version: Number(drawn.slice(1)) }],
    kind: "question",
  });
  const send = () => {
    sent.push(version === undefined ? askId : `${askId} ${version}`);
    landing.set(askId, submitGuard.release);
  };
  const answer = () => held || submitGuard.guard("answer", send);
  return (
    <>
      <button
        onClick={answer}
        onKeyDown={({ ctrlKey, key }) => {
          if (ctrlKey && key === "Enter") answer();
        }}
        type="button"
      >
        Answer {askId}
      </button>
      <button
        onClick={() => submitGuard.retryLast("answer", { retry: send, variables: askId })}
        type="button"
      >
        Retry {askId}
      </button>
      <button onClick={() => submitGuard.press("answer", send)} type="button">
        Retry kept {askId}
      </button>
      <button onClick={() => submitGuard.guard("approve", send)} type="button">
        Approve {askId}
      </button>
      <button onClick={submitGuard.cancelled} type="button">
        Cancel {askId}
      </button>
      <button onClick={() => submitGuard.guard("ask back", send)} type="button">
        Ask back {askId}
      </button>
      <output aria-label={`Held ${askId}`}>
        {heldPress === undefined ? "" : `${heldPress.action} ${heldPress.because}`}
      </output>
      <output aria-label={`Words ${askId}`}>{words ?? ""}</output>
    </>
  );
}

function renderIn(children: ReactNode): RenderResult {
  const queryClient = new QueryClient();
  return render(children, {
    wrapper: ({ children: drawn }) => (
      <QueryClientProvider client={queryClient}>{drawn}</QueryClientProvider>
    ),
  });
}

const pressKeys = (keys: string) => userOnFakeClock().keyboard(keys);

async function press(name: string, coords = SPOT): Promise<void> {
  const target = screen.getByRole("button", { name });
  await userOnFakeClock().pointer([{ coords, keys: "[MouseLeft]", target }]);
}

async function tap(name: string, coords = SPOT): Promise<void> {
  const target = screen.getByRole("button", { name });
  await userOnFakeClock().pointer([{ coords, keys: "[TouchA]", target }]);
}

async function pressBeside(clientX: number): Promise<void> {
  const coords = { ...SPOT, clientX };
  await userOnFakeClock().pointer([{ coords, keys: "[MouseLeft]", target: document.body }]);
}

const NOTE = "Which section changed?";

function noteField(): HTMLTextAreaElement {
  const shown = screen.queryByRole("textbox", { name: "Note" });
  if (shown instanceof HTMLTextAreaElement) return shown;
  render(<textarea aria-label="Note" />);
  return screen.getByRole("textbox", { name: "Note" }) as HTMLTextAreaElement;
}

async function pasteIntoNote(): Promise<void> {
  const field = noteField();
  act(() => field.focus());
  await userOnFakeClock().paste(NOTE);
}

const eventTrust = Object.getOwnPropertyDescriptor(Event.prototype, "isTrusted");

function trustEvents(trusted: boolean): void {
  Object.defineProperty(Event.prototype, "isTrusted", { configurable: true, get: () => trusted });
}

beforeEach(() => {
  jest.useFakeTimers();
  trustEvents(true);
});

afterEach(() => {
  realClock();
  if (eventTrust === undefined) Reflect.deleteProperty(Event.prototype, "isTrusted");
  else Object.defineProperty(Event.prototype, "isTrusted", eventTrust);
});

function onePlace(free?: "after" | "before", firstVersion?: string, inPlace = false) {
  const { landing, sent } = outbox();
  let show: (askId: string | undefined) => void = () => {};
  let hold: (held: boolean) => void = () => {};
  let name: (version: string | undefined) => void = () => {};
  let edit: (version: string) => void = () => {};
  function Place(): ReactNode {
    const [askId, setAskId] = useState<string | undefined>("first");
    const [held, setHeld] = useState(false);
    const [version, setVersion] = useState(firstVersion);
    const [documents, setDocuments] = useState(firstVersion);
    useLayoutEffect(() => {
      show = setAskId;
      hold = setHeld;
      name = (next) => {
        setVersion(next);
        setDocuments(next);
      };
      edit = setVersion;
    }, []);
    if (askId === undefined) return null;
    const card = (
      <Card
        askId={askId}
        documents={documents}
        held={held}
        key={inPlace ? "card" : askId}
        landing={landing}
        sent={sent}
        version={version}
      />
    );
    if (free === undefined) return card;
    const other = <SecondControl askId={askId} key={`free ${askId}`} />;
    return free === "before" ? [other, card] : [card, other];
  }
  renderIn(<Place />);
  return {
    edit: (version: string) => act(() => edit(version)),
    hold: (held: boolean) => act(() => hold(held)),
    landing,
    name: (version: string | undefined) => act(() => name(version)),
    sent,
    show: (askId: string | undefined) => act(() => show(askId)),
    showNamed: (askId: string, version: string | undefined) =>
      act(() => {
        show(askId);
        name(version);
      }),
  };
}

test("the second press of a double click never sends the question that took the place of the first", async () => {
  const { sent, show } = onePlace();
  await press("Answer first");
  await tick(3_000);
  show("second");
  await tick(300);
  await press("Answer second");
  expect(sent).toEqual(["first"]);

  await tick(650);
  await press("Answer second", { clientX: 303, clientY: 198 });
  expect(sent).toEqual(["first"]);

  await tick(60);
  await press("Answer second");
  expect(sent).toEqual(["first", "second"]);
});

const heldWords = (askId: string) => screen.getByRole("status", { name: `Held ${askId}` });

test("the press that the next question holds back says why until the reader presses elsewhere", async () => {
  const { sent, show } = onePlace();
  await press("Answer first");
  show("second");
  await tick(300);
  await press("Answer second");
  expect(sent).toEqual(["first"]);
  expect(heldWords("second")).toHaveTextContent("answer came");
  expect(heldWords("second")).not.toHaveTextContent("first");

  await tick(5_000);
  expect(heldWords("second")).toHaveTextContent("answer came");
  await pressBeside(20);
  expect(heldWords("second").textContent).toBe("");
});

test("the press that sends after the second takes the held words away", async () => {
  const { sent, show } = onePlace();
  await press("Answer first");
  show("second");
  await tick(300);
  await press("Answer second");
  expect(heldWords("second")).toHaveTextContent("answer came");

  await tick(1_050);
  await press("Answer second");
  expect(sent).toEqual(["first", "second"]);
  expect(heldWords("second").textContent).toBe("");
});

test("a press elsewhere held again inside the second keeps the words without a blink", async () => {
  const { name, sent } = onePlace(undefined, "v4");
  await press("Answer first");
  await tick(2_000);
  name("v5");
  await tick(100);
  await press("Answer first");
  expect(heldWords("first")).toHaveTextContent("answer version");
  const shown: string[] = [];
  const watch = new MutationObserver(() => shown.push(heldWords("first").textContent ?? ""));
  watch.observe(heldWords("first"), { characterData: true, childList: true, subtree: true });
  const answer = screen.getByRole("button", { name: "Answer first" });
  await userOnFakeClock().pointer([
    { coords: { ...SPOT, clientX: SPOT.clientX + 400 }, keys: "[MouseLeft]", target: answer },
  ]);
  watch.disconnect();
  expect(sent).toEqual(["first v4"]);
  expect(shown).toEqual([]);
  expect(heldWords("first")).toHaveTextContent("answer version");
});

type Drawn = Pick<HeldItem, "documents" | "kind"> & { readonly edited: string };

function drawnAsk(first: Drawn) {
  const sent: string[] = [];
  let draw: (next: Drawn) => void = () => {};
  function Asked(): ReactNode {
    const [{ documents, edited, kind }, setDrawn] = useState(first);
    useLayoutEffect(() => {
      draw = setDrawn;
    }, []);
    const guard = useAskSubmitGuard(
      "asked",
      false,
      edited,
      documents.map(({ name, version }) => `${name} ${version}`).join("\n")
    );
    const words = heldPressWords(useHeldPress("asked"), { changes: false, documents, kind });
    const action = kind === "request" ? "approve" : "answer";
    return (
      <>
        <button onClick={() => guard.guard(action, () => sent.push(edited))} type="button">
          Send asked
        </button>
        <output aria-label="Held words">{words ?? ""}</output>
      </>
    );
  }
  renderIn(<Asked />);
  return { draw: (next: Drawn) => act(() => draw(next)), sent };
}

const spec = (version: number) => ({ name: "spec.md", version });
const plan = (version: number) => ({ name: "plan.md", version });

test.each([
  [
    "an edited question",
    { documents: [], edited: "e1", kind: "question" },
    { documents: [], edited: "e2", kind: "question" },
    "Not sent: the question was edited just as you pressed. Press again to send.",
  ],
  [
    "a rewritten question",
    { documents: [], edited: "e1", kind: "question" },
    { documents: [], edited: "rewritten", kind: "question" },
    "Not sent: the question was edited just as you pressed. Press again to send.",
  ],
  [
    "a request whose text alone was edited",
    { documents: [spec(1)], edited: "e1", kind: "request" },
    { documents: [spec(1)], edited: "e2", kind: "request" },
    "Not approved: the request was edited just as you pressed. Press again to approve.",
  ],
  [
    "a request whose one document has a new version",
    { documents: [spec(1)], edited: "e1", kind: "request" },
    { documents: [spec(2)], edited: "e2", kind: "request" },
    "Not approved: spec.md is now version 2. Press again to approve it.",
  ],
  [
    "a request with one new version among several documents",
    { documents: [spec(1), plan(3)], edited: "e1", kind: "request" },
    { documents: [spec(1), plan(4)], edited: "e2", kind: "request" },
    "Not approved: a document has a new version. Press again to approve.",
  ],
  [
    "a request whose text was edited and whose document has a new version",
    { documents: [spec(1)], edited: "e1", kind: "request" },
    { documents: [spec(2)], edited: "e2 with new words", kind: "request" },
    "Not approved: spec.md is now version 2. Press again to approve it.",
  ],
] as const)("a press held as %s is drawn says what changed", async (_, first, next, words) => {
  const { draw, sent } = drawnAsk(first);
  draw(next);
  await tick(300);
  await press("Send asked");
  expect(sent).toEqual([]);
  expect(screen.getByRole("status", { name: "Held words" })).toHaveTextContent(words);
});

test("a key or another item in the card takes the held words away", async () => {
  const { show } = onePlace();
  await press("Answer first");
  show("second");
  await tick(300);
  await press("Answer second");
  expect(heldWords("second")).toHaveTextContent("answer came");
  await userOnFakeClock().keyboard("a");
  expect(heldWords("second").textContent).toBe("");

  await tick(2_000);
  await press("Answer second");
  show("third");
  await tick(300);
  await press("Answer third");
  expect(heldWords("third")).toHaveTextContent("answer came");
  show("second");
  expect(screen.queryByRole("status", { name: "Held third" })).toBeNull();
  show("third");
  expect(heldWords("third").textContent).toBe("");
});

test("a tap beside a held tap takes the line away, and the held tap repeated keeps it in the page", async () => {
  const { show } = onePlace();
  await tap("Answer first");
  show("second");
  await tick(300);
  await tap("Answer second");
  expect(heldWords("second")).toHaveTextContent("answer came");
  const shown: string[] = [];
  const watch = new MutationObserver(() => shown.push(heldWords("second").textContent ?? ""));
  watch.observe(heldWords("second"), { characterData: true, childList: true, subtree: true });
  await tick(100);
  await tap("Answer second");
  watch.disconnect();
  expect(shown).toEqual([]);
  expect(heldWords("second")).toHaveTextContent("answer came");

  await tapNear();
  expect(heldWords("second").textContent).toBe("");
});

const LINES = {
  "no line": "",
  "the line that it appeared": "Not sent: this appeared just as you pressed. Press again.",
  "the line that it was edited":
    "Not sent: the question was edited just as you pressed. Press again to send.",
  "the line that names version 5": "Not sent: spec.md is now version 5. Press again to send.",
} as const;

interface HeldAt {
  readonly item: string;
  readonly sent: readonly string[];
}

const repeatEnter = () =>
  window.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", repeat: true }));

function twoQuestions() {
  const box = outbox();
  let leave = () => {};
  function Decline(): ReactNode {
    const guard = useAskSubmitGuard("first");
    const decline = () => {
      box.sent.push("declined");
      leave();
    };
    return (
      <button onClick={() => guard.guard("decline", decline)} type="button">
        Decline first
      </button>
    );
  }
  function List(): ReactNode {
    const [gone, setGone] = useState(false);
    useLayoutEffect(() => {
      leave = () => setGone(true);
    }, []);
    return (
      <>
        {gone ? null : (
          <>
            <Card askId="first" {...box} />
            <Decline />
          </>
        )}
        <Card askId="second" {...box} />
      </>
    );
  }
  renderIn(<List />);
  return { ...box, leave: () => act(() => leave()) };
}

const sentAndLeft = (control: string) => async (): Promise<HeldAt> => {
  const { landing, leave, sent } = twoQuestions();
  await tick(3_000);
  await enterOn(`${control} first`);
  act(() => landing.get("first")?.());
  leave();
  await tick(300);
  await enterOn("Answer second");
  return { item: "second", sent };
};

const standAtTheSpot = (name: string) => {
  const control = screen.getByRole("button", { name });
  control.getBoundingClientRect = () => new DOMRect(SPOT.clientX - 60, SPOT.clientY - 20, 120, 40);
};

test.each([
  [
    "the question was just drawn under it",
    "the line that it appeared",
    ["first"],
    async (): Promise<HeldAt> => {
      const { sent, show } = onePlace();
      await press("Answer first");
      show(undefined);
      await tick(1_500);
      show("second");
      await tick(300);
      await press("Answer second");
      return { item: "second", sent };
    },
  ],
  [
    "the question's hold just ended",
    "the line that it appeared",
    ["first"],
    async (): Promise<HeldAt> => {
      const { hold, sent, show } = onePlace();
      await press("Answer first");
      await pressBeside(320);
      hold(true);
      await tick(300);
      show("second");
      await tick(3_400);
      hold(false);
      await press("Answer second", { ...SPOT, clientX: 288 });
      return { item: "second", sent };
    },
  ],
  [
    "the question was just opened again after a click beside the one that sent it",
    "the line that it appeared",
    ["first v4"],
    async (): Promise<HeldAt> => {
      const { sent, show } = onePlace(undefined, "v4");
      await press("Answer first");
      show(undefined);
      await tick(1_500);
      await pressBeside(SPOT.clientX + 10);
      show("first");
      await tick(300);
      await press("Answer first");
      return { item: "first", sent };
    },
  ],
  [
    "the question that was sent just left and the one below it moved up under the press",
    "the line that it appeared",
    ["first"],
    async (): Promise<HeldAt> => {
      const { landing, leave, sent } = twoQuestions();
      await tick(3_000);
      await press("Answer first");
      act(() => landing.get("first")?.());
      await tick(1_500);
      leave();
      await tick(100);
      await press("Answer second");
      return { item: "second", sent };
    },
  ],
  [
    "Enter was held down from a send as the next question was drawn",
    "the line that it appeared",
    ["first"],
    async (): Promise<HeldAt> => {
      const { sent, show } = onePlace();
      standAtTheSpot("Answer first");
      await enterOn("Answer first");
      show("second");
      standAtTheSpot("Answer second");
      act(() => screen.getByRole("button", { name: "Answer second" }).focus());
      await tick(900);
      repeatEnter();
      await tick(900);
      await enterOn("Answer second");
      return { item: "second", sent };
    },
  ],
  [
    "Enter was held down as the same question was opened again",
    "the line that it appeared",
    ["first"],
    async (): Promise<HeldAt> => {
      const { sent, show } = onePlace();
      await enterOn("Answer first");
      show(undefined);
      await pressKeys("{Enter}");
      show("first");
      act(() => screen.getByRole("button", { name: "Answer first" }).focus());
      await tick(900);
      repeatEnter();
      await tick(900);
      await enterOn("Answer first");
      return { item: "first", sent };
    },
  ],
  [
    "a new version was just drawn",
    "the line that names version 5",
    ["first v4"],
    async (): Promise<HeldAt> => {
      const { landing, name, sent } = onePlace(undefined, "v4");
      await press("Answer first");
      act(() => landing.get("first")?.());
      await tick(2_000);
      name("v5");
      await tick(300);
      await press("Answer first");
      return { item: "first", sent };
    },
  ],
  [
    "the question was just edited",
    "the line that it was edited",
    ["first v4"],
    async (): Promise<HeldAt> => {
      const { edit, landing, sent } = onePlace(undefined, "v4");
      await press("Answer first");
      act(() => landing.get("first")?.());
      await tick(2_000);
      edit("e2");
      await tick(300);
      await press("Answer first");
      return { item: "first", sent };
    },
  ],
  [
    "it was down as a new version was drawn",
    "the line that names version 5",
    [],
    async (): Promise<HeldAt> => {
      const { name, sent } = onePlace(undefined, "v4");
      const answer = screen.getByRole("button", { name: "Answer first" });
      const user = userOnFakeClock();
      await user.pointer([{ coords: SPOT, keys: "[MouseLeft>]", target: answer }]);
      await tick(200);
      name("v5");
      await tick(1_500);
      await user.pointer([{ coords: SPOT, keys: "[/MouseLeft]", target: answer }]);
      return { item: "first", sent };
    },
  ],
  [
    "a send that Dispatch refused for a version drawn earlier just landed",
    "the line that names version 5",
    ["first v4"],
    async (): Promise<HeldAt> => {
      const { landing, name, sent } = onePlace(undefined, "v4");
      await press("Answer first");
      await tick(100);
      name("v5");
      await tick(1_500);
      act(() => landing.get("first")?.());
      await tick(300);
      await press("Answer first");
      return { item: "first", sent };
    },
  ],
  [
    "a send that Dispatch refused for an edit made earlier just landed",
    "the line that it was edited",
    ["first v4"],
    async (): Promise<HeldAt> => {
      const { edit, landing, sent } = onePlace(undefined, "v4");
      await press("Answer first");
      await tick(100);
      edit("e2");
      await tick(1_500);
      act(() => landing.get("first")?.());
      await tick(300);
      await press("Answer first");
      return { item: "first", sent };
    },
  ],
  [
    "Enter was held down as the same question left and came back with no press between",
    "the line that it appeared",
    ["first"],
    async (): Promise<HeldAt> => {
      const { sent, show } = onePlace();
      await enterOn("Answer first");
      show(undefined);
      show("first");
      act(() => screen.getByRole("button", { name: "Ask back first" }).focus());
      await tick(900);
      repeatEnter();
      await tick(900);
      await enterOn("Ask back first");
      return { item: "first", sent };
    },
  ],
  [
    "another control of the same question was just taken away",
    "the line that it appeared",
    ["first"],
    async (): Promise<HeldAt> => {
      const box = outbox();
      let close = () => {};
      function Question(): ReactNode {
        const [more, setMore] = useState(true);
        useLayoutEffect(() => {
          close = () => setMore(false);
        }, []);
        return (
          <>
            <Card askId="first" {...box} />
            {more ? <SecondControl askId="first" /> : null}
          </>
        );
      }
      renderIn(<Question />);
      await press("Ask back first");
      act(() => box.landing.get("first")?.());
      await tick(2_000);
      act(() => close());
      await tick(300);
      await press("Answer first");
      return { item: "first", sent: box.sent };
    },
  ],
  [
    "the reader's own Ask back on the same question was just sent and landed",
    "no line",
    ["first"],
    async (): Promise<HeldAt> => {
      const { landing, sent } = onePlace();
      await press("Ask back first");
      act(() => landing.get("first")?.());
      await tick(300);
      await press("Answer first");
      return { item: "first", sent };
    },
  ],
  [
    "the reader's own Cancel on the same question was just pressed",
    "no line",
    [],
    async (): Promise<HeldAt> => {
      const { sent } = onePlace();
      await press("Cancel first");
      await tick(300);
      await press("Answer first");
      return { item: "first", sent };
    },
  ],
  [
    "the reader held Enter down on Cancel of the same question",
    "no line",
    [],
    async (): Promise<HeldAt> => {
      const { sent } = onePlace();
      await enterOn("Cancel first");
      await tick(900);
      repeatEnter();
      await tick(900);
      await enterOn("Answer first");
      return { item: "first", sent };
    },
  ],
  [
    "the reader's own send landed 300 ms before, on a question drawn again 1,500 ms before",
    "no line",
    ["first v4"],
    async (): Promise<HeldAt> => {
      const { landing, sent, show } = onePlace(undefined, "v4");
      await press("Answer first");
      show(undefined);
      await tick(1_500);
      await pressBeside(SPOT.clientX + 10);
      show("first");
      const answer = screen.getByRole("button", { name: "Answer first" });
      await tick(1_200);
      act(() => landing.get("first")?.());
      await tick(300);
      expect(screen.getByRole("button", { name: "Answer first" })).toBe(answer);
      await press("Answer first");
      return { item: "first", sent };
    },
  ],
  [
    "Ask back was pressed just after the reader's own send, refused for a version drawn earlier, landed",
    "no line",
    ["first v4"],
    async (): Promise<HeldAt> => {
      const { landing, name, sent } = onePlace(undefined, "v4");
      await press("Answer first");
      await tick(100);
      name("v5");
      await tick(1_500);
      act(() => landing.get("first")?.());
      await tick(300);
      await press("Ask back first");
      return { item: "first", sent };
    },
  ],
  [
    "the reader's own kept Retry on the same question was just sent and landed",
    "no line",
    ["first"],
    async (): Promise<HeldAt> => {
      const { landing, sent } = onePlace();
      await press("Retry kept first");
      act(() => landing.get("first")?.());
      await tick(300);
      await press("Ask back first");
      return { item: "first", sent };
    },
  ],
  [
    "the reader's own Discard took its pending change away, and Enter went back to a question in view",
    "no line",
    ["-write"],
    async (): Promise<HeldAt> => {
      const box = outbox();
      function Discard({ discarded }: { discarded: () => void }): ReactNode {
        const { cancel } = useItemPress("write");
        const discard = () => {
          box.sent.push("-write");
          discarded();
        };
        return (
          <button onClick={() => cancel(discard)} type="button">
            Discard write
          </button>
        );
      }
      function Pending(): ReactNode {
        const [gone, setGone] = useState(false);
        return gone ? null : <Discard discarded={() => setGone(true)} />;
      }
      renderIn(
        <>
          <Card askId="first" {...box} />
          <Pending />
        </>
      );
      await tick(3_000);
      await enterOn("Discard write");
      expect(screen.queryByRole("button", { name: "Discard write" })).toBeNull();
      await tick(300);
      await enterOn("Answer first");
      return { item: "first", sent: box.sent };
    },
  ],
  [
    "the reader's own Answer came back and its question left, and Enter went to a question in view",
    "no line",
    ["first"],
    sentAndLeft("Answer"),
  ],
  [
    "the reader's own Approve came back and its request left, and Enter went to a request in view",
    "no line",
    ["first"],
    sentAndLeft("Approve"),
  ],
  [
    "the reader's own Decline took its question away, and Enter went to a question in view",
    "no line",
    ["declined"],
    async (): Promise<HeldAt> => {
      const { sent } = twoQuestions();
      await tick(3_000);
      await enterOn("Decline first");
      expect(screen.queryByRole("button", { name: "Answer first" })).toBeNull();
      await tick(300);
      await enterOn("Answer second");
      return { item: "second", sent };
    },
  ],
  [
    "the reader's own send came back and its question left, and the one below moved up under the press",
    "the line that it appeared",
    ["first"],
    async (): Promise<HeldAt> => {
      const { landing, leave, sent } = twoQuestions();
      await tick(3_000);
      await press("Answer first");
      act(() => landing.get("first")?.());
      leave();
      standAtTheSpot("Answer second");
      await tick(300);
      await press("Answer second");
      return { item: "second", sent };
    },
  ],
  [
    "the reader's own Answer on another question that stays in view was just sent",
    "no line",
    ["first"],
    async (): Promise<HeldAt> => {
      const box = outbox();
      renderIn(
        <>
          <Card askId="first" {...box} />
          <Card askId="second" {...box} />
        </>
      );
      await tick(3_000);
      await tap("Answer first");
      await tick(300);
      await tap("Answer second", { ...SPOT, clientX: SPOT.clientX + 80 });
      return { item: "second", sent: box.sent };
    },
  ],
  [
    "the reader's own Decline, from a control of the same question that names no version, was just sent",
    "no line",
    ["declined"],
    async (): Promise<HeldAt> => {
      const box = outbox();
      function Decline(): ReactNode {
        const guard = useAskSubmitGuard("first");
        return (
          <button
            onClick={() => guard.guard("decline", () => box.sent.push("declined"))}
            type="button"
          >
            Decline first
          </button>
        );
      }
      renderIn(
        <>
          <Card askId="first" {...box} version="v4" />
          <Decline />
        </>
      );
      await tick(5_000);
      await press("Decline first");
      await tick(300);
      await press("Answer first");
      return { item: "first", sent: box.sent };
    },
  ],
  [
    "the reader's own send landed after a line showed for an earlier Enter, and Enter was pressed again",
    "no line",
    ["first"],
    async (): Promise<HeldAt> => {
      const { landing, sent, show } = onePlace();
      await enterOn("Answer first");
      show(undefined);
      await pressKeys("{Enter}");
      show("first");
      await enterOn("Answer first");
      expect(screen.getByRole("status", { name: "Words first" }).textContent).toBe(
        LINES["the line that it appeared"]
      );
      await tick(1_100);
      act(() => landing.get("first")?.());
      await tick(300);
      await enterOn("Answer first");
      return { item: "first", sent };
    },
  ],
] as const)(
  "a press held because %s sends nothing and shows %s",
  async (_, line, before, pressed) => {
    const { item, sent } = await pressed();
    expect(sent).toEqual([...before]);
    expect(screen.getByRole("status", { name: `Words ${item}` }).textContent).toBe(LINES[line]);
  }
);

test.each([
  ["appeared", "mouse", press],
  ["appeared", "Enter key", enterOn],
  ["version", "mouse", press],
  ["version", "Enter key", enterOn],
] as const)(
  "presses held at 300, 600 and 900 ms after the %s draw keep one line and do not start the second anew (%s)",
  async (reason, _, pressWith) => {
    const { landing, name, sent, show } = onePlace(undefined, "v4");
    await pressWith("Answer first");
    act(() => landing.get("first")?.());
    const item = reason === "appeared" ? "second" : "first";
    if (reason === "appeared") {
      show("second");
    } else {
      await tick(2_000);
      name("v5");
    }
    const shown: string[] = [];
    const watch = new MutationObserver(() => shown.push(heldWords(item).textContent ?? ""));
    watch.observe(heldWords(item), { characterData: true, childList: true, subtree: true });
    for (const _at of [300, 600, 900]) {
      await tick(300);
      await pressWith(`Answer ${item}`);
    }
    watch.disconnect();
    const words = reason === "appeared" ? "answer came" : "answer version";
    expect(shown).toEqual([words]);
    expect(sent).toEqual(["first v4"]);

    await tick(150);
    await pressWith(`Answer ${item}`);
    expect(sent).toEqual(["first v4", reason === "appeared" ? "second v4" : "first v5"]);
  }
);

test("a question held when it comes takes no press like the one that sent until a second after its hold ends", async () => {
  const { hold, sent, show } = onePlace();
  await press("Answer first");
  await pressBeside(320);
  hold(true);
  await tick(300);
  show("second");
  await tick(3_400);
  hold(false);
  await press("Answer second", { ...SPOT, clientX: 288 });
  expect(sent).toEqual(["first"]);

  await tick(1_050);
  await press("Answer second", { ...SPOT, clientX: 288 });
  expect(sent).toEqual(["first", "second"]);
});

test.each([
  ["nothing", undefined, ["first"]],
  ["Tab", () => pressKeys("{Tab}"), ["first", "second"]],
  ["another key", () => pressKeys("{ArrowDown}"), ["first", "second"]],
  ["a click elsewhere", () => pressBeside(20), ["first", "second"]],
  ["a paste into a text box", pasteIntoNote, ["first", "second"]],
] as const)(
  "with %s between Enter on a held question and Enter as its hold ends, the second Enter sends as before",
  async (_, between, expected) => {
    const { hold, sent, show } = onePlace();
    screen.getByRole("button", { name: "Answer first" }).focus();
    await pressKeys("{Enter}");
    hold(true);
    show("second");
    const next = screen.getByRole("button", { name: "Answer second" });
    next.focus();
    await tick(1_500);
    await pressKeys("{Enter}");
    expect(sent).toEqual(["first"]);

    await tick(1_500);
    hold(false);
    await between?.();
    next.focus();
    await pressKeys("{Enter}");
    expect(sent).toEqual([...expected]);
  }
);

test.each([
  ["the reader made", true, ["first", "second"]],
  ["a script made", false, ["first"]],
] as const)(
  "a paste %s into the next question's field between two like taps on a phone decides whether the second tap sends",
  async (_, trusted, expected) => {
    const { sent, show } = onePlace();
    const field = noteField();
    await tap("Answer first");
    show("second");
    await tick(300);
    await userOnFakeClock().pointer([
      { coords: { ...SPOT, clientX: SPOT.clientX + 60 }, keys: "[TouchA]", target: field },
    ]);
    expect(field).toHaveFocus();
    trustEvents(trusted);
    await userOnFakeClock().paste(NOTE);
    trustEvents(true);
    expect(field).toHaveValue(NOTE);
    await tick(200);
    await tap("Answer second");
    expect(sent).toEqual([...expected]);
  }
);

test("a radio's own input between two like clicks does not free the second click", async () => {
  const { sent, show } = onePlace();
  render(
    <label>
      Urgent
      <input name="tone" type="radio" />
    </label>
  );
  await press("Answer first");
  show("second");
  await tick(300);
  const radio = screen.getByRole("radio", { name: "Urgent" });
  await userOnFakeClock().pointer([
    { coords: { ...SPOT, clientX: SPOT.clientX + 10 }, keys: "[MouseLeft]", target: radio },
  ]);
  expect(radio).toBeChecked();
  await tick(200);
  await press("Answer second");
  expect(sent).toEqual(["first"]);

  await tick(1_050);
  await press("Answer second");
  expect(sent).toEqual(["first", "second"]);
});

test("Enter held in a text box between two like Enters does not free the second Enter", async () => {
  const { sent, show } = onePlace();
  const field = noteField();
  screen.getByRole("button", { name: "Answer first" }).focus();
  await pressKeys("{Enter}");
  show("second");
  act(() => field.focus());
  await pressKeys("{Enter>4/}");
  expect(field.value).toBe("\n\n\n\n");
  const next = screen.getByRole("button", { name: "Answer second" });
  act(() => next.focus());
  await pressKeys("{Enter}");
  expect(sent).toEqual(["first"]);

  await tick(1_050);
  await pressKeys("{Enter}");
  expect(sent).toEqual(["first", "second"]);
});

test("a press on a held question after a paste still waits a second after the hold ends", async () => {
  const { hold, sent, show } = onePlace();
  await press("Answer first");
  hold(true);
  show("second");
  await tick(1_500);
  await press("Answer second");
  await pasteIntoNote();
  await press("Answer second");
  await tick(1_500);
  hold(false);
  await press("Answer second");
  expect(sent).toEqual(["first"]);

  await tick(1_050);
  await press("Answer second");
  expect(sent).toEqual(["first", "second"]);
});

async function enterOn(name: string): Promise<void> {
  act(() => screen.getByRole("button", { name }).focus());
  await pressKeys("{Enter}");
}

async function enterInNote(): Promise<void> {
  const field = noteField();
  act(() => field.focus());
  await pressKeys("{Enter}");
}

const tapNear = () =>
  userOnFakeClock().pointer([
    { coords: { ...SPOT, clientX: SPOT.clientX + 60 }, keys: "[TouchA]", target: document.body },
  ]);

const LIKE_PRESSES = [
  ["click", () => pressBeside(SPOT.clientX + 10), (name: string) => press(name)],
  ["tap", tapNear, (name: string) => tap(name)],
  ["Enter", enterInNote, enterOn],
] as const;

test.each(LIKE_PRESSES)(
  "a %s like the one Dispatch refused because the question changed waits a second from the new version, then sends it once",
  async (_, _near, again) => {
    const { landing, name, sent } = onePlace(undefined, "v4");
    await again("Answer first");
    act(() => landing.get("first")?.());
    await tick(100);
    name("v5");
    await tick(57);
    await again("Answer first");
    expect(sent).toEqual(["first v4"]);

    await tick(1_000);
    await again("Answer first");
    await again("Answer first");
    expect(sent).toEqual(["first v4", "first v5"]);
  }
);

test("the reader's own repeat waits a second from its refusal when the version changed more than a second before", async () => {
  const { landing, name, sent } = onePlace(undefined, "v4");
  await press("Answer first");
  await tick(100);
  name("v5");
  await tick(1_500);
  act(() => landing.get("first")?.());
  await tick(300);
  await press("Answer first");
  expect(sent).toEqual(["first v4"]);

  await tick(1_000);
  await press("Answer first");
  expect(sent).toEqual(["first v4", "first v5"]);
});

test.each(LIKE_PRESSES)(
  "a %s like an earlier press waits a second from a new version that a read alone drew, then sends it once",
  async (_, near, again) => {
    const { name, sent } = onePlace(undefined, "v4");
    await near();
    await tick(2_000);
    name("v5");
    await tick(300);
    await again("Answer first");
    expect(sent).toEqual([]);

    await tick(1_000);
    await again("Answer first");
    await again("Answer first");
    expect(sent).toEqual(["first v5"]);
  }
);

for (const [comesUp, upAfter] of [
  ["on the newer one", 100],
  ["more than a second after the newer one is drawn", 1_500],
] as const) {
  test.each([
    ["mouse button", "[MouseLeft>]", "[/MouseLeft]", "[MouseLeft]"],
    ["finger", "[TouchA>]", "[/TouchA]", "[TouchA]"],
    ["Space key", "[Space>]", "[/Space]", "[Space]"],
  ] as const)(
    `a press whose %s went down on the older version and comes up ${comesUp} sends nothing, and the same press a second later sends it once`,
    async (_, down, up, whole) => {
      const { name, sent } = onePlace(undefined, "v4");
      const answer = screen.getByRole("button", { name: "Answer first" });
      const user = userOnFakeClock();
      const pressWith = async (keys: string) => {
        if (keys.includes("Space")) await user.keyboard(keys);
        else await user.pointer([{ coords: SPOT, keys, target: answer }]);
      };
      act(() => answer.focus());
      await pressWith(down);
      await tick(200);
      name("v5");
      await tick(upAfter);
      await pressWith(up);
      expect(sent).toEqual([]);

      await tick(1_000);
      await pressWith(whole);
      expect(sent).toEqual(["first v5"]);
    }
  );
}

test("Enter held down on a held control from the older version sends nothing when it repeats more than a second after the newer one is drawn", async () => {
  const { hold, name, sent } = onePlace(undefined, "v4");
  hold(true);
  const answer = screen.getByRole("button", { name: "Answer first" });
  act(() => answer.focus());
  setTimeout(() => {
    name("v5");
    hold(false);
  }, 1_700);
  await userOnFakeClock({ delay: 1_500 }).keyboard("{Enter>2/}");
  expect(sent).toEqual([]);

  await tick(1_000);
  await enterOn("Answer first");
  expect(sent).toEqual(["first v5"]);
});

test("a like press waits a second from a version drawn after a hold when the item took the place of another in the same card", async () => {
  const { name, sent, showNamed } = onePlace(undefined, "v4", true);
  await pressBeside(SPOT.clientX + 10);
  await tick(2_000);
  showNamed("second", undefined);
  await tick(2_000);
  name("v4");
  await tick(300);
  await press("Answer second");
  expect(sent).toEqual([]);

  await tick(1_000);
  await press("Answer second");
  expect(sent).toEqual(["second v4"]);
});

test.each(LIKE_PRESSES)(
  "a %s like an earlier press waits a second from a new version that comes after a hold, however long the hold",
  async (_, near, again) => {
    const { name, sent } = onePlace(undefined, "v4");
    await near();
    await tick(2_000);
    name(undefined);
    await tick(2_000);
    name("v5");
    await tick(300);
    await again("Answer first");
    expect(sent).toEqual([]);

    await tick(1_000);
    await again("Answer first");
    expect(sent).toEqual(["first v5"]);
  }
);

test.each(LIKE_PRESSES)(
  "a %s like an earlier press sends at once when the controls name the same version again after a hold for another one, as after the reader's pick of an older version",
  async (_, near, again) => {
    const { name, sent } = onePlace(undefined, "v4");
    await near();
    await tick(2_000);
    name(undefined);
    await tick(300);
    name("v4");
    await tick(100);
    await again("Answer first");
    expect(sent).toEqual(["first v4"]);
  }
);

const FAR = { ...SPOT, clientX: SPOT.clientX + 60 };

async function keysInNote(keys: string): Promise<void> {
  const field = noteField();
  act(() => field.focus());
  await pressKeys(keys);
}

const ANY_PRESSES = [
  [
    "a click more than 24 px from the earlier press",
    async () => {},
    () => press("Answer first", FAR),
  ],
  [
    "a tap more than 100 px from the earlier press",
    async () => {},
    () => tap("Answer first", { ...SPOT, clientX: SPOT.clientX + 150 }),
  ],
  ["Enter", async () => {}, () => enterOn("Answer first")],
  [
    "Ctrl+Enter",
    async () => {},
    async () => {
      act(() => screen.getByRole("button", { name: "Answer first" }).focus());
      await pressKeys("{Control>}{Enter}{/Control}");
    },
  ],
  [
    "a click more than 24 px away after a press elsewhere",
    () => pressBeside(SPOT.clientX + 400),
    () => press("Answer first", FAR),
  ],
  [
    "a click more than 24 px away after another key",
    () => keysInNote("{ArrowLeft}"),
    () => press("Answer first", FAR),
  ],
  [
    "a click more than 24 px away after typing",
    () => keysInNote("x"),
    () => press("Answer first", FAR),
  ],
  ["a click more than 24 px away after a paste", pasteIntoNote, () => press("Answer first", FAR)],
] as const;

test.each(ANY_PRESSES)(
  "%s, 300 ms after a new version is drawn, sends nothing, and at 1.1 s sends once",
  async (_, between, again) => {
    const { name, sent } = onePlace(undefined, "v4");
    await pressBeside(SPOT.clientX + 10);
    await tick(2_000);
    name("v5");
    await tick(100);
    await between();
    await tick(200);
    await again();
    expect(sent).toEqual([]);

    await tick(800);
    await again();
    expect(sent).toEqual(["first v5"]);
  }
);

test("Ask back pressed more than 24 px away just after a new version is drawn sends at once, since it names no version", async () => {
  const { name, sent } = onePlace(undefined, "v4");
  await pressBeside(SPOT.clientX + 10);
  await tick(2_000);
  name("v5");
  await tick(300);
  await press("Ask back first", FAR);
  expect(sent).toEqual(["first v5"]);
});

test("Ask back pressed again at once after Dispatch refused it sends again though the version changed, since it names none", async () => {
  const { landing, name, sent } = onePlace(undefined, "v4");
  await press("Ask back first");
  act(() => landing.get("first")?.());
  name("v5");
  await press("Ask back first");
  expect(sent).toEqual(["first v4", "first v5"]);
});

test("a Retry of the question just sent works at once at the same spot when its hold ends after the send", async () => {
  const { hold, landing, sent } = onePlace();
  await press("Answer first");
  act(() => landing.get("first")?.());
  hold(true);
  await tick(300);
  hold(false);
  await press("Retry first");
  expect(sent).toEqual(["first", "first"]);
});

test("a Retry after a press at its spot while the question was held waits a second after its hold ends", async () => {
  const { hold, landing, sent } = onePlace();
  await press("Answer first");
  act(() => landing.get("first")?.());
  await tick(1_050);
  await press("Retry first");
  act(() => landing.get("first")?.());
  expect(sent).toEqual(["first", "first"]);

  hold(true);
  await tick(300);
  await press("Answer first");
  await tick(2_000);
  hold(false);
  await press("Retry first");
  expect(sent).toEqual(["first", "first"]);

  await tick(1_050);
  await press("Retry first");
  expect(sent).toEqual(["first", "first", "first"]);
});

test.each([
  ["after a press at its spot", "", true, undefined, ["first"]],
  [
    "after a press at its spot",
    " beside a free control of it drawn later",
    true,
    "after",
    ["first"],
  ],
  [
    "after a press at its spot",
    " beside a free control of it drawn earlier",
    true,
    "before",
    ["first"],
  ],
  ["with no press", "", false, undefined, ["first", "first"]],
  ["with no press", " beside a free control of it drawn later", false, "after", ["first", "first"]],
] as const)(
  "a Retry %s while the question was held%s, then left held and came back free, waits its second only after the press",
  async (_, _beside, pressed, free, atOnce) => {
    const { hold, landing, sent, show } = onePlace(free);
    await press("Answer first");
    act(() => landing.get("first")?.());
    hold(true);
    await tick(300);
    if (pressed) await press("Answer first");
    await tick(300);
    show(undefined);
    hold(false);
    await tick(10);
    show("first");
    await tick(300);
    await press("Retry first");
    expect(sent).toEqual([...atOnce]);
    act(() => landing.get("first")?.());

    await tick(1_050);
    await press("Retry first");
    expect(sent).toEqual([...atOnce, "first"]);
  }
);

test("a Retry works at once after its question left held with no press, came back free, and left again after a click at its spot", async () => {
  const { hold, landing, sent, show } = onePlace();
  await press("Answer first");
  act(() => landing.get("first")?.());
  hold(true);
  await tick(300);
  show(undefined);
  hold(false);
  await tick(10);
  show("first");
  await tick(300);
  await pressBeside(SPOT.clientX);
  show(undefined);
  await tick(10);
  show("first");
  await tick(300);
  await press("Retry first");
  expect(sent).toEqual(["first", "first"]);
});

test("a Retry after a press beside it before its question was held works at once as the hold ends", async () => {
  const { hold, landing, sent } = onePlace();
  await press("Answer first");
  act(() => landing.get("first")?.());
  await pressBeside(SPOT.clientX + 20);
  hold(true);
  await tick(300);
  hold(false);
  await press("Retry first");
  expect(sent).toEqual(["first", "first"]);
});

test("a Retry of the question just sent works at once, and no second press reaches one of the next", async () => {
  const { landing, sent, show } = onePlace();
  await press("Answer first");
  act(() => landing.get("first")?.());
  await press("Retry first");
  expect(sent).toEqual(["first", "first"]);

  show("second");
  await press("Retry second");
  await press("Retry kept second");
  expect(sent).toEqual(["first", "first"]);
});

test("a kept answer sent again by its Retry counts as the first press", async () => {
  const { sent, show } = onePlace();
  await press("Retry kept first");
  show("second");
  await press("Answer second");
  expect(sent).toEqual(["first"]);
});

test.each([
  ["click", press, 20],
  ["tap", tap, 90],
] as const)(
  "the second %s on a row never sends the question that the first one opens",
  async (_, pressOn, apart) => {
    const box = outbox();
    function List(): ReactNode {
      useNotedPresses();
      const [open, setOpen] = useState(false);
      return open ? (
        <Card askId="first" {...box} />
      ) : (
        <button onClick={() => setOpen(true)} type="button">
          Open first
        </button>
      );
    }
    renderIn(<List />);
    const beside = { ...SPOT, clientX: SPOT.clientX + apart };
    await pressOn("Open first");
    await tick(300);
    await pressOn("Answer first", beside);
    expect(box.sent).toEqual([]);

    await tick(750);
    await pressOn("Answer first", beside);
    expect(box.sent).toEqual(["first"]);
  }
);

test("a question that a press just opened is sent at once from another spot", async () => {
  const { sent, show } = onePlace();
  await tap("Cancel first", { clientX: 300, clientY: 600 });
  show("second");
  await tap("Answer second");
  expect(sent).toEqual(["second"]);
});

test.each([
  ["click", press, [300, 277, 302]],
  ["tap", tap, [300, 210, 312]],
] as const)(
  "a refused %s beside the one that sent does not let the next through",
  async (_, pressOn, [sending, beside, back]) => {
    const { sent, show } = onePlace();
    await pressOn("Answer first", { ...SPOT, clientX: sending });
    show("second");
    await tick(150);
    await pressOn("Answer second", { ...SPOT, clientX: beside });
    await tick(150);
    await pressOn("Answer second", { ...SPOT, clientX: back });
    expect(sent).toEqual(["first"]);
  }
);

test("a refused click beside the one that opened a question does not let the next through", async () => {
  const { sent, show } = onePlace();
  show(undefined);
  await pressBeside(300);
  show("second");
  await press("Answer second", { ...SPOT, clientX: 277 });
  await press("Answer second", { ...SPOT, clientX: 302 });
  expect(sent).toEqual([]);
});

test.each([
  ["an old Cancel", "Cancel first", 1_100, [277, 300, 277, 302], []],
  ["a send just before", "Answer first", 600, [276, 281, 271, 305], ["first"]],
] as const)(
  "after %s, a refused click beside the one that opened a question does not let the next through",
  async (_, before, wait, [acting, opening, beside, back], expected) => {
    const { sent, show } = onePlace();
    await press(before, { ...SPOT, clientX: acting });
    show(undefined);
    await tick(wait);
    await pressBeside(opening);
    show("second");
    await tick(150);
    await press("Answer second", { ...SPOT, clientX: beside });
    await tick(150);
    await press("Answer second", { ...SPOT, clientX: back });
    expect(sent).toEqual([...expected]);
  }
);

test("a refused click beside the one that sent does not let the next through when the question comes late", async () => {
  const { sent, show } = onePlace();
  await press("Answer first");
  await tick(150);
  await pressBeside(280);
  show(undefined);
  await tick(2_850);
  show("second");
  await tick(100);
  await press("Answer second", { ...SPOT, clientX: 312 });
  expect(sent).toEqual(["first"]);
});

test.each([
  ["with a Cancel just before", true],
  ["with nothing just before", false],
])(
  "%s, a row that comes to Pending changes lets no click through beside the one that opened a question",
  async (_, cancels) => {
    const box = outbox();
    let show: (askId: string | undefined) => void = () => {};
    let comes = () => {};
    function Row(): ReactNode {
      useItemPress("late write");
      return null;
    }
    function Page(): ReactNode {
      const [askId, setAskId] = useState<string | undefined>("first");
      const [row, setRow] = useState(false);
      useLayoutEffect(() => {
        show = setAskId;
        comes = () => setRow(true);
      }, []);
      return (
        <>
          {askId === undefined ? null : <Card askId={askId} key={askId} {...box} />}
          {row ? <Row /> : null}
        </>
      );
    }
    renderIn(<Page />);
    if (cancels) await press("Cancel first");
    act(() => show(undefined));
    await tick(600);
    await pressBeside(300);
    act(() => show("second"));
    await tick(200);
    await press("Answer second", { ...SPOT, clientX: 277 });
    await tick(300);
    act(() => comes());
    await tick(100);
    await press("Answer second", { ...SPOT, clientX: 302 });
    expect(box.sent).toEqual([]);
  }
);

test("a click beside the first of a double click on a row does not send the question it opened", async () => {
  const { sent, show } = onePlace();
  show(undefined);
  await pressBeside(300);
  await tick(150);
  await pressBeside(322);
  await tick(150);
  show("second");
  await tick(50);
  await press("Answer second", { ...SPOT, clientX: 290 });
  expect(sent).toEqual([]);
});

test("a click after a slow answer lands does not send the question that was below it all along", async () => {
  const box = outbox();
  let leave = () => {};
  function List(): ReactNode {
    const [gone, setGone] = useState(false);
    useLayoutEffect(() => {
      leave = () => setGone(true);
    }, []);
    return (
      <>
        {gone ? null : <Card askId="first" {...box} />}
        <Card askId="second" {...box} />
      </>
    );
  }
  renderIn(<List />);
  await tick(3_000);
  await press("Answer first");
  await tick(1_500);
  await press("Answer first");
  await tick(100);
  act(() => box.landing.get("first")?.());
  act(() => leave());
  await tick(100);
  await press("Answer second");
  expect(box.sent).toEqual(["first"]);
});

test("slow clicks while the next question loads do not let one beside the click that sent through", async () => {
  const { sent, show } = onePlace();
  await press("Answer first", { ...SPOT, clientX: 309 });
  await tick(1_600);
  await pressBeside(311);
  await tick(1_100);
  await pressBeside(288);
  await tick(200);
  show("second");
  await tick(900);
  await press("Answer second", { ...SPOT, clientX: 323 });
  expect(sent).toEqual(["first"]);
});

test.each([
  ["a click beside the one that sent it", [], 310],
  ["a click at the very pixel of the one that sent it", [], 300],
  ["a click after refused ones beside the one that sent it", [320, 277], 340],
] as const)("%s opens a question again and takes no second press", async (_, before, opening) => {
  const { sent, show } = onePlace();
  await press("Answer first");
  show(undefined);
  for (const clientX of before) {
    await tick(1_500);
    await pressBeside(clientX);
  }
  await tick(1_500);
  await pressBeside(opening);
  show("first");
  await tick(200);
  await press("Answer first", { ...SPOT, clientX: opening });
  expect(sent).toEqual(["first"]);

  await tick(850);
  await press("Answer first", { ...SPOT, clientX: opening });
  expect(sent).toEqual(["first", "first"]);
});

test("an answer that lands after its question was opened again lets no second press through", async () => {
  const { landing, sent, show } = onePlace();
  await press("Answer first");
  show(undefined);
  await tick(500);
  await pressBeside(310);
  show("first");
  await tick(900);
  act(() => landing.get("first")?.());
  await tick(200);
  await press("Answer first", { ...SPOT, clientX: 310 });
  expect(sent).toEqual(["first"]);
});

function rowsPlace(first: readonly string[]) {
  const { sent } = outbox();
  let set: (ids: readonly string[]) => void = () => {};
  function Row({ id }: { id: string }): ReactNode {
    const { cancel, press: retry } = useItemPress(id);
    return (
      <>
        <button onClick={() => retry("retry", () => sent.push(id))} type="button">
          Retry {id}
        </button>
        <button onClick={() => cancel(() => sent.push(`-${id}`))} type="button">
          Discard {id}
        </button>
      </>
    );
  }
  function Rows(): ReactNode {
    const [ids, setIds] = useState(first);
    useLayoutEffect(() => {
      set = setIds;
    }, []);
    return ids.map((id) => <Row id={id} key={id} />);
  }
  renderIn(<Rows />);
  return { sent, show: (...ids: string[]) => act(() => set(ids)) };
}

test.each([
  ["Retry B", "", ["A", "B"], ["A", "B"]],
  ["Discard B", "", ["A", "B"], ["A", "B"]],
  ["Discard B", " when a row above them leaves between the two taps", ["Z", "A", "B"], ["A", "B"]],
] as const)(
  "Retry A after its row left and came back works at once though a refused tap near it came before it left, and %s waits its second%s",
  async (next, _, first, last) => {
    const { sent, show } = rowsPlace(first);
    const above = first.filter((id) => id === "Z");
    await tap("Retry A");
    await tick(200);
    await tap("Discard A", { ...SPOT, clientX: 360 });
    await tick(300);
    show(...above, "B");
    await tick(200);
    show(...first);
    await tick(800);
    await tap("Retry A");
    expect(sent).toEqual(["A", "A"]);

    await tick(150);
    show(...last);
    await tick(150);
    await tap(next, { ...SPOT, clientX: 340 });
    expect(sent).toEqual(["A", "A"]);
  }
);

test("a kept Retry of a question that left and came back works at once though a click beside it came before it left", async () => {
  const { landing, sent, show } = onePlace();
  await press("Retry kept first");
  await tick(100);
  act(() => landing.get("first")?.());
  await tick(200);
  await pressBeside(310);
  await tick(1_590);
  show(undefined);
  await tick(10);
  show("first");
  await tick(300);
  await press("Retry kept first");
  expect(sent).toEqual(["first", "first"]);
});

test("a kept Retry works at once when another control of its question appears after a click beside the one that sent it", async () => {
  const box = outbox();
  let open = () => {};
  function Other(): ReactNode {
    useAskSubmitGuard("first");
    return null;
  }
  function Question(): ReactNode {
    const [more, setMore] = useState(false);
    useLayoutEffect(() => {
      open = () => setMore(true);
    }, []);
    return (
      <>
        <Card askId="first" {...box} />
        {more ? <Other /> : null}
      </>
    );
  }
  renderIn(<Question />);
  await press("Retry kept first");
  await tick(100);
  act(() => box.landing.get("first")?.());
  await tick(200);
  await pressBeside(310);
  act(() => open());
  await tick(300);
  await press("Retry kept first");
  expect(box.sent).toEqual(["first", "first"]);
});

function SecondControl({ askId }: { askId: string }): ReactNode {
  useAskSubmitGuard(askId);
  return null;
}

function questionWithTwoControls(otherFirst: boolean) {
  const box = outbox();
  let show: (shown: boolean) => void = () => {};
  let open = () => {};
  function Question(): ReactNode {
    const [shown, setShown] = useState(true);
    const [more, setMore] = useState(otherFirst);
    useLayoutEffect(() => {
      show = setShown;
      open = () => setMore(true);
    }, []);
    if (!shown) return null;
    const other = more ? <SecondControl askId="first" /> : null;
    return otherFirst ? (
      <>
        {other}
        <Card askId="first" {...box} />
      </>
    ) : (
      <>
        <Card askId="first" {...box} />
        {other}
      </>
    );
  }
  renderIn(<Question />);
  return {
    open: () => act(() => open()),
    sent: box.sent,
    sends: async () => {
      await press("Retry kept first");
      await tick(100);
      act(() => box.landing.get("first")?.());
    },
    show: (shown: boolean) => act(() => show(shown)),
  };
}

test("a kept Retry of a question that came back works at once when another control of it appears after a click beside it", async () => {
  const { open, sends, sent, show } = questionWithTwoControls(false);
  await sends();
  show(false);
  await tick(10);
  show(true);
  await tick(1_100);
  await pressBeside(310);
  open();
  await tick(300);
  await press("Retry kept first");
  expect(sent).toEqual(["first", "first"]);
});

test.each([
  ["its card first", false],
  ["the other control first", true],
])(
  "a click beside a kept Retry while its question was away makes the Retry wait its second when two controls of it come back together, %s",
  async (_, otherFirst) => {
    const { open, sends, sent, show } = questionWithTwoControls(otherFirst);
    open();
    await sends();
    show(false);
    await tick(200);
    await pressBeside(310);
    await tick(10);
    show(true);
    await tick(300);
    await press("Retry kept first");
    expect(sent).toEqual(["first"]);

    await tick(1_050);
    await press("Retry kept first");
    expect(sent).toEqual(["first", "first"]);
  }
);

test("a second tap is measured from the tap that sent, not from an earlier one near it", async () => {
  const { sent, show } = onePlace();
  await tap("Cancel first");
  await tick(1_100);
  await tap("Answer first", { ...SPOT, clientX: SPOT.clientX + 80 });
  show("second");
  await tap("Answer second", { ...SPOT, clientX: SPOT.clientX + 110 });
  expect(sent).toEqual(["first"]);
});

test("a second press on Cancel never sends the question of its own card", async () => {
  const { sent } = onePlace();
  await press("Cancel first");
  await press("Answer first");
  expect(sent).toEqual([]);

  await tick(1_100);
  await press("Answer first");
  expect(sent).toEqual(["first"]);
});

test("a press aimed at another spot sends the next question at once", async () => {
  const { sent, show } = onePlace();
  await press("Answer first");
  show("second");
  await press("Answer second", { clientX: 300, clientY: 260 });
  expect(sent).toEqual(["first", "second"]);
});

test("a press aimed elsewhere while no question is drawn counts too", async () => {
  const { sent, show } = onePlace();
  await press("Answer first");
  show(undefined);
  await userOnFakeClock().pointer([
    { coords: { clientX: 20, clientY: 20 }, keys: "[MouseLeft]", target: document.body },
  ]);
  show("second");
  await press("Answer second");
  expect(sent).toEqual(["first", "second"]);
});

test("a question that comes long after the first has left takes no second press either", async () => {
  const { sent, show } = onePlace();
  await press("Answer first");
  show(undefined);
  await tick(3_000);
  show("second");
  await tick(300);
  await press("Answer second");
  expect(sent).toEqual(["first"]);
});

test("a late answer moves the next question up under a card that stays", async () => {
  const box = outbox();
  const cards = (askIds: readonly string[]) => (
    <>
      {askIds.map((askId) => (
        <Card askId={askId} key={askId} {...box} />
      ))}
    </>
  );
  const view = renderIn(cards(["first", "second", "third"]));
  await tick(5_000);
  await press("Answer first");
  await tick(3_000);
  box.landing.get("first")?.();
  await tick(300);
  await press("Answer second");
  expect(box.sent).toEqual(["first"]);

  await tick(5_000);
  view.rerender(cards(["second", "third"]));
  await tick(300);
  await press("Answer second");
  expect(box.sent).toEqual(["first"]);

  await press("Answer third", { clientX: 300, clientY: 400 });
  expect(box.sent).toEqual(["first", "third"]);
});

test("Enter pressed twice or held never sends the question that took the place of the first", async () => {
  const { sent, show } = onePlace();
  screen.getByRole("button", { name: "Answer first" }).focus();
  await pressKeys("{Enter}");
  show("second");
  screen.getByRole("button", { name: "Answer second" }).focus();
  await pressKeys("{Enter}");
  expect(sent).toEqual(["first"]);

  await tick(900);
  await pressKeys("{Enter>3/}");
  await tick(900);
  await pressKeys("{Enter}");
  expect(sent).toEqual(["first"]);

  await tick(200);
  await pressKeys("{Enter}");
  expect(sent).toEqual(["first", "second"]);
});

test("a modifier key pressed alone or let go while Enter is held does not end the hold", async () => {
  const { sent, show } = onePlace();
  screen.getByRole("button", { name: "Answer first" }).focus();
  await pressKeys("{Control>}{Enter}{/Control}");
  show("second");
  const next = screen.getByRole("button", { name: "Answer second" });
  next.focus();
  await tick(900);
  next.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "Enter", repeat: true }));
  await tick(900);
  await pressKeys("{AltGraph}");
  await pressKeys("{Control>}{Enter}{/Control}");
  expect(sent).toEqual(["first"]);
});

test("Space held a little long after the second has passed sends the next question", async () => {
  const { sent, show } = onePlace();
  screen.getByRole("button", { name: "Answer first" }).focus();
  await pressKeys("[Space]");
  show("second");
  screen.getByRole("button", { name: "Answer second" }).focus();
  await tick(1_100);
  await pressKeys("[Space>3/]");
  expect(sent).toEqual(["first", "second"]);
});

test("Enter between two presses of Ctrl+Enter lets the next question be sent at once", async () => {
  const { sent, show } = onePlace();
  screen.getByRole("button", { name: "Answer first" }).focus();
  await pressKeys("{Control>}{Enter}{/Control}");
  show("second");
  await pressKeys("{Enter}");
  screen.getByRole("button", { name: "Answer second" }).focus();
  await pressKeys("{Control>}{Enter}{/Control}");
  expect(sent).toEqual(["first", "second"]);
});

test("another key held between the two does not prolong the hold", async () => {
  const { sent, show } = onePlace();
  await press("Answer first");
  show("second");
  await tick(900);
  window.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", repeat: true }));
  await tick(200);
  await press("Answer second");
  expect(sent).toEqual(["first", "second"]);
});

test("another key between the two lets the next question be sent at once", async () => {
  const { sent, show } = onePlace();
  screen.getByRole("button", { name: "Answer first" }).focus();
  await pressKeys("{Enter}");
  show("second");
  await pressKeys("{Tab}");
  screen.getByRole("button", { name: "Answer second" }).focus();
  await pressKeys("{Enter}");
  expect(sent).toEqual(["first", "second"]);
});
