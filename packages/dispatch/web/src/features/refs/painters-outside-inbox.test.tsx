import {
  afterEach,
  beforeAll,
  beforeEach,
  expect,
  type Mock,
  setSystemTime,
  spyOn,
} from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { statesOf } from "../../__tests__/registry-states";
import { test } from "../../__tests__/unmounting-test";
import { api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { Agent, Ask, Comment } from "../../api/types";
import { type PageWords, PageWordsProvider } from "../../components/tooltips";
import { AskCompletionCard } from "../ask-body/AskCompletionCard";
import { AskHeader } from "../ask-body/AskHeader";
import { AskChoiceRow, AskRecordRow } from "../ask-body/AskOptionRow";
import { Body } from "../ask-body/ask-body-fixture";
import { markdownText } from "../ask-body/ask-text";
import { MentionComposer } from "../conversation/MentionComposer";
import { AskThread, type AskThreadQuery } from "../inbox/AskThread";
import { answeredAsk, thread } from "../inbox/ask-card-fixture";
import { AgentName } from "./AgentName";
import { resetCodeHighlighting } from "./code-highlighting";
import { invalidateGitHubSnippets } from "./github-snippets";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { resetMermaidDiagrams } from "./mermaid-diagrams";
import { PostBody } from "./PostBody";
import { DeletedBody } from "./PostMarks";
import { AddOnWorker, addOnAnswers } from "./painted-holders-fixture";
import { settleRefPickerSearch } from "./ref-picker-fixture";
import { SessionAgentName } from "./SessionName";
import { WHOLE_TEXT } from "./task-comments";

// Each painter here is drawn in the Inbox and on the pages outside it. Outside an Inbox scope
// (`useInboxOpenElementTiming` undefined) it draws none of the Inbox open's marks or boxes, so
// each row draws one outside any scope and compares its settled DOM with the DOM `main` draws for
// the same input.

const NOW = Date.parse("2026-10-12T12:00:00Z");
const AT = "2026-10-12T09:00:00Z";

/** A `<time>`'s title: `at` in the machine's locale and zone. */
function local(at: string): string {
  return new Date(at).toLocaleString();
}

const PLANNER_ID = "abcdef1234567890";
const WORKER_ID = "fedcba9876543210";
/** A session the listener does not list. */
const GONE_ID = "0123456789abcdef";
const PLANNER = {
  id: PLANNER_ID,
  kind: "session",
  origin: { session_title: "Planner" },
  owner: "alice",
} as const;

function listed(sessionId: string, title: string): Agent {
  return {
    capabilities: [],
    dir: "/w",
    host: "host",
    last_activity: null,
    last_seen: NOW - 3 * 60_000,
    machine_id: "host",
    open_asks: 0,
    roles: [],
    session_id: sessionId,
    state: "live",
    title,
  };
}

/** The new issue page's surface (`NoTooltips`), each word its key. */
const PAGE_WORDS = new Proxy(
  { authorText: { "data-author-text": "" }, pageChrome: { "data-page-chrome": "" } },
  {
    get: (marks, table) =>
      table in marks
        ? marks[table as keyof typeof marks]
        : new Proxy({}, { get: (_words, word) => String(word) }),
  }
) as unknown as PageWords;

beforeAll(warmMarkdownRenderer);

let states: Mock<typeof api.listAgentStates>;
beforeEach(() => {
  setSystemTime(NOW);
  states = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([listed(PLANNER_ID, "Planner live"), listed(WORKER_ID, "Worker live")])
  );
});
afterEach(() => {
  states.mockRestore();
  setSystemTime();
});

/** A client whose reader is signed in, as each row's page holds. */
function readerClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  return client;
}

function onPage(node: ReactNode, client: QueryClient): ReactNode {
  return (
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={client}>{node}</QueryClientProvider>
    </MemoryRouter>
  );
}

function draw(node: ReactNode): HTMLElement {
  return render(onPage(node, readerClient())).container;
}

/**
 * `container`'s DOM once `settledWhen` holds, one element per line. React's ids count every id
 * the run has minted and the parser gives each block a random id, so each such value is numbered
 * by its first appearance.
 */
async function settledDom(container: HTMLElement, settledWhen: () => boolean): Promise<string> {
  await waitFor(() => expect(settledWhen()).toBe(true));
  const minted = new Map<string, string>();
  return container.innerHTML
    .replace(
      /_r_[0-9a-z]+_|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/g,
      (id) => {
        const numbered = minted.get(id) ?? `«${minted.size + 1}»`;
        minted.set(id, numbered);
        return numbered;
      }
    )
    .replaceAll("><", ">\n<");
}

/** Whether every byline drawn of each of `ids` shows the state the registry read answered. */
function namesRead(container: HTMLElement, ids: Record<string, number>): () => boolean {
  return () =>
    Object.entries(ids).every(
      ([id, count]) =>
        container.querySelectorAll(
          `[data-agent-name="${id}"]:is([data-agent-state="running"], [data-agent-state="not-running"])`
        ).length === count
    );
}

/** Whether every Markdown body has drawn its formatted words. */
function formatted(container: HTMLElement): boolean {
  return container.querySelector("[data-markdown-pending], [data-markdown-source]") === null;
}

function openAsk(): Ask {
  return answeredAsk({ answer: null, author: PLANNER, state: "open" });
}

function answered(): Ask {
  return answeredAsk({ author: PLANNER });
}

test("a deleted post's line draws as main does outside the Inbox, on today's pages and the new issue page", async () => {
  const container = draw(
    <>
      <DeletedBody deleted={{ at: AT, by: PLANNER }} />
      <DeletedBody deleted={{ at: AT, by: { id: "carol", kind: "user" } }} />
      <PageWordsProvider words={PAGE_WORDS}>
        <DeletedBody
          actorName="Planner"
          deleted={{ at: AT, by: PLANNER }}
          marks={{ own: { "data-page-chrome": "" }, theirs: { "data-author-text": "" } }}
        />
      </PageWordsProvider>
    </>
  );
  const dom = await settledDom(container, namesRead(container, { [PLANNER_ID]: 1 }));
  expect(dom).toBe(MAIN_DOM.PostMarks);
});

test("a session's byline draws as main does outside the Inbox, on today's pages and the new issue page", async () => {
  const container = draw(
    <>
      <SessionAgentName
        className={undefined}
        inline={undefined}
        subject={{ actor: PLANNER }}
        variant={{}}
      />
      <p>
        Asked by{" "}
        <SessionAgentName className={undefined} inline subject={{ actor: PLANNER }} variant={{}} />
      </p>
      <SessionAgentName
        className={undefined}
        inline={undefined}
        subject={{ sessionId: WORKER_ID, storedTitle: "Worker" }}
        variant={{ kind: "static" }}
      />
      <PageWordsProvider words={PAGE_WORDS}>
        <SessionAgentName className={undefined} inline subject={{ actor: PLANNER }} variant={{}} />
        <SessionAgentName
          className={undefined}
          inline={undefined}
          subject={{ actor: { id: GONE_ID, kind: "session", owner: "alice" } }}
          variant={{}}
        />
      </PageWordsProvider>
    </>
  );
  const dom = await settledDom(
    container,
    namesRead(container, { [GONE_ID]: 1, [PLANNER_ID]: 3, [WORKER_ID]: 1 })
  );
  expect(dom).toBe(MAIN_DOM.SessionName);
});

test("an agent's name draws as main does outside the Inbox, from a session's actor and from an agent's bare session id", async () => {
  const container = draw(
    <>
      <AgentName actor={PLANNER} />
      <p>
        Asked by <AgentName actor={PLANNER} inline />
      </p>
      <AgentName sessionId={WORKER_ID} storedTitle="Worker" />
    </>
  );
  const dom = await settledDom(
    container,
    namesRead(container, { [PLANNER_ID]: 2, [WORKER_ID]: 1 })
  );
  expect(dom).toBe(MAIN_DOM.AgentName);
});

