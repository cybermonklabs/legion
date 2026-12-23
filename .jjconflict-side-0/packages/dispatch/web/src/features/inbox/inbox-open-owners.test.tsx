import { afterEach, beforeAll, expect, jest, spyOn } from "bun:test";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";
import { type ComponentProps, type ReactNode, useLayoutEffect, useState } from "react";
import { flushSync } from "react-dom";
import { MemoryRouter } from "react-router-dom";

import { onRealTurns } from "../../__tests__/fake-clock";
import { mockFirstScreen } from "../../__tests__/first-screen-timing";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode, graphNodeFields } from "../../__tests__/graph-fixture";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { renderWithQueries } from "../../__tests__/query-provider";
import { statesOf } from "../../__tests__/registry-states";
import { test } from "../../__tests__/unmounting-test";
import { userOnFakeClock } from "../../__tests__/user";
import { api } from "../../api/client";
import { agentMessagesQuery } from "../../api/queries";
import type {
  Agent,
  Artifact,
  Ask,
  GraphEdge,
  InboxRow,
  IssueReferenceSummary,
  Message,
  MessageRead,
} from "../../api/types";
import {
  beginNamedPress,
  drawInboxOpenResult,
  holdFirstScreenWithoutContent,
  identifyBrowserUser,
  observeBrowserTimings,
  startBrowserVisit,
} from "../../lib/browser-timings";
import {
  INBOX_OPEN_PAINTED_HOLDERS,
  INBOX_OPEN_TEXT_BOX_ATTRIBUTE,
  inboxOpenPrefix,
} from "../../lib/inbox-open-end";
import { InboxOpenGenerationContext, InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { INBOX_OPEN_NAMING_ATTRIBUTE } from "../../lib/timing-contract";
import { AskCompletionCard } from "../ask-body/AskCompletionCard";
import { AskChoiceRow } from "../ask-body/AskOptionRow";
import { type AskTextRenderer, markdownText } from "../ask-body/ask-text";
import { EarlierApproval } from "../ask-body/EarlierApproval";
import { ReplyQuote } from "../conversation/ReplyQuote";
import { ApprovalChip } from "../doc/ApprovalChip";
import { AgentName } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { PostBody } from "../refs/PostBody";
import { timedInboxOpens } from "../refs/painted-holders-fixture";
import { installFakeParseWorker, restoreParseWorker } from "../refs/parse-worker-fixture";
import { WHOLE_TEXT } from "../refs/task-comments";
import { plannerAgentRow } from "../threads/replies-fixture";
import { ApprovalRequestReview } from "./ApprovalRequestReview";
import { AskCard } from "./AskCard";
import { answeredAsk, thread } from "./ask-card-fixture";
import { BlockContent } from "./early-decision";
import { ThreadBody } from "./ThreadBody";

// Each React part an Inbox open waits on draws its words in an inner box it builds tagged with the
// open's identifier, in the commit that builds it, whether or not an open is timed: these rows run
// each such owner with no timed open, and with one that starts before, during and after the
// owner's own wait, and hold that every run draws the same.

beforeAll(warmMarkdownRenderer);

/** The spies a run installed, restored as it ends. */
const spies: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
  restoreParseWorker();
});

const THREAD = "thread-1";
const RESULT = `#inbox-pane [data-inbox-thread="${THREAD}"]`;

/** When the timed open, if any, starts against the owner's own wait. */
type Moment = "untimed" | "before" | "during" | "after";
const MOMENTS: readonly Moment[] = ["untimed", "before", "during", "after"];

const session: Agent = {
  capabilities: ["steer", "btw"],
  dir: "/work",
  host: "box",
  last_activity: "2026-10-12T00:00:00Z",
  last_seen: Date.now(),
  machine_id: "box",
  open_asks: 0,
  roles: [],
  session_id: "planner",
  state: "live",
  title: "Planner",
};

const PLANNER = { id: "planner", kind: "session" } as const;
/** What a session's byline draws before the registry names it, and once it has. */
const UNNAMED = "session:planner…";
const NAMED = "Planner";

/** The agent registry's read of the sessions the owner names, held until the returned settle. */
function heldRegistry(): () => Promise<void> {
  const answer = Promise.withResolvers<void>();
  spies.push(
    spyOn(api, "listAgents").mockResolvedValue([session]),
    spyOn(api, "listAgentStates").mockImplementation(async (sessions, roles) => {
      await answer.promise;
      return statesOf([session])(sessions, roles);
    })
  );
  return () => act(async () => answer.resolve());
}

/** One owner of a timed part, drawn as the selected result's. */
interface OwnerCase {
  /** Mocks the reads the owner makes, and gives the client it reads through and what ends its
   *  wait. */
  readonly arrange: () => { readonly client: QueryClient; readonly settle: () => Promise<void> };
  /** The owner as its host draws it before (`settled` false) and after its wait. */
  readonly draw: (settled: boolean) => ReactNode;
  /** Whether a text box may show `words` at a task's end. */
  readonly allowed: (words: string) => boolean;
  /** Whether the text boxes, in page order, show what the owner shows once its wait is over. */
  readonly settled: (words: readonly string[]) => boolean;
  /** The link, control or editable area the reader holds the focus in once the owner settles,
   *  and what the reader does there before the result is selected again. */
  readonly focus: (root: HTMLElement) => HTMLElement | null;
  readonly hold?: (focused: HTMLElement) => Promise<void>;
  /** What the reader holds: each element that keeps its identity through a reselection, and the
   *  state it keeps. */
  readonly kept: (root: HTMLElement) => readonly unknown[];
  /** Whether the owner marks itself as still waiting, where it does so. */
  readonly waiting?: (root: HTMLElement) => boolean;
}

const textBoxes = (root: ParentNode) => [
  ...root.querySelectorAll<HTMLElement>(`[${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`),
];
const boxWords = (root: ParentNode) => textBoxes(root).map((box) => box.textContent ?? "");

/**
 * Watches `root` from before anything is drawn in it: every element that carries an Inbox open's
 * identifier must have been inserted carrying it, no tag is written onto, or taken off, an element
 * already on the page, and every text box shows, at each task's end, words its owner may show.
 */
