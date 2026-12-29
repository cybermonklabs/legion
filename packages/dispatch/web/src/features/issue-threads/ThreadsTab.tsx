import { Button } from "@legion/design/ui";
import { type ReactNode, useLayoutEffect, useMemo, useRef, useState } from "react";
import { Link, useNavigate } from "react-router-dom";

import type { MyReplyRow } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { dangerText, linkHoverText, linkText } from "../../theme/shell-classes";
import { InboxAskWrites } from "../inbox/Inbox";
import { type InboxListRow, rowId } from "../inbox/list-row";
import { PaneDivider } from "../inbox/PaneDivider";
import { type PhoneMore, PhoneReadingView } from "../inbox/PhoneReadingView";
import { PANE_SCROLLER_SELECTOR } from "../inbox/ReadingView";
import { ThreadPane } from "../inbox/ThreadPane";
import { ThreadShortRow } from "../inbox/ThreadShortRow";
import {
  columnTemplate,
  LIST_MIN_WIDTH,
  PANE_MIN_WIDTH,
  useListWidth,
} from "../inbox/useInboxLayout";
import { buildIssuePath, THREADS_TAB } from "../refs/page-routes";
import { INBOX_PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { useHeldThread } from "./held-thread";
import type { IssueOfThreads } from "./issue-thread-rows";
import { type IssueThreadOpening, useIssueThread, useIssueThreads } from "./useIssueThreads";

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

const LIST = "[data-issue-threads-list]";

function focusFell(): boolean {
  const active = document.activeElement;
  return active === null || active === document.body || !active.isConnected;
}

function useSingleView(
  box: HTMLDivElement | null,
  phone: boolean,
  single: boolean,
  record: string | undefined,
  shown: boolean,
  rowOf: (threadId: string) => string | undefined
): { readonly land: (threadId: string) => void; readonly remember: () => void } {
  const rowOfNow = useRef(rowOf);
  useLayoutEffect(() => {
    rowOfNow.current = rowOf;
  });
  const listPlace = useRef<number | undefined>(undefined);
  const placed = useRef<string | undefined>(undefined);
  const left = useRef<string | undefined>(undefined);
  const landing = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    if (box === null) return;
    const was = left.current;
    left.current = record;
    if (record === undefined) {
      placed.current = undefined;
      const back = listPlace.current;
      listPlace.current = undefined;
      if (!single) return;
      const scroller = box.querySelector<HTMLElement>(LIST_SCROLLER);
      if (scroller !== null && back !== undefined) scroller.scrollTop = back;
      if (was === undefined || !focusFell()) return;
      const id = rowOfNow.current(was);
      const row =
        (id === undefined
          ? null
          : box.querySelector<HTMLElement>(`[data-inbox-row="${CSS.escape(id)}"]`)) ??
        box.querySelector<HTMLElement>(LIST);
      row?.focus({ preventScroll: true });
      return;
    }
    if (phone && placed.current !== record) {
      placed.current = record;
      box.scrollIntoView({ block: "start" });
    }
  }, [box, phone, record, single]);
  useLayoutEffect(() => {
    if (box === null || landing.current === undefined) return;
    if (!single || landing.current !== record || !shown) return;
    const land = (): boolean => {
      const scroller = box.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
      if (scroller === null) return false;
      landing.current = undefined;
      if (focusFell()) scroller.focus({ preventScroll: true });
      return true;
    };
    if (land()) return;
    const observer = new MutationObserver(() => {
      if (land()) observer.disconnect();
    });
    observer.observe(box, { childList: true, subtree: true });
    return () => observer.disconnect();
  }, [box, record, shown, single]);
  return {
    land: (threadId) => {
      landing.current = single ? threadId : undefined;
    },
    remember: () => {
      if (!single || box === null) return;
      listPlace.current = box.querySelector<HTMLElement>(LIST_SCROLLER)?.scrollTop ?? 0;
    },
  };
}

function paneNote(opened: IssueThreadOpening | undefined, looped: boolean): ReactNode {
  const note = (body: ReactNode, failed = false) => (
    <p
      className={`text-sm ${failed ? dangerText : textMutedOnCanvas}`}
      data-issue-threads-pane-note=""
    >
      {body}
    </p>
  );
  if (looped || opened?.kind === "failed") return note("Could not load this thread.", true);
  if (opened?.kind === "missing") return note("That thread is not on this issue.");
  if (opened?.kind === "elsewhere") {
    return note(
      <>
        That thread is not on this issue. It is on{" "}
        <Link
          className={`${linkText} ${linkHoverText}`}
          to={`${buildIssuePath({ key: opened.issueKey, kind: "threads", record: opened.thread })}?${THREADS_TAB.name}=${THREADS_TAB.value}`}
        >
          {opened.issueKey}
        </Link>
        .
      </>
    );
  }
  return note("Opening the thread…");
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
  const openedRow = opened?.kind === "row" ? opened.row : undefined;
  const looped = useHeldThread(issueKey, record, opened);
  const [box, boxRef, width] = useBox();
  const columns = width !== undefined && width >= SPLIT_WIDTH;
  const phone = useMediaQuery(INBOX_PHONE_VIEWPORT_QUERY);
  const byRow = new Map(list.rows.map((row) => [rowId(threadRow(row)), row]));
  const single = useSingleView(box, phone, !columns, record, openedRow !== undefined, (id) => {
    const row = list.rows.find((each) => each.thread_id === id);
    return row === undefined ? undefined : rowId(threadRow(row));
  });
  const [listWidth, setListWidth] = useListWidth();
  const more = useRef<PhoneMore | null>(null);
  const navigate = useNavigate();
  const fromList = useRef(false);
  useLayoutEffect(() => {
    if (record === undefined) fromList.current = false;
  }, [record]);
  const open = (threadId: string | undefined, replace = columns) => {
    if (threadId !== undefined && record === undefined && !replace) {
      single.remember();
      single.land(threadId);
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
  const place = openedRow === undefined ? -1 : list.rows.indexOf(openedRow);
  const step = (delta: 1 | -1) => {
    const next = place < 0 ? undefined : list.rows[place + delta];
    return next === undefined ? undefined : () => open(next.thread_id, true);
  };
  const rows = (
    <ul
      aria-label="Threads"
      className="flex flex-col gap-1"
      data-issue-threads-list=""
      tabIndex={-1}
    >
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
        <li className="flex flex-wrap items-center gap-2">
          <Button
            data-issue-threads-more=""
            onClick={list.more}
            pending={list.loadingMore}
            variant="link"
          >
            {list.loadingMore ? "Loading more threads…" : "Show more threads"}
          </Button>
          {list.moreFailed ? (
            <span className={`text-sm ${dangerText}`} role="alert">
              Could not load more threads.
            </span>
          ) : null}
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
    record === undefined ? null : openedRow === undefined ? (
      paneNote(opened, looped)
    ) : (
      <ThreadPane key={openedRow.thread_id} thread={openedRow} withinIssue={issueKey} />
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
        ) : pane === null || openedRow === undefined ? (
          <div className="min-h-0 flex-1 overflow-y-auto" data-issue-threads-scroller="">
            {pane ?? listBody}
          </div>
        ) : (
          <PhoneReadingView
            backLabel="Back to the issue's threads"
            itemControlsHost={null}
            more={more}
            onBack={back}
            row={threadRow(openedRow)}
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
