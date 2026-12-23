/*
 * A subagent's own page, built on the `TaskTranscript` and `NestedMessage` of assistant-ui's
 * `task-card.aui.tsx` at commit 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/task-card.aui.tsx
 * It draws a subagent's own rows read-only through `ReadonlyThreadProvider`, each under its
 * role, with the parts the thread draws a turn with (`SessionTurnParts`), in the view's main
 * column rather than in a card, as Paseo opens a child and Happy Desktop opens its chat. The rows
 * come a page at a time from the history request for the subagent's transcript cursor, oldest
 * first, and the page before through its `earlier` cursor, in place of the element's nested
 * messages, which no frame carries. A row is a plain element rather than `MessagePrimitive.Root`,
 * whose `data-message-id` the thread's scrolling would take for one of its own turns
 * (`use-live-follow.ts`). Its classes are Dispatch's theme tokens.
 *
 * Under assistant-ui's MIT License (its `LICENSE` file):
 *
 * MIT License
 *
 * Copyright (c) 2026 AgentbaseAI Inc.
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, and to permit persons to whom the Software is
 * furnished to do so, subject to the following conditions:
 *
 * The above copyright notice and this permission notice shall be included in all
 * copies or substantial portions of the Software.
 *
 * THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
 * IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
 * FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
 * AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
 * LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
 * OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
 * SOFTWARE.
 */

import {
  fromThreadMessageLike,
  ReadonlyThreadProvider,
  ThreadPrimitive,
  useAuiState,
} from "@assistant-ui/react";
import type { AgentStreamSubagent } from "@legion/contracts";
import type { AgentStreamHistoryPageRead } from "@legion/contracts/agent-stream";
import { Button } from "@legion/design/ui";
import { type InfiniteData, useInfiniteQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useMemo, useRef, useState } from "react";

import { useNamedScrollers } from "../../../components/scroll-box-names";
import { TruncatedText } from "../../../components/TruncatedText";
import { textMutedOnCanvas } from "../../../theme/classes";
import {
  borderDefault,
  canvasText,
  dangerText,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textPrimaryOnCanvas,
} from "../../../theme/shell-classes";
import { useKeymap } from "../../shell/keymap";
import {
  applyFrames,
  type CallChild,
  EMPTY_CONVERSATION,
  toThreadMessages,
  transcriptKey,
} from "../conversation";
import { turnKey } from "../dispatch-marks";
import { readRenderableFrame } from "../renderable-frame";
import { readAgentHistoryPage } from "../stream-reads";
import { type AgentReads, AgentReadsContext } from "./agent-reads";
import { KindIcon } from "./kind-icon";
import { SubagentState } from "./subagent-state";
import { TodoList } from "./todo-list";
import { RunsProvider, useContinuedTurn, useRunsStore } from "./tool-group";
import { SessionTurnParts } from "./turn-parts";

const ROLE_LABELS = {
  assistant: "agent",
  system: "system",
  user: "instruction",
} as const;

/** The status a row takes where its frame gives none: a row of a transcript is written. */
const WRITTEN = { reason: "unknown", type: "complete" } as const;

function NestedMessage(): ReactNode {
  const role = useAuiState((state) => state.message.role);
  const key = useAuiState((state) => turnKey(state.message.metadata.custom, state.message.id));
  // A row whose parts all carry on a run of calls draws under the run, with no role of its own.
  const continued = useContinuedTurn(key);
  return (
    <div
      className="flex flex-col gap-1 text-sm"
      data-role={role}
      data-slot="task-transcript-message"
    >
      {continued ? null : (
        <span className={`text-xs ${textMutedOnCanvas}`}>{ROLE_LABELS[role]}</span>
      )}
      <SessionTurnParts />
    </div>
  );
}

const renderNested = () => <NestedMessage />;

type TranscriptPages = InfiniteData<AgentStreamHistoryPageRead, string>;

/** The key of a frame of a transcript's page where it is a row or a call's result
 *  (`transcriptKey`), else undefined. */
function rowKey(frame: unknown): string | undefined {
  const read = readRenderableFrame(frame);
  return read?.kind === "message" || read?.kind === "tool-result" ? transcriptKey(read) : undefined;
}

/**
 * `held` with its newest page read again (`newest`): the rows of the newest page held from the
 * first that `newest` holds too give way to `newest`, and the rows before them and every older
 * page stay, so a change of a running subagent reads one page, not every page loaded. A `newest`
 * that holds the whole transcript, or that meets no row of the newest page held, as when more
 * rows came between two reads than a page holds, takes the place of every page held, and the
 * rows before it are the next "Load earlier rows" away.
 */