function watchTags(root: HTMLElement, allowed: (words: string) => boolean) {
  const built = new WeakSet<Element>();
  const retagged = new Set<string>();
  const shown = new Set<string>();
  const take = (records: readonly MutationRecord[]) => {
    for (const record of records) {
      if (record.type === "attributes") {
        retagged.add(`${(record.target as Element).localName} was ${record.oldValue}`);
        continue;
      }
      for (const node of record.addedNodes) {
        if (!(node instanceof Element)) continue;
        if (node.hasAttribute("elementtiming")) built.add(node);
        for (const tagged of node.querySelectorAll("[elementtiming]")) built.add(tagged);
      }
    }
    for (const words of boxWords(root)) {
      if (!allowed(words)) shown.add(words);
    }
  };
  const observer = new MutationObserver(take);
  observer.observe(root, {
    attributeFilter: ["elementtiming"],
    attributeOldValue: true,
    childList: true,
    subtree: true,
  });
  return {
    check(prefix: string, moment: Moment) {
      take(observer.takeRecords());
      expect([...retagged], moment).toEqual([]);
      expect([...shown], moment).toEqual([]);
      const tagged = [...root.querySelectorAll(`[elementtiming^="${prefix}"]`)];
      expect(tagged.length, moment).toBeGreaterThan(0);
      for (const element of tagged) expect(built.has(element), moment).toBe(true);
    },
    stop: () => observer.disconnect(),
  };
}

/** The page as drawn, with React's own ids, the Markdown painter's block ids and the tags' values
 *  named by their order, so two mounts of the same drawing read the same. */
function drawn(root: HTMLElement): string {
  const names = new Map<string, string>();
  const name = (value: string, kind: string) => {
    let named = names.get(value);
    if (named === undefined) {
      named = `${kind}-${names.size}`;
      names.set(value, named);
    }
    return named;
  };
  return root.innerHTML
    .replace(/elementtiming="([^"]*)"/g, (_, tag: string) => `elementtiming="${name(tag, "tag")}"`)
    .replace(/data-block-id="([^"]*)"/g, (_, id: string) => `data-block-id="${name(id, "block")}"`)
    .replace(/«[^»]*»|:r[0-9a-z]+:|_r_[0-9a-z]+_/g, (id) => name(id, "id"));
}

/**
 * Draws `owner` as the selected result's on a page whose paints a stand-in observes, times an open
 * at `moment`, ends the owner's wait, selects the result again under a new generation, and gives
 * the page as drawn then.
 */
async function drawThrough(owner: OwnerCase, moment: Moment): Promise<string> {
  const main = document.createElement("main");
  main.id = "main-content";
  const screen = mockFirstScreen(main);
  const release = holdFirstScreenWithoutContent("inbox");
  const stops: (() => void)[] = [];
  const { client, settle } = owner.arrange();
  const tags = watchTags(main, owner.allowed);
  const first = inboxOpenPrefix("1", THREAD);
  const again = inboxOpenPrefix("2", THREAD);
  const ui = (settled: boolean, generation: string) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <InboxOpenGenerationContext value={generation}>
          <section id="inbox-pane">
            <div data-inbox-thread={THREAD}>
              <InboxOpenPaintScope threadId={THREAD}>{owner.draw(settled)}</InboxOpenPaintScope>
            </div>
          </section>
        </InboxOpenGenerationContext>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const press = () => {
    screen.now.mockReturnValue(100);
    const timed = beginNamedPress("dispatch.inbox.open", {
      isTrusted: true,
      target: main,
      timeStamp: 100,
      type: "click",
    });
    if (timed?.name !== "dispatch.inbox.open") throw new Error("The open was not timed");
    screen.now.mockReturnValue(110);
    act(() => {
      const stop = drawInboxOpenResult(
        timed,
        RESULT,
        () => true,
        () => false,
        first
      );
      if (stop !== undefined) stops.push(stop);
    });
  };
  const advance = () => act(() => jest.advanceTimersByTime(1));
  screen.observe("/", observeBrowserTimings);
  startBrowserVisit("/", "/", "inbox", undefined);
  if (moment === "before") press();
  const view = render(ui(false, "1"), { container: main });
  try {
    await onRealTurns(() => textBoxes(main).length > 0 || owner.waiting?.(main) === true, "drawn", {
      each: advance,
    });
    if (moment === "during") press();
    await settle();
    view.rerender(ui(true, "1"));
    await onRealTurns(
      () =>
        owner.waiting?.(main) !== true &&
        owner.settled(boxWords(main)) &&
        owner.focus(main) !== null,
      "the owner's wait over",
      { each: advance }
    );
    tags.check(first, moment);
    const focused = owner.focus(main);
    act(() => focused?.focus());
    if (focused !== null) await owner.hold?.(focused);
    const kept = owner.kept(main);
    const boxes = textBoxes(main);
    if (moment === "after") press();
    view.rerender(ui(true, "2"));
    await onRealTurns(
      () => textBoxes(main).every((box) => box.getAttribute("elementtiming")?.startsWith(again)),
      "the boxes built again for the new generation",
      { each: advance }
    );
    tags.check(again, moment);
    // A new generation builds every text box again, and nothing the reader holds.
    expect(
      textBoxes(main).some((box) => boxes.includes(box)),
      moment
    ).toBe(false);
    expect(owner.settled(boxWords(main)), moment).toBe(true);
    // Compared one by one: a failed `toEqual` would print the elements' whole object graphs.
    expect(
      owner.kept(main).map((value, index) => value === kept[index]),
      moment
    ).toEqual(kept.map(() => true));
    expect(document.activeElement === focused, moment).toBe(true);
    return drawn(main);
  } finally {
    tags.stop();
    for (const stop of stops) stop();
    view.unmount();
    client.clear();
    for (const spy of spies.splice(0)) spy.mockRestore();
    release();
    identifyBrowserUser(undefined);
    screen.restore();
  }
}

/** Holds that `owner` draws the same, tags and all, with no timed open and with one at every
 *  moment of its wait. */
