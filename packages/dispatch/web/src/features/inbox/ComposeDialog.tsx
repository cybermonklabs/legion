import type { Agent, CommentDelivery, CommentWithTrees, MessageDelivery } from "@legion/contracts";
import type { BroadcastCreated } from "@legion/contracts/dispatch-api-v2";
import { MAX_COMMENT_MENTIONS } from "@legion/contracts/dispatch-tools-constants";
import { Button, innermostModal } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
import { usePageReads } from "../../api/page-error";
import { agentMessageThreadQuery, broadcastQuery } from "../../api/queries";
=======
import { broadcastQuery } from "../../api/queries";
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
import { signedInLogin } from "../../api/query-client";
import { ARM_ON_PRESS, causedByReader, focusLost } from "../../components/focus-place";
import { useHeldThroughAnswer } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import { useSending } from "../../hooks/useSending";
import { newSendKey } from "../../lib/send-key";
import { dangerText, textMutedOnSurface, textSecondaryOnSurface } from "../../theme/shell-classes";
import { AgentIssuePicker, AgentMessageComposer } from "../agents/AgentMessageComposer";
import { AgentRecipientList } from "../agents/AgentRecipientList";
import { BroadcastComposer } from "../agents/BroadcastComposer";
import { compositionDelivery, useBroadcastComposition } from "../agents/broadcast-composition";
import { type BroadcastPlan, composedBroadcast } from "../agents/broadcast-plan";
import { type BroadcastSend, broadcastWrite } from "../agents/broadcast-queue";
import { COMPOSER_WORDS } from "../conversation/composer-words";
import { deliveryOutcomeState, failedSendWords, queuedWait } from "../conversation/delivery";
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
  type RefusedRequest,
  requestFor,
  resentUnseen,
  sameAddress,
  sameAddressSendNote,
  sendAttempt,
  sendKind,
  sendMethod,
} from "../conversation/send-request";
import { AgentName, AgentUnresponsiveNote, UNRESPONSIVE_KEEPS_MESSAGES } from "../refs/AgentName";
import { useAgentRows } from "../refs/agent-registry";
import type { DraftParties } from "../refs/draft-party-markdown";
import {
  type DraftPartyReader,
  loadDraftParties,
  loadedDraftPartyReader,
  useDraftPartyReader,
} from "../refs/draft-party-reader";
import { partyMention } from "../refs/party-mention";
import { commentQuery } from "../refs/reference-target";
import { AppDialog, AppDialogActions, AppDialogTitle } from "../shell/AppDialog";
import { doubtedNote, retryCanHelp, retryEffect, unseenOf } from "../writes/keyed-write";
import { LateStatus } from "../writes/LateStatus";
import { useWriteSelection, useWrites } from "../writes/useWrites";
import {
  KEYED_SEND_LATE_TEXT,
  SAME_ADDRESS_SEND_WORDS,
  SEND_KIND_WORDS,
  sentAgainNote,
} from "../writes/write-words";

import { composeBroadcast } from "./compose-broadcast-kind";

function issueCommentDraft(
  body: string,
  recipients: readonly string[],
  agents: ReadonlyMap<string, Agent>,
  reader: DraftPartyReader
): { body: string; parties: DraftParties; refusal: string | null } {
  const plan = deliveryPlan(body, "steer");
  const prose = plan.body;
  const written = reader.draftParties(prose);
  const refusal = commandWithoutTextRefusal(plan, COMPOSER_WORDS.refusals.afterCommand);
  if (refusal !== undefined) return { body, parties: written, refusal };
  const missing: string[] = [];
  for (const sessionId of recipients) {
    const target = `session:${sessionId}`;
    if (written.targets.includes(target)) continue;
    const mention = partyMention(target, agents.get(sessionId)?.title || sessionId);
    if (mention === undefined) {
      return {
        body,
        parties: written,
        refusal: "A selected session cannot be mentioned on an issue.",
      };
    }
    missing.push(mention);
  }
  const prefix = missing.join(" ");
  const comment = prefix === "" ? prose : prose === "" ? prefix : `${prefix}\n\n${prose}`;
  const parties = comment === prose ? written : reader.draftParties(comment);
  return {
    body: comment === prose ? body : body.slice(0, body.length - prose.length) + comment,
    parties,
    refusal: mentionLimitRefusal(parties.targets.length),
  };
}

function mentionLimitRefusal(count: number): string | null {
  return count > MAX_COMMENT_MENTIONS
    ? `At most ${MAX_COMMENT_MENTIONS} recipients per issue comment; this one would reach ${count}.`
    : null;
}

