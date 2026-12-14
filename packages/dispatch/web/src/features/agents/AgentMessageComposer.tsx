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

import { agentMessagesQuery } from "../../api/queries";
import { drawsFailure } from "../../api/read-failure";
import { readerOf } from "../../api/read-purpose";
import { MultiSelect } from "../../components/MultiSelect";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import type { Sending } from "../../hooks/useSending";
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
import { StopTrying } from "../writes/StopTrying";
import { isLive, ofKind, useWriteSelection, useWrites, type Write } from "../writes/write-store";
import {
  AGENT_ROW_SELECTOR,
  ISSUE_LIST_MARKS,
  ISSUE_PICKER_SELECTOR,
  issuePanelOf,
  issueSearchOf,
} from "./keyboard";

/** A reply the agent composer answers: the quoted message and the conversation it belongs to
 *  (an issue, or none), which decides the route the reply is created through. */
export interface AgentReply {
  readonly issueKey: string | null;
  readonly target: ReplyTarget;
}

/** The name of an agent row's send, which names the session it is held for: the row reads it
 *  (`useSending`) to hold what a message on its way has already fixed - the picker and the Reply
 *  buttons - and the composer names its send with it, so the two keys cannot drift apart. A row
 *  that mounts again while its send is out, or after it was refused - the reader came back to the
 *  page - shows that send (`useComposerSend`), and holds for it. The Inbox's thread box names its
 *  send by its thread instead (`threadSendKey` in ThreadBody.tsx): two threads can be one
 *  session's, and each holds its own reply. */
export function agentSendKey(sessionID: string): MutationKey {
  return ["agent-composer", sessionID];
}