async function drawsTheSameTimedOrNot(owner: OwnerCase): Promise<void> {
  const drawings = new Map<Moment, string>();
  for (const moment of MOMENTS) {
    drawings.set(moment, await drawThrough(owner, moment));
  }
  const untimed = drawings.get("untimed");
  for (const moment of MOMENTS) expect(drawings.get(moment), moment).toBe(untimed);
}

const heldClient = () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
};

test("a byline's shown name is built tagged, inside the link it keeps, before and once the registry names it, timed or not", async () => {
  await drawsTheSameTimedOrNot({
    allowed: (words) => words === UNNAMED || words === NAMED,
    arrange: () => ({ client: heldClient(), settle: heldRegistry() }),
    draw: () => <AgentName actor={PLANNER} inline />,
    focus: (root) => root.querySelector<HTMLElement>("[data-agent-name] a"),
    kept: (root) => [
      root.querySelector("[data-agent-name]"),
      root.querySelector("[data-agent-name] a"),
    ],
    settled: (words) => words.join("|") === NAMED,
    waiting: (root) =>
      root.querySelector(`[data-agent-name][${INBOX_OPEN_NAMING_ATTRIBUTE}]`) !== null,
  });
});

const DELETED_LINE = /^Deleted by (session:planner…|Planner) · \S/;

test("a deleted post's line is built tagged with its words whole, its deleter's name a box of its own, timed or not", async () => {
  await drawsTheSameTimedOrNot({
    allowed: (words) => words === UNNAMED || words === NAMED || DELETED_LINE.test(words),
    arrange: () => ({ client: heldClient(), settle: heldRegistry() }),
    draw: () => (
      <PostBody
        deleted={{ at: "2026-10-12T00:00:00Z", by: PLANNER }}
        markdown=""
        surface="inbox-thread-turn"
        taskComments={WHOLE_TEXT}
      />
    ),
    focus: () => document.body,
    kept: (root) => [root.querySelector("[data-inbox-open-body]")],
    settled: ([line, name, ...rest]) =>
      line?.startsWith(`Deleted by ${NAMED} · `) === true && name === NAMED && rest.length === 0,
    waiting: (root) => root.querySelector(`[${INBOX_OPEN_NAMING_ATTRIBUTE}]`) !== null,
  });
});

const LONG_LABEL = `Delayed option${" words".repeat(400)}`;
const OPTION_WORDS = `${LONG_LABEL}A formatted description.`;

test("an option row's text is built tagged inside the row that keeps its input, and built again once its pending part completes, timed or not", async () => {
  await drawsTheSameTimedOrNot({
    allowed: (words) => words === OPTION_WORDS,
    arrange: () => {
      const worker = installFakeParseWorker();
      return {
        client: heldClient(),
        settle: async () => {
          await onRealTurns(() => worker.requests.length > 0, "the label's parse asked", {
            each: () => act(() => jest.advanceTimersByTime(1)),
          });
          void worker.answer(0);
        },
      };
    },
    draw: () => (
      <AskChoiceRow
        checked={false}
        multiple={false}
        name="option"
        onChange={() => {}}
        option={{ description: "A **formatted** description.", label: LONG_LABEL }}
        renderText={markdownText}
      />
    ),
    focus: (root) =>
      root.querySelector("[data-markdown-pending]") === null
        ? root.querySelector<HTMLElement>("input[type=radio]")
        : null,
    kept: (root) => [root.querySelector("label"), root.querySelector("input[type=radio]")],
    settled: (words) => words.join("|") === OPTION_WORDS,
  });
});

test("an option row's text box is built again when its pending part completes, though no open is timed", async () => {
  const worker = installFakeParseWorker();
  const view = renderWithQueries(
    <InboxOpenPaintScope threadId={THREAD}>
      <AskChoiceRow
        checked={false}
        multiple={false}
        name="option"
        onChange={() => {}}
        option={{ label: LONG_LABEL }}
        renderText={markdownText}
      />
    </InboxOpenPaintScope>
  );
  try {
    const input = view.getByRole("radio");
    const [pending] = textBoxes(view.container);
    expect(pending?.querySelector("[data-markdown-pending]")).not.toBeNull();
    await worker.waitForRequests(1);
    await act(() => worker.answer(0));
    // The box is built again once the label stands complete: in the mutation pass after the
    // label's last formatting change, which removes its mark of pending.
    await onRealTurns(
      () =>
        view.container.querySelector("[data-markdown-pending]") === null &&
        textBoxes(view.container)[0] !== pending,
      "the label parsed and its box built again"
    );
    const [completed] = textBoxes(view.container);
    expect(completed === undefined || completed === pending).toBe(false);
    expect(completed?.textContent).toBe(LONG_LABEL);
    expect(view.getByRole("radio")).toBe(input);
    expect(input.nextElementSibling === completed).toBe(true);
  } finally {
    view.unmount();
  }
});

const LONG_REASON = `Superseded by the rollout plan${" words".repeat(400)}`;

/** A question alice asked in its decision block, which the Planner resolved with `LONG_REASON`,
 *  long enough to parse in the worker. */
const RESOLVED_BY_PLANNER: Ask = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "alice", kind: "user" },
  block_id: null,
  created_at: "2026-10-12T00:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Ship it behind a flag?",
  resolution: { actor: PLANNER, at: "2026-10-12T01:00:00Z", kind: "resolved", reason: LONG_REASON },
  state: "resolved",
  urgency: "low",
};

const RESOLVED_RECORD = (
  <AskCompletionCard artifactSlug={undefined} ask={RESOLVED_BY_PLANNER} edits={[]} frame="block" />
);

test("a resolved record's state label and reason are built tagged beside the byline link it keeps, the reason again once it parses, timed or not", async () => {
  await drawsTheSameTimedOrNot({
    allowed: (words) => ["Resolved", UNNAMED, NAMED, LONG_REASON].includes(words),
    arrange: () => {
      const worker = installFakeParseWorker();
      const name = heldRegistry();
      return {
        client: heldClient(),
        settle: async () => {
          await name();
          await onRealTurns(() => worker.requests.length > 0, "the reason's parse asked", {
            each: () => act(() => jest.advanceTimersByTime(1)),
          });
          void worker.answer(0);
        },
      };
    },
    draw: () => RESOLVED_RECORD,
    focus: (root) =>
      root.querySelector("[data-markdown-pending], [data-markdown-source]") === null
        ? root.querySelector<HTMLElement>("[data-agent-name] a")
        : null,
    kept: (root) => [
      root.querySelector("[data-ask-record]"),
      root.querySelector("[data-agent-name]"),
      root.querySelector("[data-agent-name] a"),
    ],
    settled: (words) => words.join("|") === ["Resolved", NAMED, LONG_REASON].join("|"),
    waiting: (root) =>
      root.querySelector(`[data-agent-name][${INBOX_OPEN_NAMING_ATTRIBUTE}]`) !== null,
  });
});