function withNewest(held: TranscriptPages, newest: AgentStreamHistoryPageRead): TranscriptPages {
  const [first, ...older] = held.pages;
  const fresh = new Set(newest.frames.map(rowKey));
  const meets =
    first?.frames.findIndex((frame) => {
      const key = rowKey(frame);
      return key !== undefined && fresh.has(key);
    }) ?? -1;
  if (first === undefined || newest.earlier === undefined || meets === -1) {
    return { pageParams: held.pageParams.slice(0, 1), pages: [newest] };
  }
  const merged = { ...first, frames: [...first.frames.slice(0, meets), ...newest.frames] };
  return { pageParams: held.pageParams, pages: [merged, ...older] };
}

function subagentPagesKey(sessionId: string, cursor: string) {
  return ["agent-stream-transcript", sessionId, cursor] as const;
}

/**
 * A subagent's own rows from `cursor`, the cursor its entry carries, with a control for the page
 * before the oldest drawn. While the subagent runs, its newest page is read again each time its
 * entry in the `subagents` frame changes (`revision`, `withNewest`). Each of its calls draws the
 * subagents the session's list (`subagents`) names for it, since a subagent's own subagents are
 * listed there under its call that started them. `label` names the box the rows scroll in, a Tab
 * stop of its own while they run past it (`useNamedScrollers`).
 */
function SubagentTranscript({
  cursor,
  label,
  revision,
  sessionId,
  subagents,
}: {
  cursor: string;
  label: string;
  revision: string;
  sessionId: string;
  subagents: readonly AgentStreamSubagent[] | undefined;
}): ReactNode {
  const pages = useInfiniteQuery({
    getNextPageParam: (page: AgentStreamHistoryPageRead) => page.earlier,
    initialPageParam: cursor,
    queryFn: ({ pageParam, signal }) => readAgentHistoryPage(sessionId, pageParam, signal),
    queryKey: subagentPagesKey(sessionId, cursor),
    retry: false,
  });
  const queryClient = useQueryClient();
  const read = useRef(revision);
  useEffect(() => {
    if (read.current === revision) return;
    read.current = revision;
    const reading = new AbortController();
    const key = subagentPagesKey(sessionId, cursor);
    // A read that fails leaves the rows as they are drawn: the child's next change reads again.
    void readAgentHistoryPage(sessionId, cursor, reading.signal).then(
      async (newest) => {
        if (queryClient.getQueryData(key) === undefined) {
          // No first page is held, and a first read still out was asked before this change: this
          // read takes its place.
          await queryClient.cancelQueries({ exact: true, queryKey: key });
          queryClient.setQueryData<TranscriptPages>(key, { pageParams: [cursor], pages: [newest] });
        } else {
          queryClient.setQueryData<TranscriptPages>(key, (held) =>
            held === undefined ? held : withNewest(held, newest)
          );
        }
      },
      () => {}
    );
    return () => reading.abort();
  }, [cursor, queryClient, revision, sessionId]);
  const box = useRef<HTMLDivElement>(null);
  useNamedScrollers(box, { name: label, selfOnly: true });
  const messages = useMemo(() => {
    const frames = pages.data?.pages.flatMap((page) => page.frames) ?? [];
    const state = applyFrames(EMPTY_CONVERSATION, frames);
    return toThreadMessages(
      subagents === undefined ? state : { ...state, subagents: { subagents } }
    );
  }, [pages.data, subagents]);
  const drawn = useMemo(
    () => messages.map((message) => fromThreadMessageLike(message, message.id, WRITTEN)),
    [messages]
  );
  const runs = useRunsStore();
  let rows: ReactNode;
  if (pages.isPending) {
    rows = <p className={textMutedOnCanvas}>Loading its transcript…</p>;
  } else if (pages.isError) {
    rows = <p className={dangerText}>Could not load its transcript.</p>;
  } else if (messages.length === 0) {
    rows = <p className={textMutedOnCanvas}>Its transcript holds no rows yet.</p>;
  } else {
    rows = (
      <RunsProvider messages={messages} store={runs}>
        <ReadonlyThreadProvider messages={drawn}>
          <ThreadPrimitive.Messages>{renderNested}</ThreadPrimitive.Messages>
        </ReadonlyThreadProvider>
      </RunsProvider>
    );
  }
  return (
    <div
      className="flex min-h-0 flex-1 flex-col gap-2 overflow-y-auto py-1"
      data-slot="task-transcript"
      data-testid="agent-subagent-transcript"
      ref={box}
    >
      {pages.hasNextPage ? (
        <div className="self-start">
          <Button
            onClick={() => void pages.fetchNextPage()}
            pending={pages.isFetchingNextPage}
            variant="secondary-compact"
          >
            Load earlier rows
          </Button>
        </div>
      ) : null}
      {rows}
    </div>
  );
}