/**
 * An agent row's composer: the issue picker and the `MentionComposer` it addresses. The row keeps
 * it mounted from its first open on, collapsed or moved, so an unsent draft, the issue picked and
 * its uploads stay with it; a send it has out, and that send's refusal, are the held-send store's,
 * which keeps them for the session whatever unmounts the row.
 */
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
  replyParent,
  replyTo,
  sendKey,
  standing = false,
  thread,
}: {
  agent: AgentRow;
  /** Holds the composer's Send through the server's answer (`MentionComposer`'s `heldSend`). */
  heldSend?: boolean;
  /** The row's hold on that send (`useSending(sendKey)`): while it is out the message is
   *  addressed, so the picker holds until it lands, from Send's own task on. The send's request is
   *  frozen at Send either way. */
  hold: Sending;
  /** The Inbox dialog keeps the reader's draft when the recipient selection changes. */
  hostDraft?: HostDraft;
  /** The Inbox dialog keeps the picked issue when its recipients change. */
  hostIssue?: { key: string; onPick: (key: string) => void };
  /** The messages of the session's conversation the row lists (`MentionComposer`'s `listed`),
   *  or none where its host has not read them, or where the box answers only its own thread's
   *  newest message (`standing`), which leaves the page with the box. */
  listed?: ListedReplies;
  onCancelReply: () => void;
  /** One level out of the composer: the row it belongs to takes focus. The composer calls it on
   *  Escape from an untouched draft and on Discard - and also right after a successful send,
   *  which is NOT one level out; that case is filtered below. */
  onClose: () => void;
  /** Told that a send landed, with Dispatch's answer: the message to the session, or the comment
   *  on the issue picked that mentions it. */
  onSent?: (answer: unknown) => void;
  /** In Compose, offer Stop trying for a late session write ahead of this box's direct send. */
  queueBlocker?: boolean;
  /** The message `replyTo` quotes, as the host's read of the session's exchanges holds it now:
   *  its quote says the message is deleted or edited (`MentionComposer`'s `replyParent`). */
  replyParent?: ReplyParent;
  replyTo: AgentReply | null;
  /** The composer's send name: the Agents row's, the Inbox thread's or the open dialog's. */
  sendKey: MutationKey;
  /** The reply target is this box's standing address rather than a Reply the reader pressed,
   *  so the box takes no focus of its own (`MentionComposer`'s `standing`): what the Inbox
   *  column's thread box is, mounted again for every row the reader steps onto. */
  standing?: boolean;
  /** The ids of the messages of the one thread this box answers, where it is a thread's box (the
   *  Inbox's): of the session's other sends it shows only those answering one of them, since a
   *  send into another thread, or a message of its own, is not this thread's. */
  thread?: ReadonlySet<string>;
}): ReactNode {
  const queryClient = useQueryClient();
  const store = useHeldSends();
  const { sending, sendingNow } = hold;
  // The issue a held send is addressed to - out, or refused - is the one the picker names when
  // the row mounts again, so what the toggle says and where Retry sends stay one issue. A pick
  // made over a refusal carries it to the issue picked (`ownMoves` below), so that is the one.
  const [ownIssueKey, setOwnIssueKey] = useState(() => {
    const held = store.get(sendKey)?.request;
    return held?.replyTo === null && held.owner.kind === "issue" ? held.owner.issueKey : "";
  });
  const issueKey = hostIssue?.key ?? ownIssueKey;
  // `MentionComposer` calls `onSent` and then `onClose` on a successful send, and a reader who has
  // just sent a message is still writing to this agent: moving focus to the row would turn their
  // next letters into `x` / `i` / `Shift+P` shortcuts. The flag is set on the way past `onSent`
  // and consumed by the `onClose` that follows it.
  const sentJustNow = useRef(false);
  const box = useRef<HTMLDivElement>(null);
  /** This composer's own form, the `MentionComposer`'s: its held fieldset, with the field and
   *  Send, and its own send's late status. */
  const form = useRef<HTMLDivElement>(null);
  // `MentionComposer` holds its control fieldset while a send is in flight (`aria-disabled`, each
  // text field read-only), never disabled, so the field the reader sent from keeps the focus
  // through the send. A focus the send took is the send's to give back once it lands, while the
  // reader has not moved the focus out of this composer's form since the act of theirs that sent
  // it (`sentHere`, `useLeavingWatch`): one on the document, from a field disabled under it, and
  // one on an element that holds the form (`focusIsLoose`). The watch runs from that act, so a
  // move of theirs made before the page draws the send out still ends it (`watchFromAct`). Safari
  // focuses no button a pointer presses, so its press of Send puts the focus on the nearest
  // element above Send with a `tabindex` - on the Agents page the row (`<article tabIndex={-1}>`)
  // - which holds the form, and that focus is the send's own while its watch is live. The
  // session's other sends, drawn in the same box with their own Stop trying, Retry and Discard,
  // and the Issue toggle are no place a send of this composer leaves the focus in. A composer
  // that mounts with a send already out starts no watch for it, since no act of the reader's in
  // its form sent it.
  const sentHere = useLeavingWatch();
  // A field disabled as the send lands is given the focus once it is enabled again - watched,
  // rather than guessed at with a frame or timer.
  const refocusWatcher = useRef<MutationObserver | null>(null);
  /** Starts the watch of a send from this composer (`sentHere`) at an act of the reader's in its
   *  form that can send - a key or a click, as Ctrl+Enter in the field, Send and Retry are - when
   *  no send of this composer is out, rather than at the render that draws the send out: the act
   *  sends in its own task and the page draws the send out only in a later render, so a move of
   *  the reader's made between the two still ends the watch. While a send is out, a key or a
   *  press in the form starts no new watch, so the walk of Safari's press of the held Send is kept
   *  only by the live watch's walk rule (`watchFocusLeaving`), and a watch the reader ended by
   *  moving out of the form stays ended. The capture is React's, on an ancestor of the held
   *  fieldset, so it runs before the fieldset's own capture stops a key or a click bound for a
   *  control in it, and before the handler that sends, so at the Ctrl+Enter keydown and the click
   *  of Send `sendingNow()` is still false. */
  const watchFromAct = () => {
    if (!sendingNow()) sentHere.start(true, (node) => form.current?.contains(node) === true);
  };
  /** Gives a focus the send took back to the field. A reader who has moved the focus while the
   *  send was out keeps where they went - otherwise the next keys, `Ctrl+Enter` included, would
   *  land in the composer they have already sent from, addressed to another agent - and a focus
   *  that fell to the document after they moved is left there, since a live update took it. */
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
  // Leaving the page, the composer leaves no observer waiting on its field.
  useEffect(
    () => () => {
      refocusWatcher.current?.disconnect();
    },
    []
  );
  /** Bumped by every pick, the issue changed or not. The composer counts it among the reader's
   *  own moves of its address (`ownMoves`): a pick is the reader's, so the draft goes with it, and
   *  a refusal and the files pasted into the draft with it. */
  const [commits, setCommits] = useState(0);
  const commitIssue = (value: string) => {
    if (hostIssue === undefined) setOwnIssueKey(value);
    else hostIssue.onPick(value);
    setCommits((count) => count + 1);
  };

  // Replies retain their parent owner: issue-attached legacy messages stay on that issue's
  // message route, while issue-less roots keep the S3-deferred direct session channel.
  const replyIssueKey = replyTo?.issueKey;
  const useDirectChannel =
    replyIssueKey === null || (replyIssueKey === undefined && issueKey === "");
  const composerOwner = useDirectChannel
    ? { kind: "session" as const, sessionId: agent.session_id }
    : { issueKey: replyIssueKey ?? issueKey, kind: "issue" as const };

  return (
    <div className={`mt-3 border-t pt-3 ${borderDefault}`} ref={box}>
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
          // The channel decides which mention the message needs - an issue comment reaches this
          // agent by mentioning it, a direct message does not. The composer takes a changed seed
          // into its live draft in place, so one instance holds the draft across every pick.
          seedMentions={
            useDirectChannel
              ? undefined
              : [{ target: `session:${agent.session_id}`, title: agent.title || agent.session_id }]
          }
          heldSend={heldSend}
          hostDraft={keptDraft}
          listed={listed}
          mutationKey={sendKey}
          onCancelReply={onCancelReply}
          onClose={() => {
            if (sentJustNow.current) {
              sentJustNow.current = false;
              return;
            }
            onClose();
          }}
          onSent={(answer) => {
            sentJustNow.current = true;
            onCancelReply();
            // Direct sends are already refreshed by the held-send store.
            if (!useDirectChannel) {
              void queryClient.invalidateQueries({
                queryKey: agentMessagesQuery(agent.session_id).queryKey,
              });
            }
            // Outside an Inbox thread, `refocusComposer` gives the field back a focus its own send
            // took and leaves one a live update dropped after the reader moved on. An Inbox
            // thread's send is landed by the Inbox (`own-send-landing.ts`).
            if (inboxThreadSentBy(sendKey) === undefined) refocusComposer();
            onSent?.(answer);
          }}
          owner={composerOwner}
          ownMoves={commits}
          replyParent={replyParent}
          replyTo={replyTo?.target ?? null}
          standing={standing}
        />
      </div>
    </div>
  );
}

