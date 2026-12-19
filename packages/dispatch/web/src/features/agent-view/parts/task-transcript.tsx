/*
 * The task card's transcript, copied from the `TaskTranscript` and `NestedMessage` of
 * assistant-ui's `task-card.aui.tsx` at commit 0d24bdb7bbcc51bba387a05439c3c0d0af413cf3:
 * https://github.com/assistant-ui/assistant-ui/blob/0d24bdb7bbcc51bba387a05439c3c0d0af413cf3/packages/ui/src/components/react/assistant-ui/elements/task-card.aui.tsx
 * It draws a subagent's own rows read-only through `ReadonlyThreadProvider`, each under its
 * role, with the parts the thread draws a turn with (`SessionTurnParts`). The rows come a page
 * at a time from the history request for the subagent's transcript cursor, oldest first, and the
 * page before through its `earlier` cursor, in place of the element's nested messages, which no
 * frame carries. A row is a plain element rather than `MessagePrimitive.Root`, whose
 * `data-message-id` the thread's scrolling would take for one of its own turns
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
import { useInfiniteQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo, useRef } from "react";

import { useNamedScrollers } from "../../../components/scroll-box-names";

import { textMutedOnCanvas } from "../../../theme/classes";
import { dangerText, secondaryButtonCompact } from "../../../theme/shell-classes";
import { applyFrames, EMPTY_CONVERSATION, toThreadMessages } from "../conversation";
import { readAgentHistoryPage } from "../stream-reads";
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
  return (
    <div
      className="flex flex-col gap-1 text-xs"
      data-role={role}
      data-slot="task-transcript-message"
    >
      <span className={textMutedOnCanvas}>{ROLE_LABELS[role]}</span>
      <SessionTurnParts />
    </div>
  );
}

const renderNested = () => <NestedMessage />;

/** A subagent's own rows from `cursor`, the cursor its entry carries, with a control for the page
 *  before the oldest drawn. Each of its calls draws the subagents the session's list (`subagents`)
 *  names for it, since a subagent's own subagents are listed there under its call that started
 *  them. `label` names the box the rows scroll in while they run past it, when it becomes a Tab
 *  stop of its own (`useNamedScrollers`). */
export function SubagentTranscript({
  cursor,
  label,
  sessionId,
  subagents,
}: {
  cursor: string;
  label: string;
  sessionId: string;
  subagents: readonly AgentStreamSubagent[] | undefined;
}): ReactNode {
  const pages = useInfiniteQuery({
    getNextPageParam: (page: AgentStreamHistoryPageRead) => page.earlier,
    initialPageParam: cursor,
    queryFn: ({ pageParam, signal }) => readAgentHistoryPage(sessionId, pageParam, signal),
    queryKey: ["agent-stream-transcript", sessionId, cursor],
    retry: false,
  });
  const box = useRef<HTMLDivElement>(null);
  useNamedScrollers(box, { name: label, selfOnly: true });
  const messages = useMemo(() => {
    const frames = pages.data?.pages.flatMap((page) => page.frames) ?? [];
    const state = applyFrames(EMPTY_CONVERSATION, frames);
    return toThreadMessages(
      subagents === undefined ? state : { ...state, subagents: { subagents } }
    ).map((message) => fromThreadMessageLike(message, message.id, WRITTEN));
  }, [pages.data, subagents]);
  let rows: ReactNode;
  if (pages.isPending) {
    rows = <p className={textMutedOnCanvas}>Loading its transcript…</p>;
  } else if (pages.isError) {
    rows = <p className={dangerText}>Could not load its transcript.</p>;
  } else if (messages.length === 0) {
    rows = <p className={textMutedOnCanvas}>Its transcript holds no rows yet.</p>;
  } else {
    rows = (
      <ReadonlyThreadProvider messages={messages}>
        <ThreadPrimitive.Messages>{renderNested}</ThreadPrimitive.Messages>
      </ReadonlyThreadProvider>
    );
  }
  return (
    <div
      className="flex max-h-(--container-sm) flex-col gap-2 overflow-y-auto py-1 text-xs"
      data-slot="task-transcript"
      data-testid="agent-subagent-transcript"
      ref={box}
    >
      {pages.hasNextPage ? (
        <button
          className={`self-start ${secondaryButtonCompact}`}
          disabled={pages.isFetchingNextPage}
          onClick={() => void pages.fetchNextPage()}
          type="button"
        >
          Load earlier rows
        </button>
      ) : null}
      {rows}
    </div>
  );
}