test("a resolved record's byline link keeps its element and the focus while the reason's box is built again around its late words", async () => {
  const worker = installFakeParseWorker();
  const name = heldRegistry();
  const view = renderWithQueries(
    <MemoryRouter>
      <InboxOpenPaintScope threadId={THREAD}>{RESOLVED_RECORD}</InboxOpenPaintScope>
    </MemoryRouter>
  );
  try {
    await name();
    const link = view.container.querySelector<HTMLElement>("[data-agent-name] a");
    if (link === null) throw new Error("the resolver's byline has no link");
    act(() => link.focus());
    const reason = () => view.container.querySelector("[data-ask-resolution-reason]");
    const parsing = reason();
    expect(
      parsing?.querySelector("[data-markdown-pending], [data-markdown-source]"),
      "cannot decide: the reason is not still parsing"
    ).not.toBeNull();
    await worker.waitForRequests(1);
    await act(() => worker.answer(0));
    await onRealTurns(
      () =>
        view.container.querySelector("[data-markdown-pending], [data-markdown-source]") === null &&
        reason() !== parsing,
      "the reason parsed and its box built again"
    );
    expect(reason()?.textContent).toBe(LONG_REASON);
    expect(view.container.querySelector("[data-agent-name] a") === link).toBe(true);
    expect(document.activeElement === link).toBe(true);
  } finally {
    view.unmount();
  }
});

/** An option's label holding CORE-1's picture `shot.png` at its latest version. */
const PICTURE_LABEL = "See ![shot.png](dispatch://CORE-1/artifact/shot-png)";

/** CORE-1's summary, listing its picture `shot.png` at version 1. */
const SHOT_SUMMARY: IssueReferenceSummary = {
  documents: [
    {
      id: "artifact-shot",
      kind: "image",
      latest_version: 1,
      name: "shot.png",
      primary: false,
      slug: "shot-png",
    },
  ],
  key: "CORE-1",
  project: "CORE",
  status: "in_progress",
  title: "Core one",
};

/** An open's view of the option `withTimedPictureOption` draws: its page, each paint the row gives
 *  the stand-in observer, the marks sent, and when the open was pressed, at the latest. */
interface TimedPictureOption {
  readonly load: () => void;
  readonly main: HTMLElement;
  readonly marks: () => unknown[];
  readonly opened: number;
  readonly paint: (renderTime: number) => void;
}

/**
 * Draws the selected result's option whose label is `PICTURE_LABEL` on a shown page, with every
 * element of it laid out in view and every picture loading until `load`, times an open of it from
 * before it is drawn (`timedInboxOpens`), and runs `row`. The row stubs the summary's read first.
 */
async function withTimedPictureOption(row: (option: TimedPictureOption) => Promise<void>) {
  // The bytes route is same-origin: at happy-dom's `about:blank` no relative `src` resolves.
  const page = window as unknown as HappyDOMWindow;
  const address = location.href;
  page.happyDOM.setURL("https://dispatch.test/");
  let loaded = false;
  const kept = (["complete", "naturalWidth"] as const).map(
    (name) => [name, Object.getOwnPropertyDescriptor(HTMLImageElement.prototype, name)] as const
  );
  Object.defineProperty(HTMLImageElement.prototype, "complete", {
    configurable: true,
    get: () => loaded,
  });
  Object.defineProperty(HTMLImageElement.prototype, "naturalWidth", {
    configurable: true,
    get: () => (loaded ? 640 : 0),
  });
  spies.push({
    mockRestore: () => {
      for (const [name, descriptor] of kept) {
        if (descriptor === undefined) Reflect.deleteProperty(HTMLImageElement.prototype, name);
        else Object.defineProperty(HTMLImageElement.prototype, name, descriptor);
      }
    },
  });
  const main = document.createElement("main");
  main.id = "main-content";
  document.body.append(main);
  const opens = timedInboxOpens(main);
  spies.push(
    spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      return main.contains(this) ? new DOMRect(0, 0, 200, 20) : new DOMRect(0, 0, 0, 0);
    })
  );
  const client = heldClient();
  let view: { readonly unmount: () => void } | undefined;
  try {
    opens.open(inboxOpenPrefix("1", THREAD));
    const opened = performance.now();
    view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <InboxOpenGenerationContext value="1">
            <div data-inbox-thread={THREAD}>
              <InboxOpenPaintScope threadId={THREAD}>
                <AskChoiceRow
                  checked={false}
                  multiple={false}
                  name="option"
                  onChange={() => {}}
                  option={{ label: PICTURE_LABEL }}
                  renderText={markdownText}
                />
              </InboxOpenPaintScope>
            </div>
          </InboxOpenGenerationContext>
        </QueryClientProvider>
      </MemoryRouter>,
      { container: main }
    );
    await act(async () => {});
    await row({
      load: () => {
        loaded = true;
      },
      main,
      marks: () => opens.marks(),
      opened,
      paint: (renderTime) => opens.paint(renderTime),
    });
  } finally {
    view?.unmount();
    client.clear();
    opens.restore();
    main.remove();
    page.happyDOM.setURL(address);
  }
}

/** The picture drawn in the option's text box, once it is. */
function pictureInBox(main: HTMLElement): Promise<HTMLImageElement> {
  return waitFor(() => {
    const found = textBoxes(main)[0]?.querySelector("img");
    if (found == null) throw new Error("The picture is not drawn in the option's box yet.");
    return found;
  });
}