/** Compose shows the action that can advance its queued send, not the session's conversation. */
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
  const late = useWriteSelection(`compose-blocker:${target}:${name}`, (rows) => {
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
    <div className="flex flex-wrap items-center gap-3">
      <p className="text-sm" role="status">
        {late.kind === composerSend.name
          ? "Waiting for an earlier message to this agent."
          : "Waiting for an earlier change to this session."}
      </p>
      <StopTrying onStop={() => writes.stop(late.id)} stopping={late.stopping} />
    </div>
  );
}

/** A session row or thread shows other sends to it as pending turns with their own controls. */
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

/** The optional issue above the message field, on an Agents row or in the Inbox dialog. */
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
  /** Where the focus goes once the Issue list has closed, set by the close that moves it on: a
   *  pick - the issue changed or not - hands the reader to the message it addresses, and Escape
   *  is one level out, to the row. The list has put the focus on its trigger by then, and leaves
   *  a focus moved on from there where it is. */
  const [handOff, setHandOff] = useState<{ readonly to: "field" | "row" } | null>(null);
  // A layout effect, so the frame the close paints already has the focus where it goes rather
  // than on the trigger: the reader's next keystroke is the message, or the row's.
  useLayoutEffect(() => {
    if (handOff === null) return;
    if (handOff.to === "field") box.current?.querySelector("textarea")?.focus();
    else box.current?.closest<HTMLElement>(AGENT_ROW_SELECTOR)?.focus();
  }, [box, handOff]);
  const issues = useQuery({
    enabled: issuePickerOpen,
    queryFn: (context) => readerOf(context).listIssues({ open: true }),
    queryKey: ["agents", "issue-picker"],
  });
  const issuesFailed = drawsFailure(issues);
  const titles = useMemo(
    () => new Map((issues.data ?? []).map((issue) => [issue.key, issue.title])),
    [issues.data]
  );
  /** The committed issue, once the open list has come back without it: closed since it was
   *  picked. The list and the toggle keep naming it, marked, until the reader picks another -
   *  the issue header's Status pick keeps a closed issue's own status among its options the same
   *  way - so what the picker shows, what the toggle says and where the message goes stay one
   *  issue; a send to it posts, since a closed issue takes comments. */
  const committedClosed = issueKey !== "" && issues.data !== undefined && !titles.has(issueKey);
  const committedLabel = committedClosed ? `${issueKey} (closed)` : issueKey;
  // "No issue" is a pick no read stands behind, so only a list still on its way offers nothing;
  // a shut list draws no options, so it is handed none.
  const issueOptions =
    !issuePickerOpen || (issues.isPending && !issuesFailed)
      ? []
      : ["", ...(committedClosed ? [issueKey] : []), ...titles.keys()];
  // The list opens at once and draws its issues once the read lands, and only then takes the
  // focus, into its text box: it is what `i` needs (a key that opened something no keystroke
  // could then reach would be a dead end) and what a pointer wants too.
  //
  // That wait is the whole latency of `GET /issues`, and a reader who has roved on in the
  // meantime keeps where they went: focus is the list's to take only while it is still where the
  // open left it - on the row, where `i` was pressed or where Safari's press of the toggle puts
  // it, on the toggle a press focused (`focusOnOpen={false}`), or on the document, where no
  // control holds it - and the reader has not moved it since the open (`opened`,
  // `useLeavingWatch`). The places the open leaves the focus in are the row itself, not the
  // controls inside it (the session's other sends among them), the toggle, and the list's own
  // panel, which is portalled out of the row and found through the toggle (`issuePanelOf`). The
  // list takes the focus once per open, and ends the watch as it does, so a refetch behind the
  // reader never pulls them back either.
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
    // Where the open can have left focus, named: the row `i` was pressed on, the toggle a
    // pointer clicked, or nothing at all. A reader who has gone on - to another row, or into
    // this composer's own field - keeps where they went.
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
      emptyMessage={
        issues.isPending && !issuesFailed ? "Loading issues…" : "No issue matches that."
      }
      error={issuesFailed ? "Could not load issues." : null}
      focusOnOpen={false}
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
      // An issue's key and title, as the characters they are: the reading list's
      // `agent-message-issue-option`.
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