function recipientsRefusal(
  body: string,
  recipients: readonly string[],
  reader: DraftPartyReader
): string | null {
  return mentionLimitRefusal(new Set([...reader.draftParties(body).targets, ...recipients]).size);
}

function refusalWords(refusal: Error, kind: keyof typeof SEND_KIND_WORDS): string {
  const { made, what } = SEND_KIND_WORDS[kind];
  const again = retryCanHelp(refusal) ? sentAgainNote(made, retryEffect(refusal)) : undefined;
  return (
    doubtedNote(refusal, what, made, again) ?? `${COMPOSER_WORDS.refused.before}${refusal.message}`
  );
}

type Outcome =
  | { readonly kind: "sent" }
  | { readonly kind: "stored" }
  | { readonly kind: "on its way" }
  | { readonly kind: "failed"; readonly error: string }
  | { readonly kind: "left out"; readonly reason: string };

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

function attemptOutcome(
  attempt:
    | Pick<MessageDelivery | CommentDelivery, "error" | "first_tried_at" | "state" | "stopped_at">
    | undefined
): Outcome {
  if (attempt === undefined) return { kind: "on its way" };
  switch (deliveryOutcomeState(attempt.state)) {
    case "sent":
      return { kind: "sent" };
    case "queued":
      return { kind: "stored" };
    case "failed":
      return {
        error: failedSendWords(attempt.error ?? "no reason was recorded", attempt),
        kind: "failed",
      };
    case "pending":
      return { kind: "on its way" };
  }
}

type Sent =
  | {
      readonly kind: "one";
      readonly sessionId: string;
      readonly answer: CommentWithTrees | null;
    }
  | {
      readonly kind: "comment";
      readonly order: readonly string[];
      readonly answer: CommentWithTrees | null;
    }
  | {
      readonly kind: "broadcast";
      readonly answer: BroadcastCreated | null;
      readonly order: readonly string[];
      readonly planned: ReadonlyMap<string, string>;
    };

interface OutcomeRow {
  readonly outcome: Outcome;
  readonly sessionId: string;
}

function SentOutcomes({
  doneRef,
  onDone,
  sent,
}: {
  doneRef: RefObject<HTMLButtonElement | null>;
  onDone: () => void;
  sent: Sent;
}): ReactNode {
  const commentId = sent.kind === "broadcast" ? undefined : sent.answer?.id;
  const broadcastId = sent.kind === "broadcast" ? sent.answer?.id : undefined;
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
  const messageOf = agentMessageThreadQuery(one?.sessionId ?? "", messageId);
  const commentOf = commentQuery(commentId);
  const broadcastOf = broadcastQuery(broadcastId ?? "");
  const message = useQuery(messageOf);
  const comment = useQuery({ ...commentOf, enabled: commentId !== undefined });
  const broadcast = useQuery({ ...broadcastOf, enabled: broadcastId !== undefined });
  const read = usePageReads(
    [messageOf.queryKey, commentOf.queryKey, broadcastOf.queryKey],
    [message, comment, broadcast]
  ).find(({ error }) => error !== undefined);
=======
  const comment = useQuery({ ...commentQuery(commentId), enabled: commentId !== undefined });
  const broadcast = useQuery({
    ...broadcastQuery(broadcastId ?? ""),
    enabled: broadcastId !== undefined,
  });
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238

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
    const deliveries = comment.data?.comment.deliveries ?? sent.answer?.deliveries ?? [];
    rows = [{ outcome: attemptOutcome(deliveries.at(-1)), sessionId: sent.sessionId }];
  }
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
=======
  const read = [comment, broadcast].find((each) => each.isError);
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238

  return (
    <section aria-label="Where your message went" className="space-y-3">
      <Button onClick={onDone} ref={doneRef} variant="primary">
        Done
      </Button>
      <ul aria-label="Each recipient's outcome" className="space-y-2">
        {rows.map(({ outcome, sessionId }) => (
          <li
            className={`text-sm [overflow-wrap:anywhere] ${textSecondaryOnSurface}`}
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
          reads={[read]}
        />
      )}
    </section>
  );
}

type RecipientState =
  | "running"
  | "unresponsive"
  | "unlisted"
  | "unlisted alone"
  | "unlisted on issue"
  | "unknown";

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