test("a picture still loading in an option's label keeps the open from ending before the picture is painted", async () => {
  const summary = Promise.withResolvers<IssueReferenceSummary>();
  spies.push(spyOn(api, "getIssueSummary").mockImplementation(() => summary.promise));
  await withTimedPictureOption(async ({ load, main, marks, paint }) => {
    act(() => paint(performance.now()));
    expect(marks(), "a mark while the picture's summary is read").toEqual([]);
    await act(async () => summary.resolve(SHOT_SUMMARY));
    const image = await pictureInBox(main);
    // The stand-in paints the loading picture too, which Chromium does not: what keeps the open
    // is the hold on the picture's load.
    act(() => paint(performance.now()));
    expect(marks(), "a mark while the picture loads").toEqual([]);
    load();
    act(() => {
      image.dispatchEvent(new Event("load"));
    });
    await waitFor(() => expect(marks()).toHaveLength(1));
  });
});

test("a picture in an option's label that fails to load ends the open at the paint of the box its words are drawn in", async () => {
  spies.push(spyOn(api, "getIssueSummary").mockResolvedValue(SHOT_SUMMARY));
  await withTimedPictureOption(async ({ main, marks, opened, paint }) => {
    const image = await pictureInBox(main);
    act(() => paint(performance.now()));
    expect(marks(), "a mark while the picture loads").toEqual([]);
    // A load that fails is the browser's own event, which no reader action stands for.
    act(() => {
      image.dispatchEvent(new Event("error"));
    });
    await afterFrameAndTasks();
    expect(marks(), "a mark before the box of the picture's words is painted").toEqual([]);
    const box = main.querySelector("[data-dispatch-picture] [data-inbox-open-text]");
    expect(box?.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("1", THREAD));
    const painted = performance.now();
    act(() => paint(painted));
    await waitFor(() => expect(marks()).toHaveLength(1));
    const [mark] = marks() as { duration_ms: number }[];
    expect(mark.duration_ms).toBeGreaterThanOrEqual(painted - opened);
  });
});

/** An open's view of the result `withTimedResult` draws: its page, each paint the row gives the
 *  stand-in observer, of the tagged elements `paints` takes, the marks sent, and when the open was
 *  pressed, at the latest. */
interface TimedResult {
  readonly main: HTMLElement;
  readonly marks: () => unknown[];
  readonly opened: number;
  readonly paint: (renderTime: number, paints?: (element: Element) => boolean) => void;
}

/** Draws `owner` as the selected result's on a shown page, with every element of it laid out in
 *  view, times an open of it from before it is drawn (`timedInboxOpens`), and runs `row`. */
async function withTimedResult(
  owner: ReactNode,
  client: QueryClient,
  row: (result: TimedResult) => Promise<void>
) {
  const main = document.createElement("main");
  main.id = "main-content";
  document.body.append(main);
  const opens = timedInboxOpens(main);
  spies.push(
    spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
      return main.contains(this) ? new DOMRect(0, 0, 200, 20) : new DOMRect(0, 0, 0, 0);
    })
  );
  let view: { readonly unmount: () => void } | undefined;
  try {
    opens.open(inboxOpenPrefix("1", THREAD));
    const opened = performance.now();
    view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <InboxOpenGenerationContext value="1">
            <div data-inbox-thread={THREAD}>
              <InboxOpenPaintScope threadId={THREAD}>{owner}</InboxOpenPaintScope>
            </div>
          </InboxOpenGenerationContext>
        </QueryClientProvider>
      </MemoryRouter>,
      { container: main }
    );
    await act(async () => {});
    await row({
      main,
      marks: () => opens.marks(),
      opened,
      paint: (renderTime, paints) => opens.paint(renderTime, paints),
    });
  } finally {
    view?.unmount();
    client.clear();
    opens.restore();
    main.remove();
  }
}

/** That the open's one mark ends no earlier than the paint at `painted`. */
async function endsNoEarlierThan({ marks, opened }: TimedResult, painted: number): Promise<void> {
  await waitFor(() => expect(marks()).toHaveLength(1));
  const [mark] = marks() as { duration_ms: number }[];
  expect(mark.duration_ms).toBeGreaterThanOrEqual(painted - opened);
}

/**
 * Draws `owner` as the selected result's (`withTimedResult`) with the text of its preview
 * (`preview`) parsing in the faked worker, and holds that the open waits through the parse, though
 * the rest of the result painted, and ends no earlier than the paint of the preview's element
 * built again around its formatted words. `reveal` is the reader's act on the drawn result that
 * draws the preview, where one does.
 */
async function endsAtItsPreviewsPaint(
  owner: ReactNode,
  client: QueryClient,
  preview: string,
  reveal?: (main: HTMLElement) => void
) {
  const worker = installFakeParseWorker();
  await withTimedResult(owner, client, async (result) => {
    const { main, marks, paint } = result;
    if (reveal !== undefined) act(() => reveal(main));
    const parsing = await waitFor(() => {
      const found = main.querySelector(preview);
      if (found === null) throw new Error("The preview is not drawn yet.");
      return found;
    });
    expect(
      parsing.hasAttribute("data-markdown-pending"),
      "cannot decide: the preview is not parsing"
    ).toBe(true);
    act(() => paint(performance.now()));
    await afterFrameAndTasks();
    expect(marks(), "a mark while the preview parses").toEqual([]);
    await act(() => worker.answer(0));
    await waitFor(() =>
      expect(main.querySelector("[data-markdown-pending], [data-markdown-source]")).toBeNull()
    );
    await afterFrameAndTasks();
    expect(marks(), "a mark before the formatted preview is painted").toEqual([]);
    const formatted = main.querySelector(preview);
    expect(formatted === parsing, "the formatted words kept the element painted before").toBe(
      false
    );
    expect(formatted?.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("1", THREAD));
    const painted = performance.now();
    act(() => paint(painted));
    await endsNoEarlierThan(result, painted);
  });
}

/** A GitHub issue's body, long enough to parse in the worker, which GitHub's read answers. */
const LONG_ISSUE = { body: `The widget crashes on start${" again".repeat(400)}`, title: "Crash" };

