import { hashKey, type MutationKey, useQuery, useQueryClient } from "@tanstack/react-query";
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
import { agentMessagesQuery } from "../../api/queries";
import { MultiSelect } from "../../components/MultiSelect";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import type { Sending } from "../../hooks/useSending";
import { textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonHoverBorder,
  secondaryButtonText,
} from "../../theme/shell-classes";
import type { ListedReplies, ReplyParent, ReplyTarget } from "../conversation/composer-model";
import { composerSend, useHeldSends } from "../conversation/held-sends";
import { type HostDraft, MentionComposer } from "../conversation/MentionComposer";
import { PendingSendTurn } from "../conversation/PendingSendTurn";
import { useSessionSends } from "../conversation/useSessionSends";
import { inboxThreadSentBy } from "../inbox/inbox-row";
import type { AgentRow } from "../refs/agent-registry";
import { focusIsLoose, focusOnDocument } from "../shell/roving";
import { useInHeldFoot } from "../threads/held-foot-context";
import { LateStatus } from "../writes/LateStatus";
import { isLive, ofKind, useWriteSelection, useWrites, type Write } from "../writes/write-store";
import {
  AGENT_ROW_SELECTOR,
  ISSUE_LIST_MARKS,
  ISSUE_PICKER_SELECTOR,
  issuePanelOf,
  issueSearchOf,
} from "./keyboard";

export interface AgentReply {
  readonly issueKey: string | null;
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

  const replyIssueKey = replyTo?.issueKey;
  const useDirectChannel =
    replyIssueKey === null || (replyIssueKey === undefined && issueKey === "");
  const composerOwner = useDirectChannel
    ? { kind: "session" as const, sessionId: agent.session_id }
    : { issueKey: replyIssueKey ?? issueKey, kind: "issue" as const };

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
            useDirectChannel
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
                queryKey: agentMessagesQuery(agent.session_id).queryKey,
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
  const issues = useQuery({
    enabled: issuePickerOpen,
    queryFn: () => api.listIssues({ open: true }),
    queryKey: ["agents", "issue-picker"],
  });
  const titles = useMemo(
    () => new Map((issues.data ?? []).map((issue) => [issue.key, issue.title])),
    [issues.data]
  );
  const committedClosed = issueKey !== "" && issues.data !== undefined && !titles.has(issueKey);
  const committedLabel = committedClosed ? `${issueKey} (closed)` : issueKey;
  const issueOptions =
    !issuePickerOpen || issues.isPending
      ? []
      : ["", ...(committedClosed ? [issueKey] : []), ...titles.keys()];
  const opened = useLeavingWatch();
  useEffect(() => {
    if (!issuePickerOpen) {
      opened.take();
      return;
    }
    if (issues.data === undefined || opened.held() === undefined) return;
    const toggle = box.current?.querySelector(ISSUE_PICKER_SELECTOR) ?? null;
    const search = toggle === null ? null : issueSearchOf(toggle);
    if (search === null) return;
    const active = document.activeElement;
    const openedOn =
      focusOnDocument() || active === box.current?.closest(AGENT_ROW_SELECTOR) || active === toggle;
    if (!openedOn) return;
    opened.take();
    search.focus();
  }, [box, issuePickerOpen, issues.data, opened]);

  return (
    <MultiSelect
      disabled={sending}
      emptyMessage={issues.isPending ? "Loading issues…" : "No issue matches that."}
      error={issues.isError ? "Could not load issues." : null}
      focusOnOpen={issues.data !== undefined}
      label="Issue"
      marks={ISSUE_LIST_MARKS}
      mode="single"
      onOpenChange={(open, closedBy) => {
        if (open) {
          if (!sendingNow()) {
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
          }
          return;
        }
        setIssuePickerOpen(false);
        if (closedBy === "escape") setHandOff({ to: "row" });
      }}
      onPick={(value) => {
        if (sendingNow()) return;
        onPick(value);
        setHandOff({ to: "field" });
      }}
      open={issuePickerOpen}
      optionLabel={(key) =>
        key === ""
          ? "No issue"
          : key === issueKey && committedClosed
            ? committedLabel
            : `${key} · ${titles.get(key)}`
      }
      options={issueOptions}
      searchLabel="Issue"
      triggerAriaLabel="Choose issue"
      triggerClassName={`min-h-11 rounded-lg border px-3 text-sm font-medium disabled:cursor-not-allowed ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText}`}
      value={issueKey}
    >
      Issue: {issueKey === "" ? "No issue" : committedLabel}
    </MultiSelect>
  );
}