test("a post's body draws as main does outside the Inbox, its Markdown and its deleted line", async () => {
  const container = draw(
    <>
      <PostBody
        deleted={null}
        markdown={"**Ship** it once `make test` passes.\n\n- one\n- two"}
        surface="conversation-message"
        taskComments={WHOLE_TEXT}
        wholeText
      />
      <PostBody
        deleted={{ at: AT, by: PLANNER }}
        markdown=""
        surface="conversation-message"
        taskComments={WHOLE_TEXT}
        wholeText
      />
    </>
  );
  const named = namesRead(container, { [PLANNER_ID]: 1 });
  const dom = await settledDom(
    container,
    () => formatted(container) && container.querySelector("strong") !== null && named()
  );
  expect(dom).toBe(MAIN_DOM.PostBody);
});

test("an ask's body draws as main does outside the Inbox, open and answered", async () => {
  const container = draw(
    <>
      <Body ask={openAsk()} />
      <Body ask={answered()} />
    </>
  );
  const named = namesRead(container, { [PLANNER_ID]: 2 });
  const dom = await settledDom(container, () => formatted(container) && named());
  expect(dom).toBe(MAIN_DOM.AskBody);
});

test("an ask's header draws as main does outside the Inbox, on an open card, in a decision block and on an answered record", async () => {
  const container = draw(
    <>
      <AskHeader ask={openAsk()} place="card" />
      <AskHeader ask={openAsk()} inBlock place="block" />
      <AskHeader ask={answered()} place="answered" />
    </>
  );
  const dom = await settledDom(container, namesRead(container, { [PLANNER_ID]: 3 }));
  expect(dom).toBe(MAIN_DOM.AskHeader);
});

test("a closed ask's record draws as main does outside the Inbox, answered and resolved", async () => {
  const resolved = answeredAsk({
    answer: null,
    author: PLANNER,
    resolution: {
      actor: { id: "carol", kind: "user" },
      at: AT,
      kind: "resolved",
      reason: "No longer needed.",
    },
    state: "resolved",
  });
  const container = draw(
    <>
      <AskCompletionCard artifactSlug={undefined} ask={answered()} edits={[]} />
      <AskCompletionCard artifactSlug={undefined} ask={resolved} edits={[]} />
    </>
  );
  const named = namesRead(container, { [PLANNER_ID]: 2 });
  const dom = await settledDom(container, () => formatted(container) && named());
  expect(dom).toBe(MAIN_DOM.AskCompletionCard);
});

test("an ask's option rows draw as main does outside the Inbox, to choose and as recorded", async () => {
  const container = draw(
    <>
      <AskChoiceRow
        checked={false}
        multiple={false}
        name="ask-1"
        onChange={() => {}}
        option={{ description: "Once `make test` passes.", label: "Ship" }}
        renderText={markdownText}
      />
      <AskChoiceRow
        checked
        multiple={false}
        name="ask-1"
        onChange={() => {}}
        option={{ label: "Hold" }}
        renderText={markdownText}
      />
      <ul>
        <AskRecordRow option={{ label: "**Ship**" }} renderText={markdownText} selected />
        <AskRecordRow option={{ label: "Hold" }} renderText={markdownText} selected={false} />
      </ul>
    </>
  );
  const dom = await settledDom(
    container,
    () => formatted(container) && container.querySelector("strong") !== null
  );
  expect(dom).toBe(MAIN_DOM.AskOptionRow);
});

test("the composer draws as main does outside the Inbox, idle and with a drafted reply", async () => {
  const user = userEvent.setup();
  const idle = draw(
    <MentionComposer
      box="conversation-composer"
      onClose={() => {}}
      onSent={() => {}}
      owner={{ issueKey: "CORE-1", kind: "issue" }}
    />
  );
  const idleDom = await settledDom(idle, () => within(idle).queryByLabelText("Comment") !== null);
  expect(idleDom).toBe(MAIN_DOM.MentionComposerIdle);
  cleanup();
  const reply = draw(
    <MentionComposer
      box="conversation-composer"
      onClose={() => {}}
      onSent={() => {}}
      owner={{ issueKey: "CORE-1", kind: "issue" }}
      replyTo={{
        actor: { id: "carol", kind: "user" },
        excerpt: "Status?",
        id: "message-9",
        parentKind: "message",
      }}
    />
  );
  const field = within(reply).getByLabelText<HTMLTextAreaElement>("Comment");
  await user.click(field);
  await user.paste("Status please");
  // The composer reads the draft's parties once the draft has rested (`useSettled`), a wait the
  // picker's settle outlasts.
  await settleRefPickerSearch();
  const replyDom = await settledDom(reply, () => field.value === "Status please");
  expect(replyDom).toBe(MAIN_DOM.MentionComposerReply);
});

test("an ask's thread draws as main does outside the Inbox, its replies and its open fold over the earlier one", async () => {
  const user = userEvent.setup();
  const ask = answered();
  const replies = (
    [
      ["comment-1", { id: "carol", kind: "user" }, "Holding for now.", "09:30", null],
      ["comment-2", PLANNER, "Ship it **today**.", "10:30", null],
      [
        "comment-3",
        { id: WORKER_ID, kind: "session" },
        "Shipped.",
        "11:30",
        "2026-10-12T11:45:00Z",
      ],
    ] as const
  ).map(
    ([id, author, body, at, editedAt]): Comment => ({
      ...commentDeliveryFields(),
      anchor: null,
      ask_id: ask.id,
      author,
      body,
      created_at: `2026-10-12T${at}:00Z`,
      edited_at: editedAt,
      id,
      issue_key: "CORE-1",
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: null,
    })
  );
  const container = draw(
    <AskThread
      ask={ask}
      order="oldest"
      showComposer={false}
      thread={{ data: { ...thread(ask), replies }, dataUpdatedAt: 1 } as unknown as AskThreadQuery}
    />
  );
  await user.click(within(container).getByRole("button", { name: /^Show 1 earlier repl/ }));
  const named = namesRead(container, { [PLANNER_ID]: 1, [WORKER_ID]: 1 });
  const dom = await settledDom(
    container,
    () => formatted(container) && container.querySelector("strong") !== null && named()
  );
  expect(dom).toBe(MAIN_DOM.AskThread);
});

// A diagram can stay owed for as long as its worker draws, so the body as it waits is a settled
// DOM too.
test("a body's diagram still to be drawn draws as main does outside the Inbox", async () => {
  const pageWorker = globalThis.Worker;
  globalThis.Worker = AddOnWorker as unknown as typeof Worker;
  addOnAnswers.colours = new Promise(() => {});
  addOnAnswers.drawings = new Promise(() => {});
  resetCodeHighlighting();
  resetMermaidDiagrams();
  try {
    const container = draw(
      <MarkdownBody
        markdown={"```mermaid\nsequenceDiagram\n  Alice->>Bob: Owed\n```"}
        taskComments={WHOLE_TEXT}
      />
    );
    const dom = await settledDom(
      container,
      () => formatted(container) && container.querySelector("pre") !== null
    );
    expect(dom).toBe(MAIN_DOM.MermaidOwed);
  } finally {
    resetCodeHighlighting();
    resetMermaidDiagrams();
    addOnAnswers.colours = Promise.resolve();
    addOnAnswers.drawings = Promise.resolve();
    globalThis.Worker = pageWorker;
  }
});

const SNIPPET_LINK = "https://github.com/acme/widgets/blob/main/notes.txt#L1-L2";