test("a body that is one GitHub issue ends the open at the paint of its card's preview, built again once the issue's body parses", async () => {
  spies.push(
    spyOn(api, "githubRest").mockResolvedValue(
      new Response(JSON.stringify(LONG_ISSUE), { headers: { "Content-Type": "application/json" } })
    )
  );
  const client = heldClient();
  client.setQueryData(["github", "/repos/acme/widgets/issues/7"], LONG_ISSUE);
  await endsAtItsPreviewsPaint(
    <MarkdownBody markdown="https://github.com/acme/widgets/issues/7" taskComments={WHOLE_TEXT} />,
    client,
    "a > [data-markdown-preview]"
  );
});

test("a reply quote, as a composer draws one, ends the open at the paint of its preview, built again once the quoted reply parses", async () => {
  await endsAtItsPreviewsPaint(
    <>
      <MarkdownBody markdown="Have a look at the build." taskComments={WHOLE_TEXT} />
      <ReplyQuote
        author={{ id: "alice", kind: "user" }}
        excerpt={`Looked at the build${" again".repeat(400)}`}
        to="/issues/CORE-1?comment=comment-2"
      />
    </>,
    heldClient(),
    "[data-markdown-preview]"
  );
});

/** The references read of the ask `ask-1`: one node cites it, a comment of OPS-1 but for what
 *  `node` says, with the excerpt `excerpt` where it has one. */
function citedByOne(excerpt: string | undefined, node: Partial<GraphEdge["node"]> = {}): void {
  spies.push(
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    spyOn(api, "getReferences").mockResolvedValue({
      edges: [
        {
          created_at: "2026-10-20T10:00:00Z",
          direction: "in",
          ...(excerpt === undefined ? {} : { excerpt: { text: excerpt } }),
          kind: "mentions",
          node: {
            ...graphNodeFields(),
            id: "comment-9",
            issue_key: "OPS-1",
            kind: "comment",
            project: "OPS",
            ref: "dispatch://OPS-1/comment/comment-9",
            ...node,
          },
          source_seq: 9,
        },
      ],
      node: graphNode({ id: "ask-1", kind: "ask" }),
    })
  );
}

/** The reader's press of Referenced by on the ask card drawn in `main`. */
function openReferencedBy(main: HTMLElement): void {
  const toggle = [...main.querySelectorAll("button")].find(
    ({ textContent }) => textContent === "Referenced by (1)"
  );
  if (toggle === undefined) throw new Error("The card draws no Referenced by.");
  toggle.click();
}

/** The ask `ask-1`, cited once, as its card is handed it. */
const citedAsk = answeredAsk({ author: { id: "alice", kind: "user" }, referenced_by_count: 1 });

test("an ask card's Referenced by, opened in its Inbox result, ends the open at the paint of a citing comment's excerpt, built again once the excerpt parses", async () => {
  // Past the clamp's length, so the row draws it as a preview, and long enough to parse in the
  // worker.
  citedByOne(`The rollout plan cites this ask${" again".repeat(400)}`);
  await endsAtItsPreviewsPaint(
    <AskCard ask={citedAsk} initialThread={thread(citedAsk)} />,
    heldClient(),
    'section[aria-label="Referenced by"] [data-markdown-preview]',
    openReferencedBy
  );
});

/**
 * Draws the card of `citedAsk` as the selected result's (`withTimedResult`), opens its Referenced
 * by, and holds that the open waits for the part of a row that `part` names, which shows `words`,
 * though the rest of the result painted, and ends no earlier than that part's paint.
 */
async function referencedByEndsAt(part: string, words: string): Promise<void> {
  await withTimedResult(
    <AskCard ask={citedAsk} initialThread={thread(citedAsk)} />,
    heldClient(),
    async (result) => {
      const { main, marks, paint } = result;
      act(() => openReferencedBy(main));
      await waitFor(() => {
        expect(main.querySelector(part)).toHaveTextContent(words);
        expect(main.querySelector("[data-markdown-pending]")).toBeNull();
      });
      act(() => paint(performance.now(), (element) => element.closest(part) === null));
      await afterFrameAndTasks();
      expect(marks(), "a mark before the row's part painted").toEqual([]);
      const painted = performance.now();
      act(() => paint(painted));
      await endsNoEarlierThan(result, painted);
    }
  );
}

test("an ask card's Referenced by, opened in its Inbox result, ends the open at the paint of a deleted citing comment's line", async () => {
  citedByOne(undefined, {
    deleted_at: "2026-10-20T11:00:00Z",
    deleted_by: { id: "bob", kind: "user" },
  });
  await referencedByEndsAt(
    'section[aria-label="Referenced by"] [data-post-deleted]',
    "Deleted by bob"
  );
});

// A citing issue is listed by its title, the line it is, drawn as no stored body is.
test("an ask card's Referenced by, opened in its Inbox result, ends the open at the paint of a citing issue's title", async () => {
  citedByOne("Roll out the release train", {
    id: "OPS-1",
    kind: "issue",
    ref: "dispatch://OPS-1",
  });
  await referencedByEndsAt(
    'section[aria-label="Referenced by"] li > :is(p, [data-inbox-open-text])',
    "Roll out the release train"
  );
});

/** A renderer of an option's words that draws nothing until its engine has loaded, as the page's
 *  own engine does for a stored text while its chunk is still on the way (`renderWithEngine`),
 *  and draws them at once in a mount after that, as the loaded engine does. */
function lateWords(): { readonly load: () => void; readonly renderText: AskTextRenderer } {
  let loaded = false;
  const waiting = new Set<() => void>();
  function Words({ markdown }: { readonly markdown: string }): ReactNode {
    const [shown, setShown] = useState(loaded);
    useLayoutEffect(() => {
      if (shown) return;
      const show = () => setShown(true);
      waiting.add(show);
      return () => {
        waiting.delete(show);
      };
    }, [shown]);
    return <span>{shown ? markdown : null}</span>;
  }
  return {
    load: () => {
      loaded = true;
      for (const show of [...waiting]) show();
    },
    renderText: ({ markdown }) => <Words markdown={markdown} />,
  };
}

const reactGlobals = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };

