import type { Message } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { primarySpec } from "../../../api/issue-cache";
import { useCachedReads } from "../../../api/page-error";
import { myRepliesOwnerQuery } from "../../../api/queries";
import { firstFocusableIn, focusLost, landWhole } from "../../../components/focus-place";
import { useErrorControl } from "../../../components/PageError";
import { focusGoesTo } from "../../../components/press-focus";
import { useIsHuman } from "../../../hooks/useIsHuman";
import { focusVisibleRing, pageLineBorder, pageMutedText } from "../../../theme/shell-classes";
import { NewMessageThread } from "../../issue-threads/NewMessageThread";
import { buildIssuePath } from "../../refs/page-routes";
import { EVENT_FRESH } from "../../refs/reference-queries";
import { useKeymap } from "../../shell/keymap";
import { useMediaQuery } from "../../shell/useDialog";
import { DetailsErrorLine } from "../details-error";
import { issueAddress } from "../issue-address";
import { pageChrome } from "../page-structure";
import { ANSWER_LINES, EMPTY_STATE_LINES, PRESET_NAMES, THREADS_WORDS } from "../page-words";
import type { SlotProps } from "../slot-props";
import { ThreadList, useThreadLists } from "./ThreadList";
import { OpenedRecord } from "./ThreadRecord";
import { focusedEntry, recordChoice } from "./thread-address";
import { useThreadLookup } from "./thread-lookup";
import { type ThreadRecord, threadRecords } from "./thread-records";

const SIDE_BY_SIDE_QUERY = "(min-width: 64rem)";

interface DrawnRecord {
  readonly record: ThreadRecord;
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
  const [lastOpened, setLastOpened] = useState(record);
  const [placing, setPlacing] = useState(record);
  if (drawnRecord !== record) {
    setDrawnRecord(record);
    setPlacing(record);
    if (record !== undefined) {
      setLastOpened(record);
      setNewThread(false);
    }
  }
  const [sent, setSent] = useState<Message>();
  const listPath = buildIssuePath({ key: issue.key, kind: "threads" });
  const held =
    record === undefined
      ? undefined
      : (lists.records.get(record) ??
        (sent?.id === record ? threadRecords({ message: sent, replies: null })[0] : undefined));
  const lookup = useThreadLookup(
    issue.key,
    record,
    held !== undefined ? true : lists.settled && !lists.reading ? false : undefined
  );
  const found = held ?? (lookup.kind === "found" ? lookup.record : undefined);
  const lastDrawn = useRef<DrawnRecord | undefined>(undefined);
  const kept =
    found === undefined && lookup.kind === "reading" && lastDrawn.current?.record.id === record
      ? lastDrawn.current
      : undefined;
  const opened = found ?? kept?.record;
  const thread: readonly ThreadRecord[] =
    kept?.thread ??
    (opened === undefined
      ? []
      : held === undefined && lookup.kind === "found"
        ? lookup.thread
        : [...lists.records.values()].filter((one) => one.thread === opened.thread));
  useLayoutEffect(() => {
    lastDrawn.current = opened === undefined ? undefined : { record: opened, thread };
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
  const lost = useErrorControl(useCachedReads("hashes" in lookup ? lookup.hashes : []));
  const unread = useRef(false);
  useLayoutEffect(() => {
    unread.current = lookup.kind === "failed";
  });
  const noThread = useCallback(
    (line: HTMLParagraphElement | null) => {
      missing.current = line;
      const left = unread.current ? undefined : lost(line);
      return () => {
        missing.current = null;
        left?.();
      };
    },
    [lost]
  );
  if (opened !== undefined && !marking) setMarking(true);
  useQuery({
    ...myRepliesOwnerQuery({ issue: issue.key }),
    ...EVENT_FRESH,
    enabled: marking && human,
  });
  const list = useRef<HTMLDivElement>(null);
  const newThreadButton = useRef<HTMLButtonElement>(null);
  const lastOpenedLink = useRef<HTMLAnchorElement>(null);
  const closed = useRef<RefObject<HTMLElement | null>>(undefined);
  const close = () => {
    closed.current = record === undefined ? newThreadButton : lastOpenedLink;
    setNewThread(false);
    if (record !== undefined) navigate(listPath);
  };
  useLayoutEffect(() => {
    if (open || closed.current === undefined) return;
    const opener = closed.current;
    closed.current = undefined;
    const drawn = list.current;
    if (drawn === null || !focusLost()) return;
    const landing = opener.current ?? firstFocusableIn(drawn, () => true);
    if (landing !== undefined) landWhole(landing);
  });
  useKeymap("issue", [
    {
      effect: "moves the reader",
      id: "threads-close-record",
      keys: "Escape",
      label: THREADS_WORDS.close_record,
      palette: false,
      run: close,
      when: () => record !== undefined,
    },
  ]);

  const main = (
    <div className="flex min-w-0 flex-1 flex-col gap-3" data-thread-main="" ref={column}>
      {wide ? null : (
        <button
          className={`self-start rounded-lg border px-3 py-1 text-sm font-medium ${focusVisibleRing} ${pageLineBorder} ${pageMutedText}`}
          data-thread-back=""
          onClick={close}
          type="button"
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
            ref={noThread}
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
            retryRef={lost}
            retrying={lookup.retrying}
          />
        ) : null
      ) : newThread ? (
        <NewMessageThread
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
          ref={list}
          {...focusGoesTo("[data-thread-back]")}
        >
          <ThreadList
            issue={issue}
            lastOpened={lastOpened}
            lastOpenedLink={lastOpenedLink}
            lists={lists}
            newThread={newThreadButton}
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
