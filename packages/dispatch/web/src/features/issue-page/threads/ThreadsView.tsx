import { useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { myRepliesOwnerQuery } from "../../../api/queries";
import type { Message } from "../../../api/types";
import { firstFocusableIn, focusNoScroll } from "../../../components/focus-place";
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
import { HANDOFF_PARAM, HandoffLinks, ThreadHandoff } from "./ThreadHandoffs";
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
  issueTab = false,
  route,
}: SlotProps & {
  readonly addressActs?: RefObject<AbortController | undefined>;
  readonly issueTab?: boolean;
}): ReactNode {
  const { hash, search, state } = useLocation();
  const navigate = useNavigate();
  const { record } = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const handoffId =
    issueTab && record === undefined
      ? (new URLSearchParams(search).get(HANDOFF_PARAM) ?? undefined)
      : undefined;
  const wide = useMediaQuery(SIDE_BY_SIDE_QUERY);
  const lists = useThreadLists(issue);
  const [newThread, setNewThread] = useState(false);
  const [handoffsOpen, setHandoffsOpen] = useState(false);
  const [drawnHandoff, setDrawnHandoff] = useState(handoffId);
  if (drawnHandoff !== handoffId) {
    setDrawnHandoff(handoffId);
    if (handoffId !== undefined) setNewThread(false);
  }
  const [drawnRecord, setDrawnRecord] = useState(record);
  const [placing, setPlacing] = useState(record);
  if (drawnRecord !== record) {
    setDrawnRecord(record);
    setPlacing(record);
    if (record !== undefined) setNewThread(false);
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
  const hasAddress = record !== undefined || handoffId !== undefined;
  const open = hasAddress || newThread;
  const keepHandoffList = handoffId !== undefined && handoffsOpen;
  const handoffOpener = useRef<
    { readonly link: HTMLAnchorElement; readonly top: number } | undefined
  >(undefined);
  useLayoutEffect(() => {
    if (record !== undefined || newThread) {
      handoffOpener.current = undefined;
      return;
    }
    if (handoffId !== undefined) return;
    const opener = handoffOpener.current;
    // Forward can return to the same detail without a second press on its link.
    if (opener?.link.isConnected !== true) return;
    const page = document.scrollingElement;
    if (page !== null) page.scrollTop += opener.link.getBoundingClientRect().top - opener.top;
    focusNoScroll(opener.link);
  }, [handoffId, newThread, record]);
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
      when: () => hasAddress,
    },
  ]);

  const main = (
    <div className="flex min-w-0 flex-1 flex-col gap-3" data-thread-main="" ref={column}>
      {wide ? null : (
        <button
          className={`self-start rounded-lg border px-3 py-1 text-sm font-medium ${focusVisibleRing} ${pageLineBorder} ${pageMutedText}`}
          onClick={() => {
            setNewThread(false);
            if (hasAddress) navigate(listPath);
          }}
          type="button"
          {...pageChrome}
        >
          {THREADS_WORDS.back_to_list}
        </button>
      )}
      {handoffId !== undefined ? (
        <ThreadHandoff addressActs={addressActs} handoffId={handoffId} issueKey={issue.key} />
      ) : record !== undefined ? (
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
      {wide || !open || keepHandoffList ? (
        <div
          className={wide ? "w-[340px] min-w-0 shrink-0" : "w-full min-w-0"}
          hidden={!wide && open}
        >
          <ThreadList
            issue={issue}
            lists={lists}
            onNewThread={() => {
              setNewThread(true);
              if (hasAddress) navigate(listPath);
            }}
          />
          {issueTab ? (
            <HandoffLinks
              issueKey={issue.key}
              onOpen={(link) => {
                handoffOpener.current = { link, top: link.getBoundingClientRect().top };
              }}
              onToggle={(expanded) => {
                if (!expanded) handoffOpener.current = undefined;
                setHandoffsOpen(expanded);
              }}
              open={handoffsOpen}
            />
          ) : null}
        </div>
      ) : null}
      {wide || open ? main : null}
    </section>
  );
}
