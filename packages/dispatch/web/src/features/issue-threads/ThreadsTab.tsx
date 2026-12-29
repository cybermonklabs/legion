import { type ReactNode, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";

import type { MyReplyRow } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, linkHoverText, linkText } from "../../theme/shell-classes";
import { InboxAskWrites } from "../inbox/Inbox";
import { type InboxListRow, rowId } from "../inbox/list-row";
import { PaneDivider } from "../inbox/PaneDivider";
import { type PhoneMore, PhoneReadingView } from "../inbox/PhoneReadingView";
import { ThreadPane } from "../inbox/ThreadPane";
import { ThreadShortRow } from "../inbox/ThreadShortRow";
import {
  columnTemplate,
  LIST_MIN_WIDTH,
  PANE_MIN_WIDTH,
  useListWidth,
} from "../inbox/useInboxLayout";
import { buildIssuePath } from "../refs/page-routes";
import { INBOX_PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import type { IssueOfThreads } from "./issue-thread-rows";
import { useIssueThread, useIssueThreads } from "./useIssueThreads";

const DIVIDER_ROOM = 32;

export const SPLIT_WIDTH = LIST_MIN_WIDTH + PANE_MIN_WIDTH + DIVIDER_ROOM;

function useBox(): [
  HTMLDivElement | null,
  (box: HTMLDivElement | null) => void,
  number | undefined,
] {
  const [box, setBox] = useState<HTMLDivElement | null>(null);
  const [width, setWidth] = useState<number | undefined>(undefined);
  useLayoutEffect(() => {
    if (box === null) return;
    const measure = () => setWidth(box.clientWidth);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(box);
    return () => observer.disconnect();
  }, [box]);
  return [box, setBox, width];
}

const LIST_SCROLLER = "[data-issue-threads-scroller]";

interface ListPlace {
  readonly list: number;
  readonly page: number;
}

function usePhonePlaces(
  box: HTMLDivElement | null,
  phone: boolean,
  record: string | undefined
): () => void {
  const listPlace = useRef<ListPlace | undefined>(undefined);
  const placed = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    if (!phone || box === null) return;
    if (record === undefined) {
      placed.current = undefined;
      const back = listPlace.current;
      listPlace.current = undefined;
      if (back === undefined) return;
      const scroller = box.querySelector<HTMLElement>(LIST_SCROLLER);
      if (scroller !== null) scroller.scrollTop = back.list;
      window.scrollTo({ top: back.page });
      return;
    }
    if (placed.current === record) return;
    placed.current = record;
    box.scrollIntoView({ block: "start" });
  }, [box, phone, record]);
  return () => {
    if (!phone || box === null) return;
    listPlace.current = {
      list: box.querySelector<HTMLElement>(LIST_SCROLLER)?.scrollTop ?? 0,
      page: window.scrollY,
    };
  };
}

function threadRow(thread: MyReplyRow): InboxListRow {
  return { kind: "thread", thread };
}

