import { useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { myRepliesOwnerQuery } from "../../../api/queries";
import type { Message } from "../../../api/types";
import { useIsHuman } from "../../../hooks/useIsHuman";
import { focusVisibleRing, pageLineBorder, pageMutedText } from "../../../theme/shell-classes";
import { useHeldSendsUnder } from "../../conversation/held-sends";
import { buildIssuePath } from "../../refs/page-routes";
import { EVENT_FRESH } from "../../refs/reference-target";
import { useKeymap } from "../../shell/keymap";
import { useMediaQuery } from "../../shell/useDialog";
import { issueAddress } from "../issue-address";
import { pageChrome } from "../page-structure";
import { ANSWER_LINES, EMPTY_STATE_LINES, PRESET_NAMES, THREADS_WORDS } from "../page-words";
import type { SlotProps } from "../slot-props";
import { FailedReadLine } from "../slots/failed-read-line";
import { NewThread } from "./NewThread";
import { heldRootKind, RootPostBox, type RootPostKind, rootPostKey } from "./RootPostBox";
import { HandoffLinks, ThreadHandoff } from "./ThreadHandoffs";
import { ThreadList, useThreadLists } from "./ThreadList";
import { OpenedRecord } from "./ThreadRecord";
import { focusedEntry, recordChoice } from "./thread-address";
import { useThreadLookup } from "./thread-lookup";
import { type ThreadRecord, threadRecords } from "./thread-records";

const SIDE_BY_SIDE_QUERY = "(min-width: 64rem)";

interface DrawnRecord {
  readonly address: string | undefined;
  readonly record: ThreadRecord;
  readonly thread: readonly ThreadRecord[];
}

export function ThreadsView({
  addressActs,
  addressedEntry,
  issue,
  route,
  defaultPage = false,
  visible = true,
}: SlotProps & {
  readonly addressActs?: RefObject<AbortController | undefined>;
  readonly addressedEntry?: string | undefined;
  readonly defaultPage?: boolean;
  readonly visible?: boolean;
}): ReactNode {
  const { hash, search, state } = useLocation();
  const navigate = useNavigate();
  const record =
    addressedEntry ?? issueAddress(route, search, hash, primarySpec(issue)?.slug).record;
  const handoffId = defaultPage && route.kind === "handoff" ? route.handoffId : undefined;
  const wide = useMediaQuery(SIDE_BY_SIDE_QUERY);
  const lists = useThreadLists(issue);
  const [newThread, setNewThread] = useState(false);
  const heldRoot = useHeldSendsUnder(rootPostKey(issue.key));
  const [rootPost, setRootPost] = useState<RootPostKind | undefined>(() =>
    defaultPage ? heldRootKind(heldRoot) : undefined
  );
  const [drawnRecord, setDrawnRecord] = useState(record);
  const [placing, setPlacing] = useState(record);
  if (drawnRecord !== record) {
    setDrawnRecord(record);
    setPlacing(record);
    if (record !== undefined) {
      setNewThread(false);
      setRootPost(undefined);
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
    held !== undefined ? true : lists.settled && !lists.reading ? false : undefined,
    addressedEntry !== undefined &&
      (route.kind === "ask" || route.kind === "comment" || route.kind === "message")
      ? route.kind
      : undefined
  );
  const found = held ?? (lookup.kind === "found" ? lookup.record : undefined);
  const lastDrawn = useRef<DrawnRecord | undefined>(undefined);
  const kept =
    found === undefined && lookup.kind === "reading" && lastDrawn.current?.address === record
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
    lastDrawn.current =
      opened === undefined ? undefined : { address: record, record: opened, thread };
  });
  if (placing !== undefined && opened !== undefined) {
    setPlacing(undefined);
    const drawn = lists.view.rows?.some((one) => one.id === opened.id) === true;
    const under = recordChoice(opened, issue.project);
    if (!drawn && under !== lists.choice) lists.choose(under);
  }
  const hasAddress = record !== undefined || handoffId !== undefined;
  const open = hasAddress || newThread || rootPost !== undefined;
  const human = useIsHuman({ freshness: EVENT_FRESH });
  const [marking, setMarking] = useState(false);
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
      when: () => visible && hasAddress,
    },
  ]);

  const main = (
    <div className="flex min-w-0 flex-1 flex-col gap-3" data-thread-main="">
      {wide ? null : (
        <button
          className={`self-start rounded-lg border px-3 py-1 text-sm font-medium ${focusVisibleRing} ${pageLineBorder} ${pageMutedText}`}
          onClick={() => {
            setNewThread(false);
            setRootPost(undefined);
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
            defaultPage={defaultPage}
            focus={addressedEntry ?? focusedEntry(state)}
            issue={issue}
            key={opened.id}
            record={opened}
            {...(addressActs === undefined ? {} : { addressActs })}
            thread={thread}
          />
        ) : lookup.kind === "missing" ? (
          <p className={`text-sm ${pageMutedText}`} {...pageChrome}>
            {ANSWER_LINES.threads_not_found}
          </p>
        ) : lookup.kind === "failed" ? (
          <FailedReadLine
            message={ANSWER_LINES.threads_unreadable}
            onRetry={lookup.retry}
            retrying={false}
          />
        ) : null
      ) : rootPost !== undefined ? (
        <RootPostBox
          closed={issue.closed_at !== null}
          issueKey={issue.key}
          key={rootPost}
          kind={rootPost}
          onClose={() => setRootPost(undefined)}
        />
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
        <div className={wide ? "w-[340px] min-w-0 shrink-0" : "w-full min-w-0"}>
          {defaultPage ? (
            <div className="mb-3 flex flex-wrap gap-2 text-sm" {...pageChrome}>
              {(["comment", "ask"] as const).map((kind) =>
                kind === "ask" && issue.closed_at !== null ? null : (
                  <button
                    className={`rounded-lg border px-3 py-2 ${focusVisibleRing} ${pageLineBorder}`}
                    key={kind}
                    onClick={() => {
                      setNewThread(false);
                      setRootPost(kind);
                      if (hasAddress) navigate(listPath);
                    }}
                    type="button"
                  >
                    {kind === "ask" ? THREADS_WORDS.new_question : THREADS_WORDS.new_comment}
                  </button>
                )
              )}
            </div>
          ) : null}
          <ThreadList
            issue={issue}
            lists={lists}
            onNewThread={() => {
              setNewThread(true);
              setRootPost(undefined);
              if (hasAddress) navigate(listPath);
            }}
          />
          {defaultPage ? <HandoffLinks issueKey={issue.key} /> : null}
        </div>
      ) : null}
      {wide || open ? main : null}
    </section>
  );
}
