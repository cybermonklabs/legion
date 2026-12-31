import { type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { myRepliesOwnerQuery } from "../../../api/queries";
import { failedRead, threadListRefusalOrder } from "../../../api/query-client";
import type { Message } from "../../../api/types";
import { firstFocusableIn } from "../../../components/focus-place";
import { focusGoesTo } from "../../../components/press-focus";
import { useIsHuman } from "../../../hooks/useIsHuman";
import { focusVisibleRing, pageLineBorder, pageMutedText } from "../../../theme/shell-classes";
import { buildIssuePath } from "../../refs/page-routes";
import { EVENT_FRESH } from "../../refs/reference-target";
import { useKeymap } from "../../shell/keymap";
import { useMediaQuery } from "../../shell/useDialog";
import { DetailsErrorLine } from "../details-error";
import { issueAddress } from "../issue-address";
import { pageChrome } from "../page-structure";
import { ANSWER_LINES, EMPTY_STATE_LINES, PRESET_NAMES, THREADS_WORDS } from "../page-words";
import type { SlotProps } from "../slot-props";
import { NewThread } from "./NewThread";
import { ThreadList, useThreadLists } from "./ThreadList";
import { OpenedRecord } from "./ThreadRecord";
import { focusedEntry, recordChoice } from "./thread-address";
import { useThreadLookup } from "./thread-lookup";
import { type ListedThreadRecord, type ThreadRecord, threadRecords } from "./thread-records";

const SIDE_BY_SIDE_QUERY = "(min-width: 64rem)";

interface DrawnRecord {
  readonly record: ListedThreadRecord;
  readonly thread: readonly ThreadRecord[];
}

export function ThreadsView({
  addressActs,
  issue,
  route,
}: SlotProps & { readonly addressActs?: RefObject<AbortController | undefined> }): ReactNode {
  const { hash, search, state } = useLocation();
  const navigate = useNavigate();
  const { record } = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const wide = useMediaQuery(SIDE_BY_SIDE_QUERY);
  const lists = useThreadLists(issue);
  const [newThread, setNewThread] = useState(false);
  const [drawnRecord, setDrawnRecord] = useState(record);
  const [placing, setPlacing] = useState(record);
  if (drawnRecord !== record) {
    setDrawnRecord(record);
    setPlacing(record);
    if (record !== undefined) setNewThread(false);
  }
  const [sent, setSent] = useState<Message>();
  const listPath = buildIssuePath({ key: issue.key, kind: "threads" });
  const listed = record === undefined ? undefined : lists.records.get(record);
  const client = useQueryClient();
  const listedRefusalOrder = threadListRefusalOrder(client, issue.key, record?.toLowerCase());
  const listedSource = useRef<{
    readonly id: string;
    readonly issueKey: string;
    readonly queryKey: QueryKey;
  }>(undefined);
  const source = listedSource.current;
  const previousSource =
    source?.id === record && source?.issueKey === issue.key ? source : undefined;
  const previousRefusalOrder =
    previousSource === undefined
      ? 0
      : (failedRead(client, previousSource.queryKey)?.refusalOrder ?? 0);
  const refusalOrder =
    listed === undefined
      ? Math.max(listedRefusalOrder, previousRefusalOrder) || undefined
      : undefined;
  const justSent =
    sent !== undefined && sent.id === record
      ? threadRecords({ message: sent, replies: null })[0]
      : undefined;
  const held =
    listed ?? (justSent !== undefined && lists.readable(justSent) ? justSent : undefined);
  const lookup = useThreadLookup(
    issue.key,
    record,
    held !== undefined ? true : lists.settled && !lists.reading ? false : undefined,
    refusalOrder
  );
  const found = held ?? (lookup.kind === "found" ? lookup.record : undefined);
  const lastDrawn = useRef<DrawnRecord | undefined>(undefined);
  const kept =
    found === undefined &&
    lookup.kind === "reading" &&
    lastDrawn.current?.record.id === record &&
    lastDrawn.current !== undefined &&
    lists.readable(lastDrawn.current.record)
      ? lastDrawn.current
      : undefined;
  const opened = found ?? kept?.record;
  const thread = (
    kept?.thread ??
    (opened === undefined
      ? []
      : held === undefined && lookup.kind === "found"
        ? lookup.thread
        : [...lists.records.values()].filter((one) => one.thread === opened.thread))
  ).filter((one) => one.id === opened?.id || lists.readable(one));
  useLayoutEffect(() => {
    lastDrawn.current = listed === undefined ? kept : { record: listed, thread };
    listedSource.current =
      listed === undefined
        ? previousSource
        : { id: listed.id, issueKey: issue.key, queryKey: listed.queryKey };
  });
  if (placing !== undefined && opened !== undefined) {
    setPlacing(undefined);
    const drawn = lists.view.rows?.some((one) => one.id === opened.id) === true;
    const under = recordChoice(opened, issue.project);
    if (!drawn && under !== lists.choice) lists.choose(under);
  }
  const open = record !== undefined || newThread;
  const human = useIsHuman({ freshness: EVENT_FRESH });
  const [marking, setMarking] = useState(false);
  const column = useRef<HTMLDivElement>(null);
  const missing = useRef<HTMLParagraphElement>(null);
  if (opened !== undefined && !marking) setMarking(true);
  useQuery({
    ...myRepliesOwnerQuery({ issue: issue.key }),
    ...EVENT_FRESH,
    enabled: marking && human,
  });
  useKeymap("issue", [
    {
      effect: "moves the reader",
      id: "threads-close-record",
      keys: "Escape",
      label: THREADS_WORDS.close_record,
      palette: false,
      run: () => navigate(listPath),
      when: () => record !== undefined,
    },
  ]);

  const main = (
    <div className="flex min-w-0 flex-1 flex-col gap-3" data-thread-main="" ref={column}>
      {wide ? null : (
        <button
          className={`self-start rounded-lg border px-3 py-1 text-sm font-medium ${focusVisibleRing} ${pageLineBorder} ${pageMutedText}`}
          data-thread-back=""
          onClick={() => {
            setNewThread(false);
            if (record !== undefined) navigate(listPath);
          }}
          type="button"
          {...(record === undefined
            ? {}
            : focusGoesTo(`[data-thread-row="${CSS.escape(record)}"]`))}
          {...pageChrome}
        >
          {THREADS_WORDS.back_to_list}
        </button>
      )}
      {record !== undefined ? (
        opened !== undefined ? (
          <OpenedRecord
            focus={focusedEntry(state)}
            issue={issue}
            key={opened.id}
            record={opened}
            {...(addressActs === undefined ? {} : { addressActs })}
            thread={thread}
          />
        ) : lookup.kind === "missing" ? (
          <p
            className={`text-sm outline-none ${pageMutedText}`}
            ref={missing}
            tabIndex={-1}
            {...pageChrome}
          >
            {ANSWER_LINES.threads_not_found}
          </p>
        ) : lookup.kind === "failed" ? (
          <DetailsErrorLine
            error={lookup.error}
            failure={lookup.failures}
            landing={() =>
              missing.current ??
              (column.current === null ? null : firstFocusableIn(column.current, () => true))
            }
            message={ANSWER_LINES.threads_unreadable}
            onRetry={lookup.retry}
            retrying={lookup.retrying}
          />
        ) : null
      ) : newThread ? (
        <NewThread
          issueKey={issue.key}
          onSent={(message) => {
            setSent(message);
            navigate(buildIssuePath({ key: issue.key, kind: "threads", record: message.id }));
          }}
        />
      ) : (
        <p className={`text-sm ${pageMutedText}`} {...pageChrome}>
          {EMPTY_STATE_LINES.threads_none_open}
        </p>
      )}
    </div>
  );
  return (
    <section
      aria-label={PRESET_NAMES.threads}
      className="mx-auto flex w-full max-w-[1000px] min-w-0 gap-6 pb-6"
    >
      {wide || !open ? (
        <div
          className={wide ? "w-[340px] min-w-0 shrink-0" : "w-full min-w-0"}
          {...focusGoesTo("[data-thread-back]")}
        >
          <ThreadList
            issue={issue}
            lists={lists}
            onNewThread={() => {
              setNewThread(true);
              if (record !== undefined) navigate(listPath);
            }}
          />
        </div>
      ) : null}
      {wide || open ? main : null}
    </section>
  );
}