export default function ThreadsTab({
  issueKey,
  record,
  title,
}: {
  issueKey: string;
  record: string | undefined;
  title: string;
}): ReactNode {
  const issue = useMemo<IssueOfThreads>(() => ({ key: issueKey, title }), [issueKey, title]);
  const list = useIssueThreads(issue);
  const listed =
    record === undefined ? undefined : list.rows.find((row) => row.thread_id === record);
  const opened = useIssueThread(issue, record, listed);
  const [box, boxRef, width] = useBox();
  const columns = width !== undefined && width >= SPLIT_WIDTH;
  const phone = useMediaQuery(INBOX_PHONE_VIEWPORT_QUERY);
  const rememberList = usePhonePlaces(box, phone, record);
  const [listWidth, setListWidth] = useListWidth();
  const more = useRef<PhoneMore | null>(null);
  const navigate = useNavigate();
  const fromList = useRef(false);
  useLayoutEffect(() => {
    if (record === undefined) fromList.current = false;
  }, [record]);
  const open = (threadId: string | undefined, replace = columns) => {
    if (threadId !== undefined && record === undefined && !replace) {
      rememberList();
      fromList.current = true;
    }
    navigate(buildIssuePath({ key: issueKey, kind: "threads", record: threadId }), { replace });
  };
  const back = () => {
    if (fromList.current) {
      fromList.current = false;
      navigate(-1);
    } else {
      open(undefined, true);
    }
  };
  const byRow = new Map(list.rows.map((row) => [rowId(threadRow(row)), row]));
  const place = opened.row === undefined ? -1 : list.rows.indexOf(opened.row);
  const step = (delta: 1 | -1) => {
    const next = place < 0 ? undefined : list.rows[place + delta];
    return next === undefined ? undefined : () => open(next.thread_id, true);
  };
  const rows = (
    <ul aria-label="Threads" className="flex flex-col gap-0.5" data-issue-threads-list="">
      {list.rows.map((thread) => {
        const row = threadRow(thread);
        const id = rowId(row);
        return (
          <ThreadShortRow
            group="threads"
            key={id}
            onSelect={(selectId) => open(byRow.get(selectId)?.thread_id)}
            ordinal={undefined}
            phone={!columns}
            row={row}
            section="human"
            selected={thread.thread_id === record}
            thread={thread}
            titleOpensRow
            withinIssue={issueKey}
          />
        );
      })}
      {list.more === undefined && !list.loadingMore ? null : (
        <li>
          <button
            className={`min-h-11 rounded-lg border px-3 py-1.5 text-sm font-medium ${borderDefault} ${linkText} ${linkHoverText}`}
            data-issue-threads-more=""
            disabled={list.more === undefined}
            onClick={list.more}
            type="button"
          >
            {list.loadingMore ? "Loading more threads…" : "Show more threads"}
          </button>
        </li>
      )}
    </ul>
  );
  const listBody = list.pending ? (
    <p className={`text-sm ${textMutedOnCanvas}`}>Loading threads…</p>
  ) : list.error ? (
    <QueryError message="Couldn't load this issue's threads." onRetry={list.retry} />
  ) : list.rows.length === 0 ? (
    <p className={`text-sm ${textMutedOnCanvas}`}>No threads on this issue yet.</p>
  ) : (
    rows
  );
  const pane =
    record === undefined ? null : opened.row === undefined ? (
      <p className={`text-sm ${textMutedOnCanvas}`} data-issue-threads-pane-note="">
        {opened.missing ? "That thread is not on this issue." : "Opening the thread…"}
      </p>
    ) : (
      <ThreadPane key={opened.row.thread_id} thread={opened.row} withinIssue={issueKey} />
    );
  return (
    <InboxAskWrites>
      <div
        className={`flex min-w-0 flex-col ${phone ? "h-dvh" : "min-h-0 flex-1"} ${phone && record !== undefined ? "" : "pt-3"}`}
        data-issue-threads={columns ? "columns" : "single"}
        ref={boxRef}
      >
        {columns ? (
          <div
            className="grid min-h-0 flex-1 grid-rows-[auto_auto_minmax(0,1fr)]"
            style={{ gridTemplateColumns: columnTemplate(listWidth, pane !== null) }}
          >
            <div
              className="col-start-1 row-start-3 min-h-0 min-w-0 overflow-y-auto"
              data-issue-threads-scroller=""
            >
              {listBody}
            </div>
            {pane === null ? null : (
              <>
                <PaneDivider onWidthChange={setListWidth} width={listWidth} />
                <div className="col-start-3 row-start-3 min-h-0 min-w-0">{pane}</div>
              </>
            )}
          </div>
        ) : pane === null || opened.row === undefined ? (
          <div className="min-h-0 flex-1 overflow-y-auto" data-issue-threads-scroller="">
            {pane ?? listBody}
          </div>
        ) : (
          <PhoneReadingView
            backLabel="Back to the issue's threads"
            itemControlsHost={null}
            more={more}
            onBack={back}
            row={threadRow(opened.row)}
            selectionShown={false}
            steps={{ next: step(1), previous: step(-1) }}
          >
            {pane}
          </PhoneReadingView>
        )}
      </div>
    </InboxAskWrites>
  );
}