// The reconciler keeps a drawn figure whose source a preserving repaint leaves unchanged, so the
// snippet pass meets a figure already standing.
test("a snippet's figure that a preserving repaint keeps is drawn again as main does outside the Inbox", async () => {
  const pageWorker = globalThis.Worker;
  globalThis.Worker = AddOnWorker as unknown as typeof Worker;
  addOnAnswers.colours = new Promise(() => {});
  resetCodeHighlighting();
  invalidateGitHubSnippets();
  const route = spyOn(api, "getGitHubSnippet").mockResolvedValue({
    metadata: { deadline: NOW + 86_400_000, repositoryId: "3130" },
    snippet: {
      commit: "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00",
      lines: ["one", "two"],
      path: "notes.txt",
    },
  });
  const body = (after: string) => (
    <MarkdownBody
      markdown={`[notes.txt](${SNIPPET_LINK})\n\n${after}`}
      preservePaintedNodes
      taskComments={WHOLE_TEXT}
    />
  );
  try {
    const client = readerClient();
    const view = render(onPage(body("Words after it."), client));
    const figure = () => view.container.querySelector("figure[data-github-snippet]");
    await waitFor(() => expect(figure()).not.toBeNull());
    const kept = figure();
    view.rerender(onPage(body("Words after it, edited."), client));
    const dom = await settledDom(
      view.container,
      () => formatted(view.container) && figure() !== null && figure() !== kept
    );
    expect(dom).toBe(MAIN_DOM.SnippetRepainted);
  } finally {
    route.mockRestore();
    invalidateGitHubSnippets();
    resetCodeHighlighting();
    addOnAnswers.colours = Promise.resolve();
    globalThis.Worker = pageWorker;
  }
});

