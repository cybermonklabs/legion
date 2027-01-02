import type { IssueSummary } from "@legion/contracts";
import { MAX_ISSUE_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";
import {
  hashKey,
  type InfiniteData,
  keepPreviousData,
  type MutationKey,
  replaceEqualDeep,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { api } from "../../api/client";
import type { IssuePage } from "../../api/issue-pages";
import { agentCommentsQuery } from "../../api/queries";
import { MultiSelect } from "../../components/MultiSelect";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import type { Sending } from "../../hooks/useSending";
import { useSettled } from "../../hooks/useSettled";
import { focusIsLoose, focusOnDocument } from "../../lib/roving";
import { textPrimaryOnSurface } from "../../theme/classes";
import { borderDefault } from "../../theme/shell-classes";
import type {
  ComposerOwner,
  ListedReplies,
  ReplyParent,
  ReplyTarget,
} from "../conversation/composer-model";
import { composerSend, useHeldSends } from "../conversation/held-sends";
import { type HostDraft, MentionComposer } from "../conversation/MentionComposer";
import { PendingSendTurn } from "../conversation/PendingSendTurn";
import { useSessionSends } from "../conversation/useSessionSends";
import { inboxThreadSentBy } from "../inbox/inbox-row";
import type { AgentRow } from "../refs/agent-registry";
import { SEARCH_DEBOUNCE_MS } from "../refs/useRefPicker";
import { useInHeldFoot } from "../threads/held-foot-context";
import { LateStatus } from "../writes/LateStatus";
import { useWriteSelection, useWrites } from "../writes/useWrites";
import { ofKind } from "../writes/write-kind";
import { isLive, type Write } from "../writes/write-rows";
import {
  AGENT_ROW_SELECTOR,
  ISSUE_LIST_MARKS,
  ISSUE_PICKER_SELECTOR,
  issuePanelOf,
  issueSearchOf,
} from "./keyboard";

export interface AgentReply {
  readonly owner: ComposerOwner;
  readonly target: ReplyTarget;
}

export function agentSendKey(sessionID: string): MutationKey {
  return ["agent-composer", sessionID];
}

export function AgentMessageComposer({
  agent,
  heldSend,
  hold,
  hostDraft: keptDraft,
  hostIssue,
  listed,
  onCancelReply,
  onClose,
  onSent,
  queueBlocker = false,
  readPending = false,
  replyParent,
  replyTo,
  sendKey,
  standing = false,
  thread,
}: {
  agent: AgentRow;
  heldSend?: boolean;
  hold: Sending;
  hostDraft?: HostDraft;
  hostIssue?: { key: string; onPick: (key: string) => void };
  listed?: ListedReplies;
  onCancelReply: () => void;
  onClose: () => void;
  onSent?: (answer: unknown) => void;
  queueBlocker?: boolean;
  readPending?: boolean;
  replyParent?: ReplyParent;
  replyTo: AgentReply | null;
  sendKey: MutationKey;
  standing?: boolean;
  thread?: ReadonlySet<string>;
}): ReactNode {
  const queryClient = useQueryClient();
  const store = useHeldSends();
  const { sending, sendingNow } = hold;
  const inHeldFoot = useInHeldFoot();
  const [ownIssueKey, setOwnIssueKey] = useState(() => {
    const held = store.get(sendKey)?.request;
    return held?.replyTo === null && held.owner.kind === "issue" ? held.owner.issueKey : "";
  });
  const issueKey = hostIssue?.key ?? ownIssueKey;
  const box = useRef<HTMLDivElement>(null);
  const form = useRef<HTMLDivElement>(null);
  const sentHere = useLeavingWatch();
  const refocusWatcher = useRef<MutationObserver | null>(null);
  const watchFromAct = () => {
    if (!sendingNow()) sentHere.start(true, (node) => form.current?.contains(node) === true);
  };
  const refocusComposer = () => {
    const field = box.current?.querySelector("textarea");
    if (field === null || field === undefined) return;
    const takeBack = () => {
      if (sentHere.take() !== undefined && focusIsLoose(form.current)) field.focus();
    };
    refocusWatcher.current?.disconnect();
    if (!field.matches(":disabled")) {
      takeBack();
      return;
    }
    const watcher = new MutationObserver(() => {
      if (field.matches(":disabled")) return;
      watcher.disconnect();
      takeBack();
    });
    watcher.observe(field.closest("fieldset") ?? field, { attributeFilter: ["disabled"] });
    refocusWatcher.current = watcher;
  };
  useEffect(
    () => () => {
      refocusWatcher.current?.disconnect();
    },
    []
  );
  const [commits, setCommits] = useState(0);
  const commitIssue = (value: string) => {
    if (hostIssue === undefined) setOwnIssueKey(value);
    else hostIssue.onPick(value);
    setCommits((count) => count + 1);
  };

  const composerOwner: ComposerOwner =
    replyTo?.owner ??
    (issueKey === ""
      ? { kind: "session", sessionId: agent.session_id }
      : { issueKey, kind: "issue" });
  const useDirectChannel = composerOwner.kind === "session";

  return (
    <div className={inHeldFoot ? undefined : `mt-3 border-t pt-3 ${borderDefault}`} ref={box}>
      {replyTo === null ? (
        <AgentIssuePicker
          box={box}
          issueKey={issueKey}
          onPick={commitIssue}
          sending={sending}
          sendingNow={sendingNow}
        />
      ) : null}
      {queueBlocker ? (
        useDirectChannel && <SessionQueueBlocker sendKey={sendKey} sessionId={agent.session_id} />
      ) : (
        <OtherSessionSends sendKey={sendKey} sessionId={agent.session_id} thread={thread} />
      )}
      <div
        className="contents"
        onClickCapture={watchFromAct}
        onKeyDownCapture={watchFromAct}
        ref={form}
      >
        <MentionComposer
          box="agents-row-composer"
          seedMentions={
            useDirectChannel || replyTo !== null
              ? undefined
              : [{ target: `session:${agent.session_id}`, title: agent.title || agent.session_id }]
          }
          heldSend={heldSend}
          hostDraft={keptDraft}
          inline={inHeldFoot}
          listed={listed}
          mutationKey={sendKey}
          onCancelReply={onCancelReply}
          onClose={(byReader) => {
            if (byReader) onClose();
          }}
          onSent={(answer) => {
            onCancelReply();
            if (!useDirectChannel) {
              void queryClient.invalidateQueries({
                queryKey: agentCommentsQuery(agent.session_id).queryKey,
              });
            }
            if (inboxThreadSentBy(sendKey) === undefined) refocusComposer();
            onSent?.(answer);
          }}
          owner={composerOwner}
          ownMoves={commits}
          readPending={readPending}
          replyParent={replyParent}
          replyTo={replyTo?.target ?? null}
          standing={standing}
        />
      </div>
    </div>
  );
}

function SessionQueueBlocker({
  sendKey,
  sessionId,
}: {
  sendKey: MutationKey;
  sessionId: string;
}): ReactNode {
  const writes = useWrites();
  const name = hashKey(sendKey);
  const target = `session:${sessionId}`;
  const late = useWriteSelection(`compose-blocker:${target}:${name}`, [{ target }], (rows) => {
    let first: Write | undefined;
    let waiting: Write | undefined;
    for (const row of rows) {
      if (row.target !== target || !isLive(row)) continue;
      if (first === undefined || row.joined < first.joined) first = row;
      if (row.status !== "queued") continue;
      const send = ofKind(row, composerSend);
      if (send !== undefined && hashKey(send.detail.mutationKey) === name) waiting = row;
    }
    return first?.status === "late" && waiting !== undefined && first.joined < waiting.joined
      ? first
      : undefined;
  });
  if (late === undefined) return null;
  return (
    <LateStatus
      onStop={() => writes.stop(late.id)}
      stopping={late.stopping}
      text={
        late.kind === composerSend.name
          ? "Waiting for an earlier message to this agent."
          : "Waiting for an earlier change to this session."
      }
      tone={textPrimaryOnSurface}
    />
  );
}

function OtherSessionSends({
  sendKey,
  sessionId,
  thread,
}: {
  sendKey: MutationKey;
  sessionId: string;
  thread: ReadonlySet<string> | undefined;
}): ReactNode {
  const sends = useSessionSends(sessionId);
  const ownName = hashKey(sendKey);
  return sends.pending
    .filter(
      (held) =>
        hashKey(held.mutationKey) !== ownName &&
        (thread === undefined ||
          (held.request.replyTo !== null && thread.has(held.request.replyTo.id)))
    )
    .map((held) => <PendingSendTurn held={held} key={held.id} sends={sends} />);
}

const ISSUE_ROWS = 50;
const ISSUE_TEXT_MAX = 200;

const chosenIssueKey = (issueKey: string) => ["agents", "issue-picker", "chosen", issueKey];

type IssueChoicePages = InfiniteData<IssuePage, string>;

const rowsIn = ({ items }: IssuePage): readonly IssueSummary[] => items ?? [];

function inFewestPages(held: unknown, answer: unknown): unknown {
  const read = answer as IssueChoicePages;
  const pages: IssuePage[] = [];
  const pageParams: string[] = [];
  for (const [at, page] of read.pages.entries()) {
    const last = pages.pop();
    const items = [...(last === undefined ? [] : rowsIn(last)), ...rowsIn(page)];
    if (last !== undefined && items.length <= MAX_ISSUE_PAGE_LIMIT) {
      pages.push({ ...page, items });
      continue;
    }
    if (last !== undefined) pages.push(last);
    pages.push(page);
    pageParams.push(read.pageParams[at] ?? "");
  }
  return replaceEqualDeep(held, { pageParams, pages });
}

const foldLabel = (label: string) => label.trim().toLowerCase();

function askedText(typed: string): string {
  const [beforeDot = "", ...afterDot] = typed.split("·");
  const key = beforeDot.trim();
  const title = afterDot.join("·").trim();
  return [...(title.length > key.length ? title : key)].slice(0, ISSUE_TEXT_MAX).join("");
}

function useIssueChoices(open: boolean, issueKey: string) {
  const queryClient = useQueryClient();
  const [typed, setTyped] = useState("");
  const [atEnd, setAtEnd] = useState(false);
  const asked = askedText(typed);
  const text = useSettled(asked, asked === "" ? 0 : SEARCH_DEBOUNCE_MS);
  const list = useInfiniteQuery({
    enabled: open,
    initialPageParam: "",
    placeholderData: keepPreviousData,
    structuralSharing: inFewestPages,
    queryFn: ({ pageParam, queryKey, signal }) => {
      if (pageParam !== "") return api.nextIssuePage(pageParam, { signal });
      const [first] = queryClient.getQueryData<IssueChoicePages>(queryKey)?.pages ?? [];
      const limit = Math.max(ISSUE_ROWS, first === undefined ? 0 : rowsIn(first).length);
      return api.listIssuePage(
        { open: true, sort: "status", limit, ...(text === "" ? {} : { q: text }) },
        { signal }
      );
    },
    getNextPageParam: ({ next }) => next,
    queryKey: ["agents", "issue-picker", "list", text],
  });
  const chosen = useQuery({
    enabled: open && issueKey !== "",
    queryFn: async ({ signal }) => {
      const page = await api.listIssuePage(
        { key: [issueKey], open: true, sort: "status", limit: 1 },
        { signal }
      );
      return page.items?.[0] ?? null;
    },
    queryKey: chosenIssueKey(issueKey),
  });
  const rows = useMemo(
    () => new Map((list.data?.pages ?? []).flatMap(rowsIn).map((issue) => [issue.key, issue])),
    [list.data]
  );
  const closed = chosen.data === null;
  const labelOf = (key: string): string => {
    if (key === "") return "No issue";
    if (key === issueKey && closed) return `${key} (closed)`;
    const issue = rows.get(key) ?? (key === issueKey ? chosen.data : undefined);
    return issue == null ? key : `${key} · ${issue.title}`;
  };
  const options =
    !open || list.isPending
      ? []
      : ["", ...(issueKey === "" || rows.has(issueKey) ? [] : [issueKey]), ...rows.keys()];
  const needle = foldLabel(typed);
  const shown = options.filter((key) => foldLabel(labelOf(key)).includes(needle)).length;
  const waits = asked !== text || list.isPlaceholderData;
  const readsOn =
    open && !waits && list.hasNextPage && (atEnd || (shown < ISSUE_ROWS && !list.isError));
  useEffect(() => {
    if (!readsOn || list.isFetching) return;
    setAtEnd(false);
    void list.fetchNextPage();
  }, [list.fetchNextPage, list.isFetching, readsOn]);
  return {
    answer: list.data,
    chosenLabel: issueKey === "" || closed ? labelOf(issueKey) : issueKey,
    isError: list.isError,
    labelOf,
    onScrollEnd:
      !waits && list.hasNextPage && !list.isFetchingNextPage ? () => setAtEnd(true) : undefined,
    options,
    pick: (key: string) => {
      const issue = rows.get(key);
      if (issue === undefined) return;
      const held = queryClient.getQueryState<IssueSummary | null>(chosenIssueKey(key));
      const heldIsNewer =
        held?.data == null
          ? held !== undefined && held.dataUpdatedAt > list.dataUpdatedAt
          : held.data.last_seq > issue.last_seq;
      if (heldIsNewer) return;
      queryClient.setQueryData(chosenIssueKey(key), issue, { updatedAt: list.dataUpdatedAt });
    },
    reading: list.isPending || waits || readsOn || list.isFetchingNextPage,
    search: (words: string) => {
      setTyped(words);
      setAtEnd(false);
    },
  };
}

export function AgentIssuePicker({
  box,
  issueKey,
  onPick,
  sending,
  sendingNow,
}: {
  box: RefObject<HTMLElement | null>;
  issueKey: string;
  onPick: (key: string) => void;
  sending: boolean;
  sendingNow: () => boolean;
}): ReactNode {
  const [issuePickerOpen, setIssuePickerOpen] = useState(false);
  const [handOff, setHandOff] = useState<{ readonly to: "field" | "row" } | null>(null);
  useLayoutEffect(() => {
    if (handOff === null) return;
    if (handOff.to === "field") box.current?.querySelector("textarea")?.focus();
    else box.current?.closest<HTMLElement>(AGENT_ROW_SELECTOR)?.focus();
  }, [box, handOff]);
  const issues = useIssueChoices(issuePickerOpen, issueKey);
  const opened = useLeavingWatch();
  useEffect(() => {
    if (!issuePickerOpen) {
      opened.take();
      return;
    }
    if (issues.answer === undefined || opened.held() === undefined) return;
    const toggle = box.current?.querySelector(ISSUE_PICKER_SELECTOR) ?? null;
    const search = toggle === null ? null : issueSearchOf(toggle);
    if (search === null) return;
    const active = document.activeElement;
    const openedOn =
      focusOnDocument() || active === box.current?.closest(AGENT_ROW_SELECTOR) || active === toggle;
    if (!openedOn) return;
    opened.take();
    search.focus();
  }, [box, issuePickerOpen, issues.answer, opened]);

  return (
    <MultiSelect
      disabled={sending}
      emptyMessage="No issue matches that."
      error={issues.isError ? "Could not load issues." : null}
      focusOnOpen={issues.answer !== undefined}
      label="Issue"
      loadingMessage={issues.reading ? "Loading issues…" : undefined}
      marks={ISSUE_LIST_MARKS}
      mode="single"
      normalizeValue={foldLabel}
      onOpenChange={(open, closedBy) => {
        if (open && !sendingNow()) {
          setIssuePickerOpen(true);
          opened.start(true, (node) => {
            const toggle = box.current?.querySelector(ISSUE_PICKER_SELECTOR) ?? null;
            const panel = toggle === null ? null : issuePanelOf(toggle);
            return (
              node === box.current?.closest(AGENT_ROW_SELECTOR) ||
              toggle?.contains(node) === true ||
              panel?.contains(node) === true
            );
          });
          return;
        }
        issues.search("");
        if (open) return;
        setIssuePickerOpen(false);
        if (closedBy === "escape") setHandOff({ to: "row" });
      }}
      onPick={(value) => {
        if (sendingNow()) return;
        issues.pick(value);
        onPick(value);
        setHandOff({ to: "field" });
      }}
      onQueryChange={issues.search}
      onScrollEnd={issues.onScrollEnd}
      open={issuePickerOpen}
      optionLabel={issues.labelOf}
      options={issues.options}
      searchLabel="Issue"
      triggerAriaLabel="Choose issue"
      value={issueKey}
    >
      Issue: {issues.chosenLabel}
    </MultiSelect>
  );
}