export function ComposeDialog({
  onClose,
  restoreFocusTo,
}: {
  onClose: () => void;
  restoreFocusTo?: () => HTMLElement | null | undefined;
}): ReactNode {
  const client = useQueryClient();
  const writes = useWrites();
  const heldSends = useHeldSends();
  const { agents, current, refilling } = useAgentRows();
  const seen = useRef(new Map<string, Agent>());
  for (const agent of agents) seen.current.set(agent.session_id, agent);
  const listed = new Map(agents.map((agent) => [agent.session_id, agent]));

  const composition = useBroadcastComposition();
  const recipients = [...composition.selected];
  const body = composition.draft;
  const [issueKey, setIssueKey] = useState("");
  const [dialogId] = useState(newSendKey);
  const broadcastBox = useRef<HTMLDivElement>(null);
  const refusedComment = useRef<RefusedRequest | undefined>(undefined);
  const [out, setOut] = useState<string | null>(null);
  const [checkingComment, setCheckingComment] = useState(false);
  const outNow = useRef(false);
  const [refusal, setRefusal] = useState<string | null>(null);
  const [sent, setSent] = useState<Sent | null>(null);
  const [asking, setAsking] = useState<HostDraft["asking"]>(null);
  const focusedAtAsk = useRef<HTMLElement | null>(null);
  const setBody = (next: string) => {
    composition.setDraft(next);
    setAsking(null);
  };
  const one = recipients.length === 1 ? recipients[0] : undefined;
  const oneSendKey = composeSendKey(dialogId, one ?? "");
  const oneHold = useSending(oneSendKey);
  const sending = out !== null || checkingComment || oneHold.sending;
  const sendingNow = () => outNow.current || oneHold.sendingNow();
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
  const closeOrAsk = () => {
    if (sendingNow()) return;
    if (sent !== null || body.trim() === "" || asking === "dialog") {
      closeIfIdle(sent === null && asking === "dialog" ? "discard" : "close");
      return;
    }
    const active = document.activeElement;
    focusedAtAsk.current =
      active instanceof HTMLElement && innermostModal()?.contains(active) === true ? active : null;
    setAsking("dialog");
  };
  const outWrite = useWriteSelection(
    `inbox-compose:${out ?? ""}`,
    out === null ? [] : [{ key: out }],
    (rows) => (out === null ? undefined : rows.find((row) => row.key === out))
  );
  const pastDeadline = out !== null && outWrite?.status === "late";
  useHeldThroughAnswer(checkingComment || (out !== null && !pastDeadline));
  const formFocus = useRef<Element | null>(null);
  const doneRef = useRef<HTMLButtonElement>(null);
  const recipientsRef = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    const noted = formFocus.current;
    if (sent === null || noted === null) return;
    formFocus.current = null;
    if (noted.isConnected || !focusLost() || !causedByReader(noted)) return;
    doneRef.current?.focus({ preventScroll: true });
  }, [sent]);

  const selected = composition.selected;
  const delivery = compositionDelivery(composition, agents);
  const commentOwner = issueKey === "" ? undefined : { issueKey, kind: "issue" as const };
  const recipientMentions = recipients.map((sessionId) => `session:${sessionId}`);
  const commentReader = useDraftPartyReader(commentOwner !== undefined && recipients.length > 1);
  const commentRefusal =
    commentReader !== undefined && commentOwner !== undefined && recipients.length > 1
      ? recipientsRefusal(body, recipientMentions, commentReader)
      : null;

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
    setAsking(null);
    setRefusal(null);
    outNow.current = true;
    setOut(key);
  };

  const sendBroadcast = (send: BroadcastSend, plan: BroadcastPlan) => {
    if (sendingNow()) return;
    beginSend(send.key);
    composition.pressed();
    const planned = new Map(plan.excluded.map((item) => [item.sessionID, item.reason]));
    writes
      .run({
        ...broadcastWrite(send),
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
          setRefusal(refusalWords(refused, "message"));
          composition.restore(send, refused);
        }
      );
  };

  const sendIssueComment = (
    visible = composition.field.current?.textarea()?.value ?? body,
    reader = loadedDraftPartyReader()
  ): void => {
    if (sendingNow() || commentOwner === undefined || visible.trim() === "") return;
    if (reader === undefined) {
      outNow.current = true;
      setCheckingComment(true);
      setRefusal(null);
      const login = signedInLogin(client);
      void loadDraftParties().then(
        (loaded) => {
          outNow.current = false;
          setCheckingComment(false);
          if (signedInLogin(client) !== login) {
            setRefusal(
              "Another account signed in before this comment was sent. Check who is signed in, then send it again."
            );
            return;
          }
          sendIssueComment(visible, loaded);
        },
        (error: unknown) => {
          outNow.current = false;
          setCheckingComment(false);
          const refused = error instanceof Error ? error : new Error(String(error));
          setRefusal(refusalWords(refused, "comment"));
        }
      );
      return;
    }
    if (recipientsRefusal(visible, recipientMentions, reader) !== null) return;
    const prior = refusedComment.current;
    const unchangedMode = prior?.request.plainDelivery === delivery ? prior : undefined;
    const request = requestFor(unchangedMode?.request, unchangedMode?.refusal, {
      anchor: undefined,
      ask: { multiple: false, options: [], urgency: "med" },
      draft: { body: visible, replacement: "" },
      edit: undefined,
      kind: "comment",
      mentions: recipientMentions,
      owner: commentOwner,
      pickedDelivery: delivery,
      plainDelivery: delivery,
      replyTo: null,
    });
    beginSend(request.sendKey);
    writes
      .run({
        detail: {
          draft: { ask: request.ask, draft: { body: visible, replacement: "" } },
          mutationKey: INBOX_COMPOSE_COMMENT_KEY,
          request,
          rowKey: request.sendKey,
        },
        inline: true,
        issue: issueKey,
        key: request.sendKey,
        kind: composerSend,
        label: SEND_KIND_WORDS[sendKind(request)].label,
        made: SEND_KIND_WORDS[sendKind(request)].made,
        method: sendMethod(request),
        presentation: "composer",
        unseen: unchangedMode === undefined ? undefined : resentUnseen(unchangedMode, request),
        write: sendAttempt(request, writes.carried(request.sendKey)),
      })
      .then(
        (answer) => {
          outNow.current = false;
          setOut(null);
          setSent({
            answer: answer as CommentWithTrees | null,
            kind: "comment",
            order: recipients,
          });
        },
        (error: unknown) => {
          const refused = error instanceof Error ? error : new Error(String(error));
          outNow.current = false;
          refusedComment.current = { refusal: refused, request, unseen: unseenOf(refused) };
          setOut(null);
          setRefusal(refusalWords(refused, sendKind(request)));
        }
      );
  };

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
      asking,
      onAsk: (ask) => setAsking(ask ? "box" : null),
      onChange: setBody,
      onDiscard: () => closeIfIdle("discard"),
      prepareComment:
        commentOwner === undefined
          ? undefined
          : (draft, reader) => issueCommentDraft(draft, recipients, seen.current, reader),
      starting: body,
    };
    composer = (
      <AgentMessageComposer
        agent={oneAgent}
        heldSend
        hold={oneHold}
        hostDraft={hostDraft}
        hostIssue={{ key: issueKey, onPick: pickIssue }}
        key={one}
        onCancelReply={() => {}}
        onClose={() => closeIfIdle("close")}
        onSent={(result) => {
          const answer = result as CommentWithTrees | null;
          setSent(
            answer !== null && answer.issue_key !== null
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
          fieldRef={composition.field}
          held={out !== null || checkingComment}
          mode={
            commentOwner === undefined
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
                  limitRefusal: commentRefusal,
                  onSend: sendIssueComment,
                }
          }
          onBody={setBody}
          onDelivery={composition.setDelivery}
          onDeselect={(sessionId) => changeRecipients(recipients.filter((id) => id !== sessionId))}
          selected={selected}
        >
          <AgentIssuePicker
            box={broadcastBox}
            issueKey={issueKey}
            onPick={pickIssue}
            sending={out !== null || checkingComment}
            sendingNow={sendingNow}
          />
        </BroadcastComposer>
        {outWrite?.status === "late" ? (
          <LateStatus
            onStop={() => writes.stop(outWrite.id)}
            stopping={outWrite.stopping}
            text={KEYED_SEND_LATE_TEXT}
            tone={textMutedOnSurface}
          />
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
    <AppDialog
      backdrop={50}
      className="space-y-3"
      data-testid="compose-dialog"
      initialFocusRef={recipientsRef}
      label="New message"
      onClose={closeOrAsk}
      {...ARM_ON_PRESS}
      onFocus={(event) => {
        formFocus.current = sent === null ? event.target : null;
      }}
      placement="top"
      restoreFocusTo={restoreFocusTo}
      width="2xl"
    >
      <AppDialogTitle>New message</AppDialogTitle>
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
            disabled={sending}
            label="Recipients"
            onChange={changeRecipients}
            selected={recipients}
            triggerRef={recipientsRef}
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
                        listed.get(sessionId)?.state === "unresponsive" ? "unresponsive" : "running"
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
                    {}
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
          {asking === "dialog" && !sending ? (
            <DiscardDraftPrompt
              onDiscard={() => closeIfIdle("discard")}
              onKeep={() => {
                setAsking(null);
                focusedAtAsk.current?.focus();
              }}
            />
          ) : null}
          <AppDialogActions>
            <Button onClick={closeOrAsk} pending={sending}>
              Cancel
            </Button>
          </AppDialogActions>
        </div>
      )}
    </AppDialog>
  );
}
