/*
 * A subagent's own page, built on the `TaskTranscript` and `NestedMessage` of assistant-ui's
 * `task-card.aui.tsx` at commit 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/task-card.aui.tsx
 * A row is a plain element rather than `MessagePrimitive.Root`, whose `data-message-id` the
 * thread's scrolling would take for one of its own turns (`use-live-follow.ts`).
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

const WRITTEN = { reason: "unknown", type: "complete" } as const;

function NestedMessage(): ReactNode {
  const role = useAuiState((state) => state.message.role);
  const key = useAuiState((state) => turnKey(state.message.metadata.custom, state.message.id));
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

function rowKey(frame: unknown): string | undefined {
  const read = readRenderableFrame(frame);
  return read?.kind === "message" || read?.kind === "tool-result" ? transcriptKey(read) : undefined;
}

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
    void readAgentHistoryPage(sessionId, cursor, reading.signal).then(
      async (newest) => {
        if (queryClient.getQueryData(key) === undefined) {
          // A first read still out was asked before this change: this read takes its place.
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
  // Read as the page first draws, so closing it gives the focus back to the control that opened it.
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
        <span className="flex min-w-0 max-w-full items-center gap-x-2">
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
          <span className="line-clamp-2 min-w-0 flex-1 wrap-anywhere" title={parentName}>
            {parentName}
          </span>
        </span>{" "}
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