// The box is built again in the microtask that sees its words attach, so no later task, and no
// frame between the two, can paint the complete words in the box drawn without them: Chromium
// would time that paint, the box's first, and never the new box's. Outside `act`, React puts an
// update it is not made to commit at once into a task of its scheduler's.
test("an option row's text box drawn before its words is built again in the microtasks of the task its words attach in", async () => {
  const words = lateWords();
  const view = renderWithQueries(
    <InboxOpenPaintScope threadId={THREAD}>
      <AskChoiceRow
        checked={false}
        multiple={false}
        name="option"
        onChange={() => {}}
        option={{ label: "Ship the first reading" }}
        renderText={words.renderText}
      />
    </InboxOpenPaintScope>
  );
  const acting = reactGlobals.IS_REACT_ACT_ENVIRONMENT;
  try {
    const input = view.getByRole("radio");
    const [empty] = textBoxes(view.container);
    expect(empty?.textContent).toBe("");
    reactGlobals.IS_REACT_ACT_ENVIRONMENT = false;
    flushSync(() => words.load());
    expect(empty?.textContent, "cannot decide: the words did not attach").toBe(
      "Ship the first reading"
    );
    for (let turn = 0; turn < 5; turn += 1) await Promise.resolve();
    const atTheOption = input.nextElementSibling;
    expect(atTheOption === empty, "the box the words attached in").toBe(false);
    expect(atTheOption?.hasAttribute(INBOX_OPEN_TEXT_BOX_ATTRIBUTE)).toBe(true);
    expect(atTheOption?.textContent).toBe("Ship the first reading");
    expect(atTheOption?.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("0", THREAD));
    reactGlobals.IS_REACT_ACT_ENVIRONMENT = acting;
    await act(async () => {});
    expect(input.nextElementSibling === atTheOption, "the box once React has committed").toBe(true);
    expect(view.getByRole("radio")).toBe(input);
  } finally {
    reactGlobals.IS_REACT_ACT_ENVIRONMENT = acting;
    await act(async () => {});
    view.unmount();
  }
});

function message(id: string, body: string, overrides: Partial<Message> = {}): Message {
  return {
    author: { id: "alice", kind: "user" },
    body,
    broadcast_id: null,
    created_at: "2026-10-12T00:00:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: "session:planner",
    ...overrides,
  };
}

const SEND = "Send";
/** What the composer's quote of the Planner's reply shows: its lead, then the reply's words. */
const QUOTED_REPLY = "— Looked at it.";
const DRAFT = "A draft kept";
const composerField = (root: HTMLElement) =>
  root.querySelector<HTMLTextAreaElement>("[data-inbox-agent-composer] textarea");
const sendButton = (root: HTMLElement) =>
  root.querySelector<HTMLButtonElement>("[data-inbox-agent-composer] button[type=submit]");

test("an Agent thread's composer, drawn once the registry answers for its session, builds its Send label tagged, and a reselection keeps its draft, focus and caret, timed or not", async () => {
  await drawsTheSameTimedOrNot({
    allowed: (words) => [UNNAMED, NAMED, QUOTED_REPLY, SEND].includes(words),
    arrange: () => {
      const client = heldClient();
      client.setQueryData(agentMessagesQuery("planner").queryKey, [
        {
          message: message("message-1", "Have a look at the build"),
          replies: [
            message("reply-1", "Looked at it.", {
              author: PLANNER,
              created_at: "2026-10-12T01:00:00Z",
              in_reply_to: "message-1",
            }),
          ],
        } satisfies MessageRead,
      ]);
      return { client, settle: heldRegistry() };
    },
    draw: () => <ThreadBody thread={plannerAgentRow({ unread_reply_ids: [] })} />,
    focus: (root) => (sendButton(root) === null ? null : composerField(root)),
    hold: async (field) => {
      await userOnFakeClock().type(field, DRAFT);
      (field as HTMLTextAreaElement).setSelectionRange(2, 7);
    },
    kept: (root) => {
      const field = composerField(root);
      return [field, sendButton(root), field?.value, field?.selectionStart, field?.selectionEnd];
    },
    // The reply's byline, the composer's "Replying to" name, its quote of the reply, a preview
    // that times its own words, and Send's words.
    settled: (words) => words.join("|") === [NAMED, NAMED, QUOTED_REPLY, SEND].join("|"),
    waiting: (root) =>
      root.querySelector(`[data-inbox-thread="message-1"][${INBOX_OPEN_NAMING_ATTRIBUTE}]`) !==
      null,
  });
});

function leadDocument(): Artifact {
  return {
    approval: { ask_id: "ask-a", carries_version: null, latest_version: 4, state: "awaiting" },
    created_at: "2026-10-01T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-1",
    issue_key: "CORE-1",
    kind: "doc",
    name: "spec.md",
    primary: true,
    project: "CORE",
    ref_key: "CORE-1/spec",
    session_id: null,
    slug: "spec",
    versions: [],
  };
}

const SPEC = { artifact_id: "artifact-1", name: "spec.md", requested_version: 4, version: 4 };

function approvalRow(): InboxRow {
  return {
    answer: null,
    approval: {
      artifact_id: "artifact-1",
      documents: [SPEC],
      name: "spec.md",
      requested_version: 4,
      version: 4,
    },
    asked_by: { id: "alice", kind: "user" },
    body: "Approve spec.md at version 4?",
    created_at: "2026-10-02T09:00:00Z",
    edited_at: "2026-10-02T09:00:00Z",
    id: "ask-a",
    issue_key: "CORE-1",
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    owner: { issue_key: "CORE-1", kind: "issue", title: "Ship it" },
    project: "CORE",
    ref: "/issues/CORE-1/docs/spec",
    state: "open",
    urgency: "normal",
  } as unknown as InboxRow;
}

const APPROVE = "Approve";
const approveButton = (root: HTMLElement) =>
  root.querySelector<HTMLElement>("[data-approval-request-approve]");

test("an approval request's Approve and its document's state, drawn once its document's read says it waits, build their words tagged beside and inside the button it keeps, timed or not", async () => {
  const ask = approvalRow();
  const documents = (
    settled: boolean
  ): ComponentProps<typeof ApprovalRequestReview>["documents"] => [
    { document: SPEC, state: settled ? "awaiting" : "pending" },
  ];
  const state = " · Awaiting approval";
  await drawsTheSameTimedOrNot({
    allowed: (words) => words === APPROVE || words === state,
    arrange: () => ({ client: heldClient(), settle: async () => {} }),
    draw: (settled) => (
      <ApprovalRequestReview
        artifact={leadDocument()}
        ask={ask}
        documents={documents(settled)}
        onAnswered={() => {}}
      />
    ),
    focus: approveButton,
    kept: (root) => [approveButton(root)],
    settled: (words) => words.join("|") === [state, APPROVE].join("|"),
    waiting: (root) => approveButton(root) === null,
  });
});

