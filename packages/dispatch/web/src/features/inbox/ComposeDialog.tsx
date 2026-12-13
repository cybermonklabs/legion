import { MAX_COMMENT_MENTIONS } from "@legion/contracts/dispatch-tools-constants";
import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { api, type WriteMethod } from "../../api/client";
import { agentMessagesQuery, broadcastQuery } from "../../api/queries";
import type {
  Agent,
  BroadcastCreated,
  Comment,
  CommentDelivery,
  Message,
  MessageDelivery,
} from "../../api/types";
import { ARM_ON_PRESS, causedByReader, focusLost } from "../../components/focus-place";
import { useHeldThroughAnswer } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { useSending } from "../../hooks/useSending";
import { newSendKey } from "../../lib/send-key";
import { primaryButton, textPrimaryOnSurface } from "../../theme/classes";
import {
  backdrop50,
  borderDefault,
  card,
  dangerText,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { AgentIssuePicker, AgentMessageComposer } from "../agents/AgentMessageComposer";
import { AgentRecipientList } from "../agents/AgentRecipientList";
import { BroadcastComposer } from "../agents/BroadcastComposer";
import { compositionDelivery, useBroadcastComposition } from "../agents/broadcast-composition";
import {
  type BroadcastPlan,
  type BroadcastRequest,
  composedBroadcast,
} from "../agents/broadcast-plan";
import {
  type BroadcastSend,
  broadcastWrite,
  defineBroadcastKind,
  keptBroadcastInput,
} from "../agents/broadcast-queue";
import { COMPOSER_WORDS } from "../conversation/composer-words";
import { deliveryOutcomeState, queuedWait } from "../conversation/delivery";
import {
  composerSend,
  composeSendKey,
  INBOX_COMPOSE_COMMENT_KEY,
  useComposeAdditionalSends,
  useHeldSends,
} from "../conversation/held-sends";
import { DiscardDraftPrompt, type HostDraft } from "../conversation/MentionComposer";
import {
  type Address,
  commandWithoutTextRefusal,
  deliveryPlan,
  movedSendNote,
  requestFor,
  type SentRequest,
  sameAddress,
  sameAddressSendNote,
  sendAttempt,
  sendKind,
  sendMethod,
} from "../conversation/send-request";
import { useAgents } from "../conversation/useAgents";
import { AgentName, AgentUnresponsiveNote, UNRESPONSIVE_KEEPS_MESSAGES } from "../refs/AgentName";
import { loadedEngine, useLoadedMarkdownEngine } from "../refs/engine-state";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { partyMention } from "../refs/party-mention";
import { type DraftParties, draftParties } from "../refs/party-references";
import { commentQuery } from "../refs/reference-target";
import { useDialog } from "../shell/useDialog";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { StopTrying } from "../writes/StopTrying";
import { type Shape, shape } from "../writes/tab-storage";
import { useWriteSelection, useWrites } from "../writes/write-store";
import {
  KEYED_SEND_LATE_TEXT,
  SAME_ADDRESS_SEND_WORDS,
  SEND_KIND_WORDS,
} from "../writes/write-words";

/** A broadcast the dialog sends, as the write store keeps it across a reload. */
interface ComposedSend {
  readonly input: BroadcastRequest;
}

/**
 * The dialog's broadcast: the Agents page's broadcast write (`broadcastWrite`), on the same line,
 * under a kind of the dialog's own (`defineBroadcastKind`), so the Agents page's strip
 * (`broadcastRows`) never lists it and its Retry, Restore draft and move to the broadcast's page
 * stay that page's alone. A refusal stays beside Send while the dialog is open. A write a reload
 * takes up runs under its original key. The shell's pending-write indicator then owns its status,
 * refusal and draft, because the dialog that pressed Send is gone.
 */
const composeBroadcast = defineBroadcastKind<ComposedSend>({
  kept: shape.record({ input: keptBroadcastInput }) satisfies Shape<ComposedSend>,
  name: "inbox-compose-broadcast",
  recoverInIndicator: () => true,
});

/** Address the exact Markdown written to the issue. A prefix goes in a separate paragraph so it
 *  cannot turn a leading code fence, list or other block into ordinary prose. A picked mode (the
 *  multi-recipient comment) treats commands as text; otherwise keep the existing command at the
 *  front of the request and count mentions in the text that will remain after it is stripped.
 *  Refuse a command with no text before adding mentions, which would make it look nonempty. Who
 *  the draft names is read, and each mention it owes is written, by the one engine: `waiting`
 *  while it has not loaded, when the draft is as typed and a send waits for the engine. */
function issueCommentDraft(
  body: string,
  recipients: readonly string[],
  agents: ReadonlyMap<string, Agent>,
  mode: "picked" | "typed"
): { body: string; parties: DraftParties; refusal: string | null; waiting: boolean } {
  const plan = mode === "typed" ? deliveryPlan(body, "steer") : undefined;
  const prose = plan?.body ?? body;
  const written = draftParties(prose);
  const refusal =
    plan === undefined
      ? undefined
      : commandWithoutTextRefusal(plan, COMPOSER_WORDS.refusals.afterCommand);
  if (refusal !== undefined) return { body, parties: written, refusal, waiting: false };
  const engine = loadedEngine();
  if (engine === undefined) return { body, parties: written, refusal: null, waiting: true };
  const missing: string[] = [];
  for (const sessionId of recipients) {
    const target = `session:${sessionId}`;
    if (written.targets.includes(target)) continue;
    const mention = partyMention(engine, target, agents.get(sessionId)?.title || sessionId);
    if (mention === undefined) {
      return {
        body,
        parties: written,
        refusal: "A selected session cannot be mentioned on an issue.",
        waiting: false,
      };
    }
    missing.push(mention);
  }
  const prefix = missing.join(" ");
  const comment = prefix === "" ? prose : prose === "" ? prefix : `${prefix}\n\n${prose}`;
  const parties = comment === prose ? written : draftParties(comment);
  const count = parties.targets.length;
  return {
    body: comment === prose ? body : body.slice(0, body.length - prose.length) + comment,
    parties,
    refusal:
      count > MAX_COMMENT_MENTIONS
        ? `At most ${MAX_COMMENT_MENTIONS} recipients per issue comment; this one would reach ${count}.`
        : null,
    waiting: false,
  };
}

/** What the dialog says of `refusal`, which ended its broadcast or its comment on the issue picked,
 *  a send of `kind` made with `method`. One that ended without Dispatch's verdict may have landed:
 *  it says so in the words of what it is (`SEND_KIND_WORDS`), and what sending it again unchanged
 *  does under its key, as the one-recipient composer says a stopped send (`stoppedWriteNote`).
 *  Any other refusal is said in the composer's words around what went wrong. */
function refusalWords(
  refusal: Error,
  kind: keyof typeof SEND_KIND_WORDS,
  method: WriteMethod
): string {
  if (!(refusal instanceof SendStoppedError)) {
    return `${COMPOSER_WORDS.refused.before}${refusal.message}`;
  }
  const { made, what } = SEND_KIND_WORDS[kind];
  return stoppedWriteNote(what, made, { method, stopped: refusal });
}

/** What became of the message to one recipient, as the dialog says it. */
type Outcome =
  | { readonly kind: "sent" }
  | { readonly kind: "stored" }
  | { readonly kind: "on its way" }
  | { readonly kind: "failed"; readonly error: string }
  | { readonly kind: "left out"; readonly reason: string };

/** The words of an outcome. A session that is not running gets the message if it runs again
 *  while the stream still keeps it, which is what Dispatch stores it for: said in the words the
 *  Agents page gives a queued attempt (`queuedWait`), with their time limit. */
function outcomeWords(outcome: Outcome): string {
  switch (outcome.kind) {
    case "sent":
      return "Sent";
    case "stored":
      return `Stored for later: the session ${queuedWait}`;
    case "on its way":
      return "On its way";
    case "failed":
      return `Failed: ${outcome.error}`;
    case "left out":
      return `Left out: ${outcome.reason}`;
  }
}

/** The outcome of the newest attempt of a delivery, none yet being a message still on its way. */
function attemptOutcome(
  attempt: Pick<MessageDelivery | CommentDelivery, "error" | "state"> | undefined
): Outcome {
  if (attempt === undefined) return { kind: "on its way" };
  switch (deliveryOutcomeState(attempt.state)) {
    case "sent":
      return { kind: "sent" };
    case "queued":
      return { kind: "stored" };
    case "failed":
      return { error: attempt.error ?? "no reason was recorded", kind: "failed" };
    case "pending":
      return { kind: "on its way" };
  }
}

/** A send the server took: one direct message, a comment on the issue picked that mentions the
 *  recipients, or one broadcast. `null` is a landing with no answer. */
type Sent =
  | { readonly kind: "one"; readonly sessionId: string; readonly answer: Message | null }
  | { readonly kind: "comment"; readonly order: readonly string[]; readonly answer: Comment | null }
  | {
      readonly kind: "broadcast";
      readonly answer: BroadcastCreated | null;
      /** The recipients as the dialog listed them at Send, in that order. */
      readonly order: readonly string[];
      /** Each recipient the send's own plan left out, with its reason: one that does not
       *  advertise the mode the broadcast went in. */
      readonly planned: ReadonlyMap<string, string>;
    };

/** Whether a send to one session answered with the comment that mentions it, rather than with the
 *  message to it: only a comment carries its mentions. */
function isComment(answer: Message | Comment): answer is Comment {
  return "mentions" in answer;
}

/** One recipient's outcome, with the session it is about. */
interface OutcomeRow {
  readonly outcome: Outcome;
  readonly sessionId: string;
}

/**
 * Each recipient's outcome, drawn where the form was, with Done first (`doneRef`, which the
 * dialog's hand-off focuses). It is read from the answer and then from the send's own read, which
 * delivery events refresh: `GET /api/v1/broadcasts/{id}` for a broadcast,
 * `GET /api/v1/messages/{id}` for a message to one session, and `GET /api/v1/comments/{id}` for
 * the comment that mentions each recipient where an issue was picked, by session. A send
 * to one session or a comment is no broadcast, so it never reads left out. A read that fails keeps the
 * answer's outcomes and says so beside them.
 */
function SentOutcomes({
  doneRef,
  onDone,
  sent,
}: {
  doneRef: RefObject<HTMLButtonElement | null>;
  onDone: () => void;
  sent: Sent;
}): ReactNode {
  const one = sent.kind === "one" ? sent : undefined;
  const messageId = one?.answer?.id;
  const commentId = sent.kind === "comment" ? sent.answer?.id : undefined;
  const broadcastId = sent.kind === "broadcast" ? sent.answer?.id : undefined;
  // Keyed under the session's conversation, which every event of an issue-less message to that
  // session refreshes, so a delivery receipt redraws the outcome with no poll.
  const message = useQuery({
    enabled: messageId !== undefined,
    queryFn: () => api.getMessageThread(messageId ?? ""),
    queryKey: [...agentMessagesQuery(one?.sessionId ?? "").queryKey, "message", messageId],
  });
  const comment = useQuery({ ...commentQuery(commentId), enabled: commentId !== undefined });
  // The Agents page's broadcast page reads the same key (`broadcastQuery`).
  const broadcast = useQuery({
    ...broadcastQuery(broadcastId ?? ""),
    enabled: broadcastId !== undefined,
  });

  let rows: OutcomeRow[];
  if (sent.kind === "broadcast") {
    const excluded = new Map(
      (sent.answer?.excluded ?? []).map((item) => [item.session_id, item.reason])
    );
    const recipients = broadcast.data?.recipients ?? sent.answer?.recipients ?? [];
    rows = sent.order.map((sessionId) => {
      const reason = excluded.get(sessionId) ?? sent.planned.get(sessionId);
      if (reason !== undefined) return { outcome: { kind: "left out", reason }, sessionId };
      const recipient = recipients.find((each) => each.session_id === sessionId);
      return { outcome: attemptOutcome(recipient?.message.deliveries?.at(-1)), sessionId };
    });
  } else if (sent.kind === "comment") {
    const deliveries = comment.data?.comment.deliveries ?? sent.answer?.deliveries ?? [];
    const latest = new Map<string, CommentDelivery>();
    for (const delivery of deliveries) latest.set(delivery.target, delivery);
    rows = sent.order.map((sessionId) => ({
      outcome: attemptOutcome(latest.get(`session:${sessionId}`)),
      sessionId,
    }));
  } else {
    const deliveries = message.data?.message.deliveries ?? sent.answer?.deliveries ?? [];
    rows = [{ outcome: attemptOutcome(deliveries.at(-1)), sessionId: sent.sessionId }];
  }
  const read = [message, comment, broadcast].find((each) => each.isError);

  return (
    <section aria-label="Where your message went" className="space-y-3">
      <button className={`min-h-11 ${primaryButton}`} onClick={onDone} ref={doneRef} type="button">
        Done
      </button>
      <ul aria-label="Each recipient's outcome" className="space-y-2">
        {rows.map(({ outcome, sessionId }) => (
          <li
            className={`text-sm ${textSecondaryOnSurface}`}
            data-compose-outcome={sessionId}
            key={sessionId}
          >
            <AgentName kind="static" sessionId={sessionId} storedTitle={undefined} />{" "}
            <span className={`font-mono text-xs ${textMutedOnSurface}`}>{sessionId}</span>
            <span
              className={
                outcome.kind === "failed" || outcome.kind === "left out" ? dangerText : undefined
              }
            >
              {" · "}
              {outcomeWords(outcome)}
            </span>
          </li>
        ))}
      </ul>
      {read === undefined ? null : (
        <QueryError
          error={read.error}
          message={`Could not read where it went since: ${read.error instanceof Error ? read.error.message : "network error"}. These are the outcomes Dispatch answered the send with.`}
          onRetry={() => void read.refetch()}
          retrying={read.isFetching}
        />
      )}
    </section>
  );
}

/** A recipient's state before Send, as the registry's newest answer reads it. */
type RecipientState =
  | "running"
  | "unresponsive"
  | "unlisted"
  | "unlisted alone"
  | "unlisted on issue"
  | "unknown";

/** The words of a recipient's state before Send. The registry's own mark says an unresponsive
 *  session's state only in a tooltip, so what the server does with the message is said here, in
 *  the Agents page's words for such a session (`AgentUnresponsiveNote`): it has not ended, and the
 *  message is stored until it answers. A session the registry does not list may be stopped, and
 *  then the Envoy listener knows it and the message is stored for it, or the listener may not
 *  know it at all; only the server can tell the two apart. So its words name both outcomes, and
 *  the receipt says which it was. A direct send or an issue comment does not leave the session
 *  out as a broadcast can: its receipt says whether delivery was stored or failed. */
const STATE_WORDS: Record<RecipientState, string> = {
  running: "Running",
  unknown: "Running state unknown",
  unlisted:
    "Not listed: the message is stored for it if the Envoy listener knows it; otherwise the send leaves it out",
  "unlisted alone": "Not listed: the receipt will say whether delivery was stored or failed",
  "unlisted on issue":
    "Not listed: the message is stored for it if the Envoy listener knows it; otherwise its delivery fails",
  unresponsive: `It has not ended: ${UNRESPONSIVE_KEEPS_MESSAGES}`,
};

/**
 * The Inbox's compose dialog: a message to one or more agents, opened by the control row's **New
 * message** and by `n`, through the same composers and requests as the Agents page. The
 * recipients come from the live registry (`agentsQuery()`) in the shared list with a text box. One
 * recipient is `AgentMessageComposer`, its Issue picker above its message box: no issue picked is
 * one `POST /api/v1/agents/{session_id}/messages`, an issue picked is the comment that mentions the
 * session. Two or more are `BroadcastComposer`: when an issue is picked, one comment mentioning
 * every recipient, refused past `MAX_COMMENT_MENTIONS`; otherwise one `POST /api/v1/broadcasts`,
 * refused past `MAX_BROADCAST_RECIPIENTS`. The dialog keeps the issue and the message, so they
 * stay when a recipient is added or taken off, across one and two and back. Escape, Cancel or the
 * backdrop ask before they discard the message.
 * While any send is out, Cancel, Escape and the backdrop do not close the dialog.
 *
 * Send is held by `aria-disabled` until the server answers; on an error it comes back with the
 * error, and after a send that ended without Dispatch's verdict with what that send may have done
 * (`refusalWords`). The answer draws each recipient's outcome in the place of the form, with Done
 * first, and the dialog hands the focus the form held to Done: the reader's Send is armed at the
 * dialog's root (`armOnPress`) and its hold keeps it live through the answer
 * (`useHeldThroughAnswer`), so the form's going is their press's doing (`causedByReader`). Done
 * closes the dialog, and `useDialog` gives the focus back to what opened it: the New message
 * control, the row that held the focus, or the page's body where nothing had it. Mounted only
 * while open, so it starts fresh each time.
 */
export function ComposeDialog({ onClose }: { onClose: () => void }): ReactNode {
  const dialog = useDialog<HTMLDivElement>({ onClose: () => closeOrAsk(), open: true });
  // Who a draft addresses is read, and the mentions an issue comment owes are written, with the
  // one engine, so the dialog draws again once the engine its box's focus warms has loaded.
  const engine = useLoadedMarkdownEngine();
  // A Send of the comment pressed before the engine loaded, which is pressed again once it has.
  const [sendOnLoad, setSendOnLoad] = useState(false);
  const writes = useWrites();
  const heldSends = useHeldSends();
  const { agents, current, refilling } = useAgents(true, true);
  // Every registry row a recipient was last listed with: a picked session the newest answer no
  // longer lists keeps its title and what it advertised.
  const seen = useRef(new Map<string, Agent>());
  for (const agent of agents) seen.current.set(agent.session_id, agent);
  const listed = new Map(agents.map((agent) => [agent.session_id, agent]));

  // The message, its mode, the recipients and a refused broadcast's request, with the Agents
  // page's rule for a broadcast's key (`useBroadcastComposition`): a new key at every press, and
  // the old one only for a refused request sent again unchanged.
  const composition = useBroadcastComposition();
  const recipients = [...composition.selected];
  const body = composition.draft;
  const [issueKey, setIssueKey] = useState("");
  const [dialogId] = useState(newSendKey);
  const broadcastBox = useRef<HTMLDivElement>(null);
  const refusedComment = useRef<{ request: SentRequest; error: Error } | undefined>(undefined);
  // The key of the multi-recipient write out, and what the refusal of the last one says
  // (`refusalWords`).
  const [out, setOut] = useState<string | null>(null);
  const outNow = useRef(false);
  const [refusal, setRefusal] = useState<string | null>(null);
  const [sent, setSent] = useState<Sent | null>(null);
  // Whether Escape, Cancel or the backdrop asked to discard the message, and the control in the
  // dialog that held the focus then, which Keep gives it back to.
  const [confirmingDiscard, setConfirmingDiscard] = useState(false);
  const focusedAtAsk = useRef<HTMLElement | null>(null);
  const setBody = (next: string) => {
    composition.setDraft(next);
    setConfirmingDiscard(false);
  };
  const one = recipients.length === 1 ? recipients[0] : undefined;
  const oneSendKey = composeSendKey(dialogId, one ?? "");
  const oneHold = useSending(oneSendKey);
  const sending = out !== null || oneHold.sending;
  const sendingNow = () => outNow.current || oneHold.sendingNow();
  // Navigation can unmount the Inbox while Compose is still open.
  useEffect(
    () => () => heldSends.closeCompose(composeSendKey(dialogId), "close"),
    [dialogId, heldSends]
  );
  const closeIfIdle = (action: "close" | "discard") => {
    if (sendingNow()) return;
    heldSends.closeCompose(composeSendKey(dialogId), action);
    onClose();
  };
  const changeRecipients = (next: string[]) => {
    if (sendingNow()) return;
    composition.setSelected(() => new Set(next));
  };
  /** Escape, Cancel and a click on the backdrop do nothing while a send is out.
   *  Over a message not yet sent they ask `Discard draft?`, as the one-recipient composer does
   *  over its own draft. Keep leaves the message as it was. A second press confirms Discard.
   *  An empty message or the outcomes close without discarding a send that may have reached
   *  Dispatch. */
  const closeOrAsk = () => {
    if (sendingNow()) return;
    if (sent !== null || body.trim() === "" || confirmingDiscard) {
      closeIfIdle(sent === null && confirmingDiscard ? "discard" : "close");
      return;
    }
    const active = document.activeElement;
    focusedAtAsk.current =
      active instanceof HTMLElement && dialog.containerRef.current?.contains(active)
        ? active
        : null;
    setConfirmingDiscard(true);
  };
  // The dialog's multi-recipient write as the store holds it, for its state past the deadline.
  const outWrite = useWriteSelection(`inbox-compose:${out ?? ""}`, (rows) =>
    out === null ? undefined : rows.find((row) => row.key === out)
  );
  // The press's hold on what answers it (`useHeldThroughAnswer`) ends at the write deadline from
  // the press at the latest, as a held Send's does (`MentionComposer`'s `heldSend`): a send still
  // out past it is still being tried under its key, which the dialog then says, with Stop trying.
  const pastDeadline = out !== null && outWrite?.status === "late";
  useHeldThroughAnswer(out !== null && !pastDeadline);
  // The control of the form that holds the focus, noted as it takes it, and Done, which the
  // outcomes draw first.
  const formFocus = useRef<Element | null>(null);
  const doneRef = useRef<HTMLButtonElement>(null);
  // The dialog's own hand-off, in the commit that draws the outcomes in the form's place: a focus
  // the form held, which the reader's own Send took away with the form - a loss their press made
  // (`causedByReader`) - goes to Done, with no scroll. A focus the reader moved elsewhere
  // meanwhile, or one already placed, stays where it is.
  useLayoutEffect(() => {
    const noted = formFocus.current;
    if (sent === null || noted === null) return;
    formFocus.current = null;
    if (noted.isConnected || !focusLost() || !causedByReader(noted)) return;
    doneRef.current?.focus({ preventScroll: true });
  }, [sent]);

  const selected = composition.selected;
  // The mode the dialog shows and sends, by the Agents page's rule (`compositionDelivery`).
  const delivery = compositionDelivery(composition, agents);
  const commentOwner = issueKey === "" ? undefined : { issueKey, kind: "issue" as const };
  const preparedComment =
    commentOwner !== undefined && recipients.length > 1
      ? issueCommentDraft(body, recipients, seen.current, "picked")
      : undefined;

  // The Agents page's rule (`liveExclusion`): a session the registry does not list is never left
  // out before Send, since only the server can tell a stopped session from one the Envoy listener
  // does not know.
  const stateOf = (sessionId: string): RecipientState => {
    if (!current) return "unknown";
    const agent = listed.get(sessionId);
    if (agent === undefined) {
      if (commentOwner !== undefined) return "unlisted on issue";
      return recipients.length > 1 ? "unlisted" : "unlisted alone";
    }
    return agent.state === "unresponsive" ? "unresponsive" : "running";
  };

  const beginSend = (key: string) => {
    // If Send was pressed with a discard prompt open, take away its Discard control.
    setConfirmingDiscard(false);
    setRefusal(null);
    outNow.current = true;
    setOut(key);
  };

  const sendBroadcast = (send: BroadcastSend, plan: BroadcastPlan) => {
    if (sendingNow()) return;
    beginSend(send.key);
    composition.pressed();
    const planned = new Map(plan.excluded.map((item) => [item.sessionID, item.reason]));
    const write = broadcastWrite(send);
    writes
      .run({
        ...write,
        detail: { input: send.input },
        inline: true,
        kind: composeBroadcast,
      })
      .then(
        (answer) => {
          outNow.current = false;
          setOut(null);
          setSent({ answer, kind: "broadcast", order: send.selected, planned });
        },
        (error: unknown) => {
          const refused = error instanceof Error ? error : new Error(String(error));
          outNow.current = false;
          setOut(null);
          // A broadcast is a message (`STOPPED_SEND_WORDS`).
          setRefusal(refusalWords(refused, "message", write.method));
          // The request comes back as it went. Sent again unchanged, it goes under its own key
          // where it ended without Dispatch's verdict, and under a new one where Dispatch refused
          // it; any edit sends a new request under the key the press made.
          composition.restore(send, refused);
        }
      );
  };

  const sendIssueComment = () => {
    if (
      sendingNow() ||
      commentOwner === undefined ||
      preparedComment === undefined ||
      preparedComment.refusal !== null ||
      body.trim() === ""
    ) {
      return;
    }
    if (preparedComment.waiting) {
      // The mentions the comment owes are the one serializer's to write: the press waits for the
      // engine, and the draft stays as typed meanwhile.
      setSendOnLoad(true);
      void warmMarkdownRenderer().catch(() => setSendOnLoad(false));
      return;
    }
    const prior = refusedComment.current;
    const unchangedMode = prior?.request.plainDelivery === delivery ? prior : undefined;
    const request = requestFor(unchangedMode?.request, unchangedMode?.error, {
      anchor: undefined,
      ask: { multiple: false, options: [], urgency: "med" },
      draft: { body: preparedComment.body, replacement: "" },
      edit: undefined,
      kind: "comment",
      owner: commentOwner,
      pickedDelivery: delivery,
      plainDelivery: delivery,
      replyTo: null,
    });
    beginSend(request.sendKey);
    writes
      .run({
        detail: {
          draft: { ask: request.ask, draft: { body, replacement: "" } },
          mutationKey: INBOX_COMPOSE_COMMENT_KEY,
          request,
          rowKey: request.sendKey,
        },
        inline: true,
        issue: issueKey,
        key: request.sendKey,
        kind: composerSend,
        // What a row names the send, and what it says the send may have been once it ends
        // without Dispatch's verdict: a comment posted (`sendKind`).
        label: SEND_KIND_WORDS[sendKind(request)].label,
        made: SEND_KIND_WORDS[sendKind(request)].made,
        method: sendMethod(request),
        presentation: "composer",
        write: sendAttempt(request),
      })
      .then(
        (answer) => {
          outNow.current = false;
          setOut(null);
          setSent({ answer: answer as Comment | null, kind: "comment", order: recipients });
        },
        (error: unknown) => {
          const refused = error instanceof Error ? error : new Error(String(error));
          outNow.current = false;
          refusedComment.current = { error: refused, request };
          setOut(null);
          setRefusal(refusalWords(refused, sendKind(request), sendMethod(request)));
        }
      );
  };

  // A Send pressed while the engine was loading, made again with this render's draft once it has
  // loaded (`sendIssueComment`).
  // biome-ignore lint/correctness/useExhaustiveDependencies: the press is made once, by the render the engine's load brings
  useEffect(() => {
    if (!sendOnLoad || engine === undefined) return;
    setSendOnLoad(false);
    sendIssueComment();
  }, [engine, sendOnLoad]);

  const pickIssue = (key: string) => {
    if (key !== issueKey) setRefusal(null);
    setIssueKey(key);
  };

  const titleOf = (sessionId: string) => seen.current.get(sessionId)?.title;
  const oneAgent = one === undefined ? undefined : seen.current.get(one);
  const oneAddress: Address | undefined =
    one === undefined || oneAgent === undefined
      ? undefined
      : {
          anchor: undefined,
          edit: undefined,
          kind: "comment",
          owner: commentOwner ?? { kind: "session", sessionId: one },
          replyTo: null,
          statement: undefined,
        };
  const additionalSends = useComposeAdditionalSends(oneSendKey, oneAddress);

  let composer: ReactNode = null;
  if (recipients.length === 0) {
    composer = (
      <p className={`text-sm ${textMutedOnSurface}`}>Pick one or more agents to write to.</p>
    );
  } else if (one !== undefined && oneAgent !== undefined) {
    const hostDraft: HostDraft = {
      onChange: setBody,
      onDiscard: () => closeIfIdle("discard"),
      onSend: () => setConfirmingDiscard(false),
      prepareComment:
        commentOwner === undefined
          ? undefined
          : (draft) => issueCommentDraft(draft, recipients, seen.current, "typed"),
      starting: body,
    };
    composer = (
      <AgentMessageComposer
        agent={oneAgent}
        heldSend
        hold={oneHold}
        hostDraft={hostDraft}
        hostIssue={{ key: issueKey, onPick: pickIssue }}
        // A recipient changed is a composer of its own, which starts from the message kept here.
        key={one}
        onCancelReply={() => {}}
        onClose={() => closeIfIdle("close")}
        onSent={(result) => {
          const answer = result as Message | Comment | null;
          setSent(
            answer !== null && isComment(answer)
              ? { answer, kind: "comment", order: [one] }
              : { answer, kind: "one", sessionId: one }
          );
        }}
        queueBlocker
        replyTo={null}
        sendKey={oneSendKey}
      />
    );
  } else {
    composer = (
      <div className="space-y-3" ref={broadcastBox}>
        <BroadcastComposer
          agents={agents}
          body={body}
          delivery={delivery}
          held={out !== null}
          issuePicker={
            <AgentIssuePicker
              box={broadcastBox}
              issueKey={issueKey}
              onPick={pickIssue}
              sending={out !== null}
              sendingNow={sendingNow}
            />
          }
          mode={
            commentOwner === undefined || preparedComment === undefined
              ? {
                  composed: composedBroadcast(
                    { ...composition, delivery },
                    { agents, current, refilling }
                  ),
                  defaulted: composition.delivery === null,
                  kind: "broadcast",
                  onSend: sendBroadcast,
                }
              : {
                  issueKey: commentOwner.issueKey,
                  kind: "comment",
                  limitRefusal: preparedComment.refusal,
                  onSend: sendIssueComment,
                }
          }
          onBody={setBody}
          onDelivery={composition.setDelivery}
          onDeselect={(sessionId) => changeRecipients(recipients.filter((id) => id !== sessionId))}
          selected={selected}
        />
        {outWrite?.status === "late" ? (
          <div className="flex flex-wrap items-center gap-3">
            <p className={`text-sm ${textMutedOnSurface}`} role="status">
              {KEYED_SEND_LATE_TEXT}
            </p>
            <StopTrying onStop={() => writes.stop(outWrite.id)} stopping={outWrite.stopping} />
          </div>
        ) : null}
        {refusal === null ? null : (
          <p className={`text-sm ${dangerText}`} role="alert">
            {refusal}
          </p>
        )}
      </div>
    );
  }

  return (
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${backdrop50}`} onClick={closeOrAsk} />
      <div className="pointer-events-none fixed inset-0 z-50 flex items-start justify-center xl:p-4 xl:pt-20">
        {/* The capture handlers only arm the dialog's hand-off at a press inside it (`armOnPress`),
            and the focus handler notes which control of the form holds the focus, for that
            hand-off when the outcomes take the form's place. */}
        <div
          aria-label="New message"
          aria-modal="true"
          className={`pointer-events-auto max-h-[100dvh] w-full space-y-3 overflow-y-auto border p-4 shadow-2xl xl:max-h-[calc(100dvh-6rem)] xl:max-w-2xl xl:rounded-lg ${card} ${borderDefault}`}
          data-testid="compose-dialog"
          {...ARM_ON_PRESS}
          onFocus={(event) => {
            formFocus.current = sent === null ? event.target : null;
          }}
          ref={dialog.containerRef}
          role="dialog"
        >
          <h2 className={`text-base font-semibold ${textPrimaryOnSurface}`}>New message</h2>
          {sent !== null ? (
            <SentOutcomes
              doneRef={doneRef}
              key="outcomes"
              onDone={() => closeIfIdle("close")}
              sent={sent}
            />
          ) : (
            <div className="space-y-3" key="form">
              <AgentRecipientList
                // Held while a send is out, a broadcast or a send to one: a change of recipients
                // would take the composer whose Send is out off the page, and its outcome with it.
                disabled={sending}
                label="Recipients"
                onChange={changeRecipients}
                selected={recipients}
                triggerClassName={`min-h-11 w-full rounded-lg border px-3 py-2 text-left text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`}
              />
              {recipients.length === 0 ? null : (
                <ul aria-label="Each recipient's state" className="space-y-1">
                  {recipients.map((sessionId) => {
                    const state = stateOf(sessionId);
                    return (
                      <li
                        className={`text-sm ${textSecondaryOnSurface}`}
                        data-compose-state={sessionId}
                        key={sessionId}
                      >
                        <AgentName
                          kind="static"
                          sessionId={sessionId}
                          storedTitle={titleOf(sessionId)}
                        />{" "}
                        <AgentUnresponsiveNote
                          lastSeen={listed.get(sessionId)?.last_seen}
                          state={
                            listed.get(sessionId)?.state === "unresponsive"
                              ? "unresponsive"
                              : "running"
                          }
                        />
                        <span>
                          {" · "}
                          {STATE_WORDS[state]}
                        </span>
                      </li>
                    );
                  })}
                </ul>
              )}
              {composer}
              {oneAddress !== undefined &&
                additionalSends.map(({ draft, id, refusal, request }) =>
                  sameAddress(request, oneAddress) ? (
                    <div
                      className={`space-y-1 text-sm ${textSecondaryOnSurface}`}
                      key={id}
                      role="status"
                    >
                      <p>{SAME_ADDRESS_SEND_WORDS.lead}</p>
                      <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">
                        {/* The reading list's `compose-earlier-send` preserves the editor text. */}
                        {draft.draft.body}
                      </p>
                      <p>{sameAddressSendNote(request, refusal)}</p>
                    </div>
                  ) : (
                    <p className={`text-sm ${textSecondaryOnSurface}`} key={id} role="status">
                      {movedSendNote(request)}
                    </p>
                  )
                )}
              {confirmingDiscard && !sending ? (
                <DiscardDraftPrompt
                  onDiscard={() => closeIfIdle("discard")}
                  onKeep={() => {
                    setConfirmingDiscard(false);
                    focusedAtAsk.current?.focus();
                  }}
                />
              ) : null}
              <div className="flex justify-end">
                <button
                  aria-disabled={sending}
                  className={`min-h-11 rounded-lg border px-3 py-2 text-sm font-medium ${secondaryButtonBorder} ${secondaryButtonHoverBorder} ${secondaryButtonText}`}
                  onClick={closeOrAsk}
                  type="button"
                >
                  Cancel
                </button>
              </div>
            </div>
          )}
        </div>
      </div>
    </>
  );
}