/** The DOM `main` draws for each row's input, as `settledDom` reads it. */
const MAIN_DOM = {
  AgentName: `<span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="abcdef1234567890" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>
<a class="rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover" href="/agents/abcdef1234567890/live">Planner live</a> (for alice)</span>
<p>Asked by <span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="abcdef1234567890" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>
<a class="rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover dispatch-inline-link underline" href="/agents/abcdef1234567890/live">Planner live</a> (for alice)</span>
</p>
<span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="fedcba9876543210" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>
<a class="rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover" href="/agents/fedcba9876543210/live">Worker live</a>
</span>`,
  AskBody: `<div class="@container/ask-body" data-ask-answering="" data-ask-body="" tabindex="-1">
<div class="flex gap-x-2 [&amp;>[data-ask-bullet]]:mt-[calc((var(--copy-box)_-_1.5rem)/2)]">
<span aria-hidden="true" class="flex h-6 w-[18px] shrink-0 items-center justify-center" data-ask-bullet="">
<i class="block size-[7px] rounded-full bg-page-question">
</i>
</span>
<div class="min-w-0 flex-1">
<div class="flex flex-wrap" data-ask-card-row="" data-ask-header="" data-ask-urgency="med" data-ask-state="open" data-ask-at="2026-10-08T00:00:00Z" data-ask-asker="Planner live (for alice)" data-ask-copy="dispatch://CORE-1/ask/ask-1">
<div class="min-w-0 text-xs leading-(--copy-box) relative grid basis-full grid-cols-[minmax(0,1fr)_auto] @min-[32rem]/ask-body:block shrink-0 whitespace-nowrap text-ink-muted" data-ask-card-end="" data-quote-skip="">
<span class="contents [clip-path:inset(-64px_-64px_-64px_-2px)] @max-[32rem]/ask-body:[clip-path:none] @min-[32rem]/ask-body:flow-root">
<span aria-hidden="true" class="invisible float-right ml-1 h-(--copy-box) items-center gap-x-1 hidden @min-[32rem]/ask-body:flex">
<span class="before:content-['·']">
</span>
<span class="px-1 font-medium before:content-[attr(data-label)]" data-label="Open">
</span>
<span class="w-(--copy-box)">
</span>
</span>
<span class="flex flex-wrap items-center gap-x-1 leading-6 mt-[calc((var(--copy-box)_-_1.5rem)/2)] col-start-1 row-start-1 self-start @min-[32rem]/ask-body:float-left @min-[32rem]/ask-body:mr-3 @min-[32rem]/ask-body:mb-[calc((var(--copy-box)_-_1.5rem)/2)]">
<span class="shrink-0 font-semibold text-page-question">question</span>
</span>
<span class="flex min-w-0 items-start col-span-full row-start-2 w-full max-w-none @min-[32rem]/ask-body:w-auto @min-[32rem]/ask-body:min-w-min  @min-[32rem]/ask-body:max-w-max @min-[32rem]/ask-body:grow @min-[32rem]/ask-body:basis-[min-content]" data-ask-card-asked="">
<span class="-ml-2 mr-1 w-1 shrink-0 text-center hidden @min-[32rem]/ask-body:inline">
<span aria-hidden="true" class="shrink-0">·</span>
</span>
<span class="flex min-w-0 grow gap-x-3 items-center  [clip-path:inset(-64px_-64px_-64px_-2px)]">
<span class="flex min-h-(--copy-box) items-center [&amp;>[data-agent-name]>button]:min-w-min [&amp;>[data-agent-name]>a]:shrink-0 [&amp;>[data-agent-name]>[data-agent-attribution]]:min-w-3 [&amp;>[data-agent-name]>[data-agent-attribution]]:line-clamp-1 [&amp;>[data-agent-name]>[data-agent-attribution]]:whitespace-pre-wrap max-w-max grow basis-[min-content] ">
<span class="min-w-0 [overflow-wrap:anywhere] flex min-h-(--copy-box) min-w-0 items-center whitespace-pre" data-agent-name="abcdef1234567890" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>
<button aria-expanded="false" aria-haspopup="dialog" class="flex min-w-0 items-center gap-1 text-ink-muted hover:text-ink-secondary" data-control="panel-trigger" type="button">
<span class="min-w-4 line-clamp-1 whitespace-normal text-start [overflow-wrap:anywhere] leading-6 my-[calc((var(--copy-box)_-_1.5rem)/2)] " data-ask-asker-name="" title="Planner live (for alice) · abcdef1234567890">Planner live</span>
<svg aria-hidden="true" class="h-4 w-4 shrink-0 transition-transform " fill="none" viewBox="0 0 16 16">
<path d="M4 6l4 4 4-4" stroke="currentColor" stroke-linecap="round" stroke-linejoin="round" stroke-width="1.5">
</path>
</svg>
</button>
<span data-agent-attribution=""> (for alice)</span>
<a aria-label="Open live conversation with Planner live (for alice)" class="ml-1 px-1 rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover" title="Open live conversation with Planner live (for alice)" href="/agents/abcdef1234567890/live">
<span aria-hidden="true">↗</span>
</a>
</span>
</span>
<span class="flex items-start shrink-0 whitespace-nowrap ">
<span class="-ml-2 mr-1 w-1 shrink-0 text-center ">
<span aria-hidden="true" class="shrink-0">·</span>
</span>
<time class="shrink-0" datetime="2026-10-08T00:00:00Z" title="${local("2026-10-08T00:00:00Z")}">
<span class="@max-[32rem]/ask-body:hidden" data-time-form="long">4 days ago</span>
<span class="hidden @max-[32rem]/ask-body:inline" data-time-form="short">4d ago</span>
</time>
<span class="ml-1 flex h-(--copy-box) shrink-0 items-center empty:hidden">
</span>
</span>
</span>
</span>
</span>
<span class="flex shrink-0 items-center gap-x-1 col-start-2 row-start-1 min-h-(--copy-box) @min-[32rem]/ask-body:absolute @min-[32rem]/ask-body:top-0 @min-[32rem]/ask-body:right-0 @min-[32rem]/ask-body:min-h-0">
<span aria-hidden="true" class="shrink-0">·</span>
<span class="inline-block shrink-0 rounded-full px-1 text-xs leading-5 font-medium bg-surface-muted text-ink-secondary" data-ask-state-label="">Open</span>
<span class="contents" data-copy-ref="">
<button aria-label="Copy reference dispatch://CORE-1/ask/ask-1" class="inline-flex min-h-11 items-center rounded-lg md:min-h-8 min-w-11 shrink-0 justify-center md:min-w-8 text-link hover:text-link-hover shrink-0" title="Copy reference dispatch://CORE-1/ask/ask-1" type="button">
<svg aria-hidden="true" class="size-4 shrink-0" fill="none" viewBox="0 0 20 20">
<rect height="10" rx="1" stroke="currentColor" stroke-width="1.5" width="8" x="7" y="7">
</rect>
<path d="M5 13H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h8a1 1 0 0 1 1 1v1" stroke="currentColor" stroke-width="1.5">
</path>
</svg>
</button>
</span>
</span>
<span aria-hidden="true" class="pointer-events-none invisible absolute inset-x-0 top-0 h-0 overflow-hidden">
<span class="hidden @min-[32rem]/ask-body:block @min-[32rem]/ask-body:mr-3">
</span>
<span aria-hidden="true" class="invisible grid w-max *:col-start-1 *:row-start-1" inert="">
<span class="ml-1 flex h-(--copy-box) shrink-0 items-center">
<span aria-hidden="true" class="invisible h-0 before:content-[attr(data-strip-size)] inline-flex shrink-0 items-center rounded-full border px-2 py-px text-xs leading-4 font-medium whitespace-nowrap" data-strip-size="Rewriting…">
</span>
</span>
<span class="ml-1 flex h-(--copy-box) shrink-0 items-center">
<button class="group inline-flex shrink-0 items-center justify-center outline-none" disabled="" tabindex="-1" type="button">
<span aria-hidden="true" class="invisible h-0 before:content-[attr(data-strip-size)] inline-flex shrink-0 items-center rounded-full border px-2 py-px text-xs leading-4 font-medium whitespace-nowrap" data-strip-size="Rewrite failed">
</span>
</button>
</span>
<span class="ml-1 flex h-(--copy-box) shrink-0 items-center">
<button class="group inline-flex shrink-0 items-center justify-center outline-none" disabled="" tabindex="-1" type="button">
<span aria-hidden="true" class="invisible h-0 before:content-[attr(data-strip-size)] inline-flex shrink-0 items-center rounded-full border px-2 py-px text-xs leading-4 font-medium whitespace-nowrap" data-strip-size="Rewritten">
</span>
</button>
</span>
<span class="ml-1 flex h-(--copy-box) shrink-0 items-center">
<button class="group inline-flex shrink-0 items-center justify-center outline-none" disabled="" tabindex="-1" type="button">
<span aria-hidden="true" class="invisible h-0 before:content-[attr(data-strip-size)] inline-flex shrink-0 items-center rounded-full border px-2 py-px text-xs leading-4 font-medium whitespace-nowrap" data-strip-size="Original">
</span>
</button>
</span>
</span>
</span>
</div>
<div class="text-xs whitespace-normal [overflow-wrap:anywhere] empty:hidden mt-1 basis-full" data-ask-copy-failure="">
</div>
<div class="min-w-0 basis-full text-[15px] leading-relaxed font-medium text-ink-primary [&amp;_p]:my-0 [&amp;_p+p]:mt-2 [&amp;_p:not(:first-child)]:text-sm [&amp;_p:not(:first-child)]:leading-6 [&amp;_p:not(:first-child)]:font-normal [&amp;_p:not(:first-child)]:text-ink-secondary" data-ask-card-words="" data-ask-question="">
<div class="dispatch-markdown prose prose-sm break-words max-w-none">
<p data-block-id="«1»">Which release path?</p>
</div>
</div>
</div>
<div class="contents" data-ask-turn-region="">
</div>
<form class="mt-3 space-y-3" data-ask-answer-form="ask-1">
<fieldset class="min-w-0 space-y-2">
<legend class="sr-only">Answer options</legend>
<label class="flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5 border-line cursor-pointer hover:border-accent-soft ">
<input class="mt-0.5 size-4 shrink-0" data-ask-option="" type="radio" name="ask-ask-1">
<span class="min-w-0">
<span class="font-medium text-ink-primary">
<span class="dispatch-markdown prose prose-sm break-words">Ship</span>
</span>
</span>
</label>
<label class="flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5 border-line cursor-pointer hover:border-accent-soft ">
<input class="mt-0.5 size-4 shrink-0" data-ask-option="" type="radio" name="ask-ask-1">
<span class="min-w-0">
<span class="font-medium text-ink-primary">
<span class="dispatch-markdown prose prose-sm break-words">Hold</span>
</span>
</span>
</label>
<label class="flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5 border-line cursor-pointer hover:border-accent-soft ">
<input class="mt-0.5 size-4 shrink-0" type="radio" name="ask-ask-1">
<span class="min-w-0">
<span class="font-medium text-ink-primary">
<span class="dispatch-markdown prose prose-sm break-words">Other</span>
</span>
</span>
</label>
</fieldset>
<div class="space-y-2">
<label class="block text-sm font-medium text-ink-secondary">
<textarea aria-label="Ask a question back" class="mt-1 block w-full rounded-lg border px-3 py-2 font-normal outline-none min-h-24 border-line-strong bg-surface-recessed focus:border-focus text-ink-primary font-normal field-sizing-content max-h-[50vh] touch-floor:min-h-[calc(2lh+1rem+2px)]!" placeholder="Ask a question back" rows="2" data-ask-answer="">
</textarea>
</label>
<div class="flex gap-2">
<div class="inline-flex">
<div class="relative inline-flex shrink-0 rounded-lg border shadow-xs border-line-strong bg-surface" data-control="split-button">
<button aria-describedby="«2»" aria-disabled="true" class="min-h-[42px] rounded-l-[7px] pr-3.5 pl-4 text-sm font-semibold refused:cursor-not-allowed refused:text-split-action-refused-ink" data-ask-action="" title="Write something first." type="submit">Ask back</button>
<span class="sr-only" id="«2»">Write something first.</span>
<span aria-hidden="true" class="w-px self-stretch bg-line-strong">
</span>
<button aria-expanded="false" aria-haspopup="menu" aria-label="More actions" class="min-h-[42px] flex items-center rounded-r-[7px] px-2.5 text-ink-secondary hover:bg-surface-muted" data-ask-menu-button="" title="More actions" type="button">
<svg aria-hidden="true" class="h-4 w-4 shrink-0 transition-transform " fill="none" viewBox="0 0 16 16">
<path d="M4 6l4 4 4-4" stroke="currentColor" stroke-linecap="round" stroke-linejoin="round" stroke-width="1.5">
</path>
</svg>
</button>
</div>
</div>
</div>
</div>
</form>
</div>
</div>
</div>
<article class="relative rounded-xl p-4 text-sm  border-callout-success-line bg-callout-success text-success-hover" data-ask-record="ask-1" data-testid="ask-ask-1">
<div data-ask-body="">
<div data-ask-header="" data-ask-urgency="med" data-ask-state="answered" data-ask-at="2026-10-08T00:00:00Z" data-ask-asker="Planner live (for alice)" data-ask-copy="dispatch://CORE-1/ask/ask-1">
<div class="font-medium text-ink-primary">
<div class="dispatch-markdown prose prose-sm break-words max-w-none">
<p data-block-id="«3»">Which release path?</p>
</div>
</div>
<ul aria-label="Options" class="mt-2 space-y-1">
<li class="flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5 border-line bg-callout-info" data-selected="true">
<span aria-label="Selected" class="font-semibold text-link" role="img">✓</span>
<span class="min-w-0">
<span class="font-medium text-ink-primary">
<span class="dispatch-markdown prose prose-sm break-words">Ship</span>
</span>
</span>
</li>
<li class="flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5 border-line " data-selected="false">
<span aria-hidden="true" class="w-3">
</span>
<span class="min-w-0">
<span class="font-medium text-ink-primary">
<span class="dispatch-markdown prose prose-sm break-words">Hold</span>
</span>
</span>
</li>
</ul>
<div class="mt-1">
<div class="dispatch-markdown prose prose-sm break-words max-w-none">
<p data-block-id="«4»">First note</p>
</div>
</div>
<div class="mt-2 flex items-start gap-x-1.5 text-xs text-success" data-ask-record-row="">
<span class="min-w-0 [&amp;>[data-ask-state-label]]:mr-1.5">
<span class="inline-block rounded-full px-2.5 py-1 text-xs font-medium bg-surface-muted text-ink-secondary" data-ask-state-label="">Answered</span>
<span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="abcdef1234567890" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>
<a class="rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover dispatch-inline-link underline" href="/agents/abcdef1234567890/live">Planner live</a> (for alice)</span>
<span class="[-webkit-nbsp-mode:normal]">&nbsp;·&nbsp;</span>Asked <time datetime="2026-10-08T00:00:00Z" title="${local("2026-10-08T00:00:00Z")}">4 days ago</time>
<span class="[-webkit-nbsp-mode:normal]">&nbsp;·&nbsp;</span>Answered by <span class="font-semibold" data-ask-answer-at="2026-10-08T01:00:00Z" data-ask-answer-result="ask-1" elementtiming="issue-answer-result">alice</span> <time datetime="2026-10-08T01:00:00Z" title="${local("2026-10-08T01:00:00Z")}">4 days ago</time>
</span>
<span class="contents" data-copy-ref="">
<button aria-label="Copy reference dispatch://CORE-1/ask/ask-1" class="inline-flex min-h-11 items-center rounded-lg md:min-h-8 min-w-11 shrink-0 justify-center md:min-w-8 text-link hover:text-link-hover shrink-0" title="Copy reference dispatch://CORE-1/ask/ask-1" type="button">
<svg aria-hidden="true" class="size-4 shrink-0" fill="none" viewBox="0 0 20 20">
<rect height="10" rx="1" stroke="currentColor" stroke-width="1.5" width="8" x="7" y="7">
</rect>
<path d="M5 13H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h8a1 1 0 0 1 1 1v1" stroke="currentColor" stroke-width="1.5">
</path>
</svg>
</button>
</span>
</div>
<div class="text-xs whitespace-normal [overflow-wrap:anywhere] empty:hidden mt-1" data-ask-copy-failure="">
</div>
</div>
<button class="mt-2 min-h-11 text-sm font-semibold underline text-ink-primary" data-ask-change-answer="" type="button">Change answer</button>
</div>
</article>`,
  AskCompletionCard: `<article class="relative rounded-xl p-4 text-sm  border-callout-success-line bg-callout-success text-success-hover" data-ask-record="ask-1" data-testid="ask-ask-1">
<div data-ask-body="">
<div data-ask-header="" data-ask-urgency="med" data-ask-state="answered" data-ask-at="2026-10-08T00:00:00Z" data-ask-asker="Planner live (for alice)" data-ask-copy="dispatch://CORE-1/ask/ask-1">
<div class="font-medium text-ink-primary">
<div class="dispatch-markdown prose prose-sm break-words max-w-none">
<p data-block-id="«1»">Which release path?</p>
</div>
</div>
<ul aria-label="Options" class="mt-2 space-y-1">
<li class="flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5 border-line bg-callout-info" data-selected="true">
<span aria-label="Selected" class="font-semibold text-link" role="img">✓</span>
<span class="min-w-0">
<span class="font-medium text-ink-primary">
<span class="dispatch-markdown prose prose-sm break-words">Ship</span>
</span>
</span>
</li>
<li class="flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5 border-line " data-selected="false">
<span aria-hidden="true" class="w-3">
</span>
<span class="min-w-0">
<span class="font-medium text-ink-primary">
<span class="dispatch-markdown prose prose-sm break-words">Hold</span>
</span>
</span>
</li>
</ul>
<div class="mt-1">
<div class="dispatch-markdown prose prose-sm break-words max-w-none">
<p data-block-id="«2»">First note</p>
</div>
</div>
<div class="mt-2 flex items-start gap-x-1.5 text-xs text-success" data-ask-record-row="">
<span class="min-w-0 [&amp;>[data-ask-state-label]]:mr-1.5">
<span class="inline-block rounded-full px-2.5 py-1 text-xs font-medium bg-surface-muted text-ink-secondary" data-ask-state-label="">Answered</span>
<span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="abcdef1234567890" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>
<a class="rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover dispatch-inline-link underline" href="/agents/abcdef1234567890/live">Planner live</a> (for alice)</span>
<span class="[-webkit-nbsp-mode:normal]">&nbsp;·&nbsp;</span>Asked <time datetime="2026-10-08T00:00:00Z" title="${local("2026-10-08T00:00:00Z")}">4 days ago</time>
<span class="[-webkit-nbsp-mode:normal]">&nbsp;·&nbsp;</span>Answered by <span class="font-semibold" data-ask-answer-at="2026-10-08T01:00:00Z" data-ask-answer-result="ask-1" elementtiming="issue-answer-result">alice</span> <time datetime="2026-10-08T01:00:00Z" title="${local("2026-10-08T01:00:00Z")}">4 days ago</time>
</span>
<span class="contents" data-copy-ref="">
<button aria-label="Copy reference dispatch://CORE-1/ask/ask-1" class="inline-flex min-h-11 items-center rounded-lg md:min-h-8 min-w-11 shrink-0 justify-center md:min-w-8 text-link hover:text-link-hover shrink-0" title="Copy reference dispatch://CORE-1/ask/ask-1" type="button">
<svg aria-hidden="true" class="size-4 shrink-0" fill="none" viewBox="0 0 20 20">
<rect height="10" rx="1" stroke="currentColor" stroke-width="1.5" width="8" x="7" y="7">
</rect>
<path d="M5 13H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h8a1 1 0 0 1 1 1v1" stroke="currentColor" stroke-width="1.5">
</path>
</svg>
</button>
</span>
</div>
<div class="text-xs whitespace-normal [overflow-wrap:anywhere] empty:hidden mt-1" data-ask-copy-failure="">
</div>
</div>
</div>
</article>
<article class="relative rounded-xl p-4 text-sm  border-line bg-surface" data-ask-record="ask-1" data-testid="ask-ask-1">
<div data-ask-body="">
<div data-ask-header="" data-ask-urgency="med" data-ask-state="resolved" data-ask-at="2026-10-08T00:00:00Z" data-ask-asker="Planner live (for alice)" data-ask-copy="dispatch://CORE-1/ask/ask-1">
<div class="font-medium text-ink-primary">
<div class="dispatch-markdown prose prose-sm break-words max-w-none">
<p data-block-id="«3»">Which release path?</p>
</div>
</div>
<ul aria-label="Options" class="mt-2 space-y-1">
<li class="flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5 border-line " data-selected="false">
<span aria-hidden="true" class="w-3">
</span>
<span class="min-w-0">
<span class="font-medium text-ink-primary">
<span class="dispatch-markdown prose prose-sm break-words">Ship</span>
</span>
</span>
</li>
<li class="flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5 border-line " data-selected="false">
<span aria-hidden="true" class="w-3">
</span>
<span class="min-w-0">
<span class="font-medium text-ink-primary">
<span class="dispatch-markdown prose prose-sm break-words">Hold</span>
</span>
</span>
</li>
</ul>
<div class="mt-2 flex items-start gap-x-1.5 text-xs text-ink-muted" data-ask-record-row="">
<span class="min-w-0 [&amp;>[data-ask-state-label]]:mr-1.5">
<span class="inline-block rounded-full px-2.5 py-1 text-xs font-medium bg-surface-muted text-ink-secondary" data-ask-state-label="" data-testid="ask-resolution-badge">Resolved</span>
<span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="abcdef1234567890" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>
<a class="rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover dispatch-inline-link underline" href="/agents/abcdef1234567890/live">Planner live</a> (for alice)</span>
<span class="[-webkit-nbsp-mode:normal]">&nbsp;·&nbsp;</span>Asked <time datetime="2026-10-08T00:00:00Z" title="${local("2026-10-08T00:00:00Z")}">4 days ago</time>
<span class="[-webkit-nbsp-mode:normal]">&nbsp;·&nbsp;</span>Resolved by carol - <span class="dispatch-markdown prose prose-sm break-words">No longer needed.</span>
</span>
<span class="contents" data-copy-ref="">
<button aria-label="Copy reference dispatch://CORE-1/ask/ask-1" class="inline-flex min-h-11 items-center rounded-lg md:min-h-8 min-w-11 shrink-0 justify-center md:min-w-8 text-link hover:text-link-hover shrink-0" title="Copy reference dispatch://CORE-1/ask/ask-1" type="button">
<svg aria-hidden="true" class="size-4 shrink-0" fill="none" viewBox="0 0 20 20">
<rect height="10" rx="1" stroke="currentColor" stroke-width="1.5" width="8" x="7" y="7">
</rect>
<path d="M5 13H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h8a1 1 0 0 1 1 1v1" stroke="currentColor" stroke-width="1.5">
</path>
</svg>
</button>
</span>
</div>
<div class="text-xs whitespace-normal [overflow-wrap:anywhere] empty:hidden mt-1" data-ask-copy-failure="">
</div>
</div>
</div>
</article>`,
  AskHeader: `<div class="flex flex-wrap" data-ask-card-row="" data-ask-header="" data-ask-urgency="med" data-ask-state="open" data-ask-at="2026-10-08T00:00:00Z" data-ask-asker="Planner live (for alice)" data-ask-copy="dispatch://CORE-1/ask/ask-1">
<div class="min-w-0 text-xs leading-(--copy-box) relative grid basis-full grid-cols-[minmax(0,1fr)_auto] items-start gap-x-1 @min-[32rem]/ask-body:flex shrink-0 whitespace-nowrap text-ink-muted" data-ask-card-end="" data-quote-skip="">
<span class="contents [clip-path:inset(-64px_-64px_-64px_-2px)] @max-[32rem]/ask-body:[clip-path:none] @min-[32rem]/ask-body:flex @min-[32rem]/ask-body:min-w-0 @min-[32rem]/ask-body:flex-wrap @min-[32rem]/ask-body:items-start @min-[32rem]/ask-body:gap-x-3">
<span class="flex min-w-0 items-start col-span-full row-start-2 w-full max-w-none @min-[32rem]/ask-body:w-auto  @min-[32rem]/ask-body:max-w-max @min-[32rem]/ask-body:grow @min-[32rem]/ask-body:basis-[min-content]" data-ask-card-asked="">
<span class="flex min-w-0 grow gap-x-3 items-center  [clip-path:inset(-64px_-64px_-64px_-2px)]">
<span class="min-w-4 line-clamp-1 whitespace-normal text-start [overflow-wrap:anywhere] leading-6 my-[calc((var(--copy-box)_-_1.5rem)/2)] max-w-max grow basis-[min-content] @min-[32rem]/ask-body:grow-0 @min-[32rem]/ask-body:basis-auto" data-ask-asker-name="" title="Planner live (for alice) · abcdef1234567890">
<span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="abcdef1234567890" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>
<a class="rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover" href="/agents/abcdef1234567890/live">Planner live</a> (for alice)</span>
</span>
<span class="flex items-start shrink-0 whitespace-nowrap ">
<span class="-ml-2 mr-1 w-1 shrink-0 text-center ">
<span aria-hidden="true" class="shrink-0">·</span>
</span>
<time class="shrink-0" datetime="2026-10-08T00:00:00Z" title="${local("2026-10-08T00:00:00Z")}">
<span class="@max-[32rem]/ask-body:hidden" data-time-form="long">4 days ago</span>
<span class="hidden @max-[32rem]/ask-body:inline" data-time-form="short">4d ago</span>
</time>
</span>
</span>
</span>
</span>
<span class="flex shrink-0 items-center gap-x-1 ml-auto col-start-2 row-start-1 min-h-(--copy-box) @min-[32rem]/ask-body:min-h-0">
<span class="hidden @min-[32rem]/ask-body:contents">
<span aria-hidden="true" class="shrink-0">·</span>
</span>
<span class="inline-block shrink-0 rounded-full px-1 text-xs leading-5 font-medium bg-surface-muted text-ink-secondary" data-ask-state-label="">Open</span>
<span class="contents" data-copy-ref="">
<button aria-label="Copy reference dispatch://CORE-1/ask/ask-1" class="inline-flex min-h-11 items-center rounded-lg md:min-h-8 min-w-11 shrink-0 justify-center md:min-w-8 text-link hover:text-link-hover shrink-0" title="Copy reference dispatch://CORE-1/ask/ask-1" type="button">
<svg aria-hidden="true" class="size-4 shrink-0" fill="none" viewBox="0 0 20 20">
<rect height="10" rx="1" stroke="currentColor" stroke-width="1.5" width="8" x="7" y="7">
</rect>
<path d="M5 13H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h8a1 1 0 0 1 1 1v1" stroke="currentColor" stroke-width="1.5">
</path>
</svg>
</button>
</span>
</span>
</div>
<div class="text-xs whitespace-normal [overflow-wrap:anywhere] empty:hidden mt-1 basis-full" data-ask-copy-failure="">
</div>
</div>
<header class="@container mb-3 flex flex-wrap items-baseline gap-x-2 gap-y-1 text-sm text-ink-muted-strong" data-ask-header="" data-ask-urgency="med" data-ask-state="open" data-ask-at="2026-10-08T00:00:00Z" data-ask-asker="Planner live (for alice)" data-ask-copy="dispatch://CORE-1/ask/ask-1">
<span class="flex min-w-0 items-center gap-x-2 whitespace-nowrap @max-ask-block-line:contents">
<span class="flex min-w-0 items-baseline gap-x-2 @max-ask-block-line:contents">
<span class="flex shrink-0 items-baseline gap-x-2 @max-ask-block-line:flex-1 @max-ask-block-line:flex-wrap @max-ask-block-line:gap-y-1 @max-ask-block-line:self-center">
<span class="inline-block rounded-full px-2.5 py-1 text-xs font-medium bg-surface-muted text-ink-secondary" data-ask-state-label="">Open</span>
</span>
<span class="flex min-w-0 items-baseline gap-x-2 @max-ask-block-line:order-1 @max-ask-block-line:basis-full" data-dispatch-ask-asked="">
<span class="truncate min-w-0" title="Planner live (for alice) · abcdef1234567890">Asked by <span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="abcdef1234567890" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>
<a class="rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover dispatch-inline-link underline" href="/agents/abcdef1234567890/live">Planner live</a> (for alice)</span>
</span>
<span aria-hidden="true" class="shrink-0">·</span>
<span class="shrink-0">
<time datetime="2026-10-08T00:00:00Z" title="${local("2026-10-08T00:00:00Z")}">4 days ago</time>
</span>
</span>
</span>
<span class="contents" data-copy-ref="">
<button aria-label="Copy reference dispatch://CORE-1/ask/ask-1" class="inline-flex min-h-11 items-center rounded-lg md:min-h-8 min-w-11 shrink-0 justify-center md:min-w-8 text-link hover:text-link-hover @max-ask-block-line:self-start" title="Copy reference dispatch://CORE-1/ask/ask-1" type="button">
<svg aria-hidden="true" class="size-4 shrink-0" fill="none" viewBox="0 0 20 20">
<rect height="10" rx="1" stroke="currentColor" stroke-width="1.5" width="8" x="7" y="7">
</rect>
<path d="M5 13H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h8a1 1 0 0 1 1 1v1" stroke="currentColor" stroke-width="1.5">
</path>
</svg>
</button>
</span>
</span>
<div class="text-xs whitespace-normal [overflow-wrap:anywhere] empty:hidden basis-full order-last" data-ask-copy-failure="">
</div>
</header>
<div data-ask-header="" data-ask-urgency="med" data-ask-state="answered" data-ask-at="2026-10-08T00:00:00Z" data-ask-asker="Planner live (for alice)" data-ask-copy="dispatch://CORE-1/ask/ask-1">
<div class="mt-2 flex items-start gap-x-1.5 text-xs text-ink-muted" data-ask-record-row="">
<span class="min-w-0 [&amp;>[data-ask-state-label]]:mr-1.5">
<span class="inline-block rounded-full px-2.5 py-1 text-xs font-medium bg-surface-muted text-ink-secondary" data-ask-state-label="">Answered</span>
<span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="abcdef1234567890" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>
<a class="rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover dispatch-inline-link underline" href="/agents/abcdef1234567890/live">Planner live</a> (for alice)</span>
<span class="[-webkit-nbsp-mode:normal]">&nbsp;·&nbsp;</span>Asked <time datetime="2026-10-08T00:00:00Z" title="${local("2026-10-08T00:00:00Z")}">4 days ago</time>
</span>
<span class="contents" data-copy-ref="">
<button aria-label="Copy reference dispatch://CORE-1/ask/ask-1" class="inline-flex min-h-11 items-center rounded-lg md:min-h-8 min-w-11 shrink-0 justify-center md:min-w-8 text-link hover:text-link-hover shrink-0" title="Copy reference dispatch://CORE-1/ask/ask-1" type="button">
<svg aria-hidden="true" class="size-4 shrink-0" fill="none" viewBox="0 0 20 20">
<rect height="10" rx="1" stroke="currentColor" stroke-width="1.5" width="8" x="7" y="7">
</rect>
<path d="M5 13H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h8a1 1 0 0 1 1 1v1" stroke="currentColor" stroke-width="1.5">
</path>
</svg>
</button>
</span>
</div>
<div class="text-xs whitespace-normal [overflow-wrap:anywhere] empty:hidden mt-1" data-ask-copy-failure="">
</div>
</div>`,
  AskOptionRow: `<label class="flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5 border-line cursor-pointer hover:border-accent-soft ">
<input class="mt-0.5 size-4 shrink-0" type="radio" name="ask-1">
<span class="min-w-0">
<span class="font-medium text-ink-primary">
<span class="dispatch-markdown prose prose-sm break-words">Ship</span>
</span>
<span class="mt-0.5 block text-sm text-ink-muted-strong">
<span class="dispatch-markdown prose prose-sm break-words">Once <code>make test</code> passes.</span>
</span>
</span>
</label>
<label class="flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5 border-line cursor-pointer bg-callout-info ">
<input class="mt-0.5 size-4 shrink-0" type="radio" checked="" name="ask-1">
<span class="min-w-0">
<span class="font-medium text-ink-primary">
<span class="dispatch-markdown prose prose-sm break-words">Hold</span>
</span>
</span>
</label>
<ul>
<li class="flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5 border-line bg-callout-info" data-selected="true">
<span aria-label="Selected" class="font-semibold text-link" role="img">✓</span>
<span class="min-w-0">
<span class="font-medium text-ink-primary">
<span class="dispatch-markdown prose prose-sm break-words">
<strong>Ship</strong>
</span>
</span>
</span>
</li>
<li class="flex min-h-11 items-start gap-3 rounded-lg border px-3 py-3 text-sm leading-5 border-line " data-selected="false">
<span aria-hidden="true" class="w-3">
</span>
<span class="min-w-0">
<span class="font-medium text-ink-primary">
<span class="dispatch-markdown prose prose-sm break-words">Hold</span>
</span>
</span>
</li>
</ul>`,
  AskThread: `<section aria-label="Replies" class="mt-4 space-y-3 border-t pt-4 border-line" data-ask-thread="" data-testid="thread-ask-1">
<button aria-controls="«1»" aria-expanded="true" class="min-h-11 text-sm font-medium text-link hover:text-link-hover" type="button">Show fewer replies</button>
<ul class="space-y-2" id="«1»">
<li class="rounded-lg p-2 text-sm bg-surface-muted" data-reply="">
<div class="text-ink-primary">
<div class="dispatch-markdown prose prose-sm break-words max-w-none">
<p data-block-id="«2»">Holding for now.</p>
</div>
</div>
<p class="mt-1 flex flex-wrap items-center gap-x-1.5 text-xs text-ink-muted-strong">
<span>carol · <time datetime="2026-10-12T09:30:00Z" title="${local("2026-10-12T09:30:00Z")}">2 hours ago</time>
</span>
<span class="contents" data-copy-ref="">
<button aria-label="Copy reference dispatch://CORE-1/comment/comment-1" class="inline-flex min-h-11 items-center rounded-lg md:min-h-8 min-w-11 shrink-0 justify-center md:min-w-8 text-link hover:text-link-hover " title="Copy reference dispatch://CORE-1/comment/comment-1" type="button">
<svg aria-hidden="true" class="size-4 shrink-0" fill="none" viewBox="0 0 20 20">
<rect height="10" rx="1" stroke="currentColor" stroke-width="1.5" width="8" x="7" y="7">
</rect>
<path d="M5 13H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h8a1 1 0 0 1 1 1v1" stroke="currentColor" stroke-width="1.5">
</path>
</svg>
</button>
</span>
</p>
</li>
</ul>
<ul class="space-y-2">
<li class="rounded-lg p-2 text-sm bg-surface-muted" data-reply="">
<div class="text-ink-primary">
<div class="dispatch-markdown prose prose-sm break-words max-w-none">
<p data-block-id="«3»">Ship it <strong>today</strong>.</p>
</div>
</div>
<p class="mt-1 flex flex-wrap items-center gap-x-1.5 text-xs text-ink-muted-strong">
<span>
<span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="abcdef1234567890" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>
<a class="rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover dispatch-inline-link underline" href="/agents/abcdef1234567890/live">Planner live</a> (for alice)</span> · <time datetime="2026-10-12T10:30:00Z" title="${local("2026-10-12T10:30:00Z")}">1 hour ago</time>
</span>
<span class="contents" data-copy-ref="">
<button aria-label="Copy reference dispatch://CORE-1/comment/comment-2" class="inline-flex min-h-11 items-center rounded-lg md:min-h-8 min-w-11 shrink-0 justify-center md:min-w-8 text-link hover:text-link-hover " title="Copy reference dispatch://CORE-1/comment/comment-2" type="button">
<svg aria-hidden="true" class="size-4 shrink-0" fill="none" viewBox="0 0 20 20">
<rect height="10" rx="1" stroke="currentColor" stroke-width="1.5" width="8" x="7" y="7">
</rect>
<path d="M5 13H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h8a1 1 0 0 1 1 1v1" stroke="currentColor" stroke-width="1.5">
</path>
</svg>
</button>
</span>
</p>
</li>
<li class="rounded-lg p-2 text-sm bg-surface-muted" data-reply="">
<div class="text-ink-primary">
<div class="dispatch-markdown prose prose-sm break-words max-w-none">
<p data-block-id="«4»">Shipped.</p>
</div>
</div>
<p class="mt-1 flex flex-wrap items-center gap-x-1.5 text-xs text-ink-muted-strong">
<span>
<span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="fedcba9876543210" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>
<a class="rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover dispatch-inline-link underline" href="/agents/fedcba9876543210/live">Worker live</a>
</span> · <time datetime="2026-10-12T11:30:00Z" title="${local("2026-10-12T11:30:00Z")}">30 minutes ago</time> · edited</span>
<span class="contents" data-copy-ref="">
<button aria-label="Copy reference dispatch://CORE-1/comment/comment-3" class="inline-flex min-h-11 items-center rounded-lg md:min-h-8 min-w-11 shrink-0 justify-center md:min-w-8 text-link hover:text-link-hover " title="Copy reference dispatch://CORE-1/comment/comment-3" type="button">
<svg aria-hidden="true" class="size-4 shrink-0" fill="none" viewBox="0 0 20 20">
<rect height="10" rx="1" stroke="currentColor" stroke-width="1.5" width="8" x="7" y="7">
</rect>
<path d="M5 13H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h8a1 1 0 0 1 1 1v1" stroke="currentColor" stroke-width="1.5">
</path>
</svg>
</button>
</span>
</p>
</li>
</ul>
</section>`,
  MentionComposerIdle: `<form aria-label="Comment composer" class="space-y-3 rounded-xl border p-3 border-callout-info-line bg-callout-info">
<fieldset class="min-w-0 space-y-3 border-0 p-0">
<label class="block text-sm font-medium text-ink-secondary">Comment<textarea aria-label="Comment" class="mt-1 block w-full rounded-lg border px-3 py-2 font-normal outline-none min-h-24 border-line-strong bg-surface-recessed focus:border-focus text-ink-primary " rows="1">
</textarea>
</label>
<button aria-describedby="«1»" aria-disabled="true" class="rounded-lg px-3 py-2 text-sm font-semibold bg-primary text-on-accent not-refused:hover:bg-primary-hover refused:cursor-not-allowed refused:bg-line-strong refused:text-ink-secondary " title="Type a comment first." type="submit" data-dd-action-name="Issue comment" data-timing-submit="">Send</button>
<p class="min-h-[1lh] text-xs text-ink-muted-strong" id="«1»">Type a comment first.</p>
</fieldset>
</form>`,
  MentionComposerReply: `<form aria-label="Comment composer" class="space-y-3 rounded-xl border p-3 border-callout-info-line bg-callout-info">
<fieldset class="min-w-0 space-y-3 border-0 p-0">
<div class="flex items-center gap-1">
<span class="flex min-w-0 max-w-full items-center border-l-2 pl-2 text-xs border-line-strong text-ink-muted gap-1 min-w-0 flex-1">
<span class="min-w-0 truncate">Replying to carol</span>
</span>
<button aria-label="Cancel reply" class="inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg text-lg leading-none refused:cursor-not-allowed refused:opacity-50 md:min-h-8 md:min-w-8 text-ink-muted-strong" type="button">×</button>
</div>
<label class="block text-sm font-medium text-ink-secondary">Comment<textarea aria-label="Comment" class="mt-1 block w-full rounded-lg border px-3 py-2 font-normal outline-none min-h-24 border-line-strong bg-surface-recessed focus:border-focus text-ink-primary " rows="1">Status please</textarea>
</label>
<button class="rounded-lg px-3 py-2 text-sm font-semibold bg-primary text-on-accent not-refused:hover:bg-primary-hover refused:cursor-not-allowed refused:bg-line-strong refused:text-ink-secondary " type="submit">Send</button>
<p class="min-h-[1lh] text-xs text-ink-muted-strong" id="«1»">
</p>
</fieldset>
</form>`,
  MermaidOwed: `<div class="dispatch-markdown prose prose-sm break-words max-w-none">
<pre data-language="mermaid" data-block-id="«1»">
<code>sequenceDiagram
  Alice-&gt;&gt;Bob: Owed</code>
</pre>
</div>`,
  PostBody: `<div class="dispatch-markdown prose prose-sm break-words max-w-none">
<p data-block-id="«1»">
<strong>Ship</strong> it once <code>make test</code> passes.</p>
<ul data-spread="false" data-block-id="«2»">
<li data-label="•" data-list-type="bullet" data-spread="false" data-block-id="«3»">one</li>
<li data-label="•" data-list-type="bullet" data-spread="false" data-block-id="«4»">two</li>
</ul>
</div>
<span class="italic text-ink-muted " data-post-deleted="">Deleted by <span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="abcdef1234567890" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>Planner live (for alice)</span> · <time datetime="2026-10-12T09:00:00Z" title="${local("2026-10-12T09:00:00Z")}">3 hours ago</time>
</span>`,
  PostMarks: `<span class="italic text-ink-muted " data-post-deleted="">Deleted by <span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="abcdef1234567890" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>Planner live (for alice)</span> · <time datetime="2026-10-12T09:00:00Z" title="${local("2026-10-12T09:00:00Z")}">3 hours ago</time>
</span>
<span class="italic text-ink-muted " data-post-deleted="">Deleted by carol · <time datetime="2026-10-12T09:00:00Z" title="${local("2026-10-12T09:00:00Z")}">3 hours ago</time>
</span>
<span class="italic text-ink-muted " data-post-deleted="" data-page-chrome="">Deleted by <span data-author-text="">Planner</span> · <span data-author-text="">
<time class="max-w-full [overflow-wrap:anywhere]" datetime="2026-10-12T09:00:00Z" data-author-text="">3 hours ago</time>
</span>
</span>`,
  SessionName: `<span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="abcdef1234567890" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>
<a class="rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover" href="/agents/abcdef1234567890/live">Planner live</a> (for alice)</span>
<p>Asked by <span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="abcdef1234567890" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>
<a class="rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-link hover:text-link-hover dispatch-inline-link underline" href="/agents/abcdef1234567890/live">Planner live</a> (for alice)</span>
</p>
<span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="fedcba9876543210" data-agent-state="running">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-dot-success" role="img" title="Running">
</span>Worker live</span>
<span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="abcdef1234567890" data-agent-state="running" data-author-text="">
<span aria-label="Running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle bg-page-passed" role="img">
</span>
<a class="rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-page-ink underline dispatch-inline-link underline" href="/agents/abcdef1234567890/live">Planner live</a> (for alice)</span>
<span class="min-w-0 [overflow-wrap:anywhere]" data-agent-name="0123456789abcdef" data-agent-state="not-running">
<span aria-label="Not running" class="mr-1 inline-block h-2 w-2 shrink-0 rounded-full align-middle border-2 border-solid border-page-not-run" role="img">
</span>
<a class="rounded outline-none focus-visible:ring-2 focus-visible:ring-focus text-page-ink underline" href="/agents/0123456789abcdef/live">
<span data-page-chrome="">unnamed_author</span>
</a>
<span data-author-text=""> (for alice)</span>
</span>`,
  SnippetRepainted: `<div class="dispatch-markdown prose prose-sm break-words max-w-none">
<figure data-github-snippet="" class="my-3 overflow-hidden rounded-lg border border-line">
<figcaption class="px-3 py-1.5 text-xs bg-surface-muted">
<a href="https://github.com/acme/widgets/blob/main/notes.txt#L1-L2" target="_blank" rel="noreferrer" class="flex min-w-0 flex-wrap items-baseline gap-x-2 text-link">
<span class="min-w-0 truncate font-medium" data-snippet-part="file" title="acme/widgets/notes.txt">acme/widgets/notes.txt</span>
<span class="min-w-0 truncate text-ink-muted-strong" data-snippet-part="lines" title="Lines 1 to 2">Lines 1 to 2</span>
<span class="min-w-0 truncate text-ink-muted-strong" data-snippet-part="commit" title="c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00">c0ffee0</span>
</a>
</figcaption>
<pre class="m-0 rounded-none">
<code>one
two</code>
</pre>
</figure>
<p data-block-id="«1»">Words after it, edited.</p>
</div>`,
};