const EARLIER_WORDS = "Approved at version 3 on 2026-10-01 by ";

test("an approval chip's label and an earlier approval's words are built tagged beside the chip button and Show diff they keep, again as the chip's state changes, timed or not", async () => {
  const awaiting = leadDocument();
  const approved: Artifact = {
    ...awaiting,
    approval: { carries_version: null, latest_version: 4, state: "approved", version: 4 },
  };
  await drawsTheSameTimedOrNot({
    allowed: (words) => ["Awaiting approval", "Approved v4", EARLIER_WORDS].includes(words),
    arrange: () => ({ client: heldClient(), settle: async () => {} }),
    draw: (settled) => (
      <>
        <ApprovalChip approve={false} artifact={settled ? approved : awaiting} variant="header" />
        <EarlierApproval
          approval={{
            approved: {
              at: "2026-10-01T00:00:00Z",
              by: { id: "alice", kind: "user" },
              carries_version: null,
              version: 3,
            },
            artifact_id: "artifact-1",
            documents: [SPEC],
            name: "spec.md",
            requested_version: 4,
            version: 4,
          }}
        />
      </>
    ),
    focus: (root) => root.querySelector<HTMLElement>('button[aria-haspopup="dialog"]'),
    kept: (root) => [
      root.querySelector('button[aria-haspopup="dialog"]'),
      root.querySelector("button[aria-expanded]"),
    ],
    settled: (words) => words.join("|") === ["Approved v4", EARLIER_WORDS].join("|"),
  });
});

/** The block a malformed decision's early form draws the content of (`BlockContent`). */
function malformedBlock(): ProseMirrorNode {
  const parsed = loadedEngine()?.parse(
    ":::ask{#ship_it}\nShip behind a flag?\n\n- Ship: Release it\n- Hold\n:::\n"
  );
  if (parsed === undefined) throw new Error("the engine parsed nothing");
  let found: ProseMirrorNode | undefined;
  parsed.descendants((node) => {
    if (found === undefined && node.type.name === "ask") found = node;
    return found === undefined;
  });
  if (found === undefined) throw new Error("the engine parsed no question block");
  return found;
}

test("a malformed decision's block content is built with each text holder tagged inside an Inbox result, and built again tagged for a new generation", () => {
  const node = malformedBlock();
  const main = document.createElement("main");
  document.body.append(main);
  const tags = watchTags(main, () => true);
  const ui = (generation: string) => (
    <InboxOpenGenerationContext value={generation}>
      <InboxOpenPaintScope threadId={THREAD}>
        <BlockContent node={node} />
      </InboxOpenPaintScope>
    </InboxOpenGenerationContext>
  );
  const view = render(ui("1"), { container: main });
  try {
    expect(main.querySelector("[data-inbox-open-body]")).not.toBeNull();
    const first = [...main.querySelectorAll(INBOX_OPEN_PAINTED_HOLDERS)];
    expect(first.map((holder) => holder.textContent)).toContain("Ship behind a flag?");
    for (const holder of first) {
      expect(holder.getAttribute("elementtiming") ?? "").toStartWith(inboxOpenPrefix("1", THREAD));
    }
    tags.check(inboxOpenPrefix("1", THREAD), "untimed");
    view.rerender(ui("2"));
    const again = [...main.querySelectorAll(INBOX_OPEN_PAINTED_HOLDERS)];
    expect(again.some((holder) => first.includes(holder))).toBe(false);
    for (const holder of again) {
      expect(holder.getAttribute("elementtiming") ?? "").toStartWith(inboxOpenPrefix("2", THREAD));
    }
    tags.check(inboxOpenPrefix("2", THREAD), "untimed");
  } finally {
    tags.stop();
    view.unmount();
    main.remove();
  }
});

test("outside an Inbox result each owner draws its words with no text box, no tag and no mark of waiting", async () => {
  const settle = heldRegistry();
  const client = heldClient();
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AgentName actor={PLANNER} inline />
        <PostBody
          deleted={{ at: "2026-10-12T00:00:00Z", by: null }}
          markdown=""
          surface="inbox-thread-turn"
          taskComments={WHOLE_TEXT}
        />
        <AskChoiceRow
          checked={false}
          multiple={false}
          name="option"
          onChange={() => {}}
          option={{ label: "Ship it" }}
          renderText={markdownText}
        />
        <ApprovalRequestReview
          artifact={leadDocument()}
          ask={approvalRow()}
          documents={[{ document: SPEC, state: "awaiting" }]}
          onAnswered={() => {}}
        />
        <section aria-label="Block content">
          <BlockContent node={malformedBlock()} />
        </section>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    expect(view.container.querySelector(`[${INBOX_OPEN_NAMING_ATTRIBUTE}]`)).toBeNull();
    await settle();
    await onRealTurns(
      () => view.container.querySelector("[data-agent-name] a")?.textContent === NAMED,
      "the byline named"
    );
    expect(textBoxes(view.container)).toEqual([]);
    expect(view.container.querySelector("[elementtiming]")).toBeNull();
    expect(view.container.querySelector(`[${INBOX_OPEN_NAMING_ATTRIBUTE}]`)).toBeNull();
    expect(view.container.querySelector("[data-agent-name] a")?.firstChild?.nodeType).toBe(
      Node.TEXT_NODE
    );
    expect(approveButton(view.container)?.firstChild?.nodeType).toBe(Node.TEXT_NODE);
    expect(
      view.container.querySelector("[data-post-deleted]")?.closest("[data-inbox-open-body]")
    ).toBeNull();
    const content = view.getByRole("region", { name: "Block content" });
    expect(content).toHaveTextContent("Ship behind a flag?");
    expect(content.querySelector("[data-inbox-open-body]")).toBeNull();
  } finally {
    view.unmount();
    client.clear();
  }
});