/**
 * A subagent's own page, which stands over the session's transcript in the view's main column
 * while it is open, as mockup a4 draws it: a row naming where the reader is, the page under it
 * (the session's transcript, or the page of the subagent that started this one) as the way back
 * to it, which leaves that page where the reader had it, then the subagent's title, kind of agent
 * and state as one mark and one word, whose live time, tool count and activity show in its pinned
 * row alone; its own to-do list where its runtime keeps one apart from the session's (Oh My Pi,
 * Codex); and its rows, read-only, where a subagent's row opens that subagent's page over this
 * one (`onOpen`). Escape goes back too, while this page is the one in front. A page under the
 * one in front is `hidden`. Its state is its entry's in the `subagents` frame (`live`) while the
 * frame holds it, else the one its row was opened with. Where its runtime records no transcript
 * of it, the page says so.
 */
export function SubagentPage({
  child,
  front,
  hidden,
  live,
  onBack,
  onOpen,
  parentName,
  sessionId,
  subagents,
}: {
  child: CallChild;
  front: boolean;
  hidden: boolean;
  live: AgentStreamSubagent | undefined;
  onBack: () => void;
  onOpen: (child: CallChild) => void;
  parentName: string;
  sessionId: string;
  subagents: readonly AgentStreamSubagent[] | undefined;
}): ReactNode {
  const back = useRef<HTMLButtonElement>(null);
  // The control that opened the page holds the focus as it first draws; closing the page, by
  // its way back or Escape, gives the focus back to it.
  const [opener] = useState(() => document.activeElement);
  useEffect(() => {
    back.current?.focus();
    return () => {
      if (opener instanceof HTMLElement && opener.isConnected)
        opener.focus({ preventScroll: true });
    };
  }, [opener]);
  useKeymap("agent-live", [
    {
      effect: "moves the reader",
      id: "agent-subagent-back",
      keys: "Escape",
      label: `Back to ${parentName}`,
      run: onBack,
      when: () => front,
    },
  ]);
  const reads = useMemo<AgentReads>(
    () => ({ openSubagent: onOpen, sessionId }),
    [onOpen, sessionId]
  );
  const title = live?.title ?? child.title;
  const agent = live?.agent ?? child.agent;
  const state = live?.state ?? child.state;
  const transcript = live?.transcript ?? child.transcript;
  const plan = live?.plan;
  return (
    <section
      aria-label={`Subagent ${title}`}
      className={`absolute inset-0 flex min-h-0 flex-col gap-2 ${canvasText}`}
      data-subagent-id={child.id}
      data-testid="agent-subagent-page"
      hidden={hidden}
    >
      <nav
        aria-label="Where you are"
        className={`flex shrink-0 flex-wrap items-center gap-x-2 border-b text-sm ${borderDefault}`}
        data-testid="agent-subagent-crumbs"
      >
        <Button
          aria-label={`Back to ${parentName}`}
          data-testid="agent-subagent-back"
          onClick={onBack}
          ref={back}
          title={`Back to ${parentName}`}
          variant="ghost"
        >
          Back
        </Button>{" "}
        <TruncatedText className="min-w-0" title={parentName}>
          {parentName}
        </TruncatedText>{" "}
        <span aria-hidden="true" className={textMutedOnCanvas}>
          ›
        </span>{" "}
        <KindIcon kind="subagent" />
        <h2 className={`min-w-0 truncate font-semibold ${textPrimaryOnCanvas}`}>{title}</h2>{" "}
        {agent === undefined ? null : (
          <>
            <span className={`text-xs ${textMutedOnCanvas}`}>· {agent}</span>{" "}
          </>
        )}
        <SubagentState state={state} />
      </nav>
      {plan === undefined || plan.entries.length === 0 ? null : (
        <div className="shrink-0">
          <TodoList plan={plan} title="Its to-do list" />
        </div>
      )}
      {transcript === undefined ? (
        <p className={`text-sm ${textMutedOnCanvas}`}>Its runtime records no transcript of it.</p>
      ) : (
        <AgentReadsContext.Provider value={reads}>
          <SubagentTranscript
            cursor={transcript}
            label={`Transcript of ${title}`}
            revision={live === undefined ? "" : JSON.stringify(live)}
            sessionId={sessionId}
            subagents={subagents}
          />
        </AgentReadsContext.Provider>
      )}
    </section>
  );
}

/** A closed lock: what the read-only bar stands for. */
function LockIcon(): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="h-4 w-4 shrink-0"
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth="1.5"
      viewBox="0 0 16 16"
    >
      <rect height="7" rx="1.5" width="10" x="3" y="7" />
      <path d="M5.5 7V5a2.5 2.5 0 0 1 5 0v2" />
    </svg>
  );
}

/** What stands in the message box's place while a subagent's own page is open: no box, since
 *  words typed there would go to a session the reader is not looking at, and a muted line that
 *  says the page is read-only. */
export function SubagentReadOnlyBar({ title }: { title: string }): ReactNode {
  return (
    <p
      className={`mt-3 flex min-h-11 flex-wrap items-center justify-center gap-x-1 rounded-lg border px-3 text-sm ${borderDefault} ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`}
      data-testid="agent-subagent-read-only"
    >
      <LockIcon /> Read-only: {title}'s own session
    </p>
  );
}
