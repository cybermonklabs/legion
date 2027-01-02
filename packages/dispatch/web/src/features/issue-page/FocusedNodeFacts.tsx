import type { Actor, CommentDelivery, MessageDeliveryMode, UserState } from "@legion/contracts";
import { sendNeverTried } from "@legion/contracts/dispatch-api-constants";
import { CopyWordsButton, PaletteScope } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  type SyntheticEvent,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import { api, type WriteBounds } from "../../api/client";
import { useStateNow } from "../../api/page-error";
import { askThreadQuery, whoAmIQuery } from "../../api/queries";
import { armHeldClick } from "../../components/held-press";
import { StatusWord } from "../../components/list/status";
import { RETRYING } from "../../components/QueryError";
import { useFocusHandOff, useRetryHandOff } from "../../hooks/useFocusHandOff";
import { pageRowAct } from "../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  pressClearance,
  pressClearanceAbove,
} from "../../theme/shell-classes";
import { recipient } from "../activity/activity-model";
import { AskEditHistory } from "../ask-body/AskCompletionCard";
import { AskHandOn } from "../ask-body/AskHandOn";
import { markdownText } from "../ask-body/ask-text";
import { latestAttempts, targetHasPost } from "../conversation/conversation-model";
import { DeliveryRecipient } from "../conversation/DeliveryRecipient";
import {
  capabilitiesForTarget,
  type DeliveryOutcome,
  deliveryMode,
  deliveryOutcomeState,
  duplicateText,
  failedSendWords,
  failureGuidance,
  keptForRole,
  MODE_LABELS,
  queuedAttemptParts,
  rowAnsweredWithError,
  withdrawnText,
  withGuidance,
} from "../conversation/delivery";
import { ResendModes, takesMode } from "../conversation/TargetedMessageCard";
import { AskRecipients } from "../inbox/AskRecipients";
import { writePin } from "../issue/pin-write";
import { conversationItemId, isPinnedConversation, stateForIssue } from "../issue/pins";
import { type PressWatch, watchPresses } from "../margin/details-focus-keeper";
import {
  type CommentAction,
  type CommentActionInput,
  useCommentActionQueue,
} from "../margin/useCommentActionQueue";
import { type AgentPart, AgentParts, useAgentText } from "../refs/AgentName";
import { addressNames, useAgentStates } from "../refs/agent-registry";
import { postDeletion } from "../refs/post-marks";
import { standsFailed } from "../refs/reference-target";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { DetailsErrorLine, retryRead } from "./details-error";
import type { FocusedNode } from "./focused-node";
import { LineAct } from "./LineAct";
import { useMarginDrawer } from "./margin-slot";
import { PAGE_WORDS } from "./NoTooltips";
import { NodeReferences } from "./node-references/NodeReferences";
import { useOutlineWriter } from "./outline-writer";
import { PageButton } from "./PageButton";
import { authorText, pageChrome } from "./page-structure";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  DELIVERY_STATE_WORDS,
  isReader,
  NODE_TYPE_NAMES,
  sentenceCase,
} from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";
import { useThreadsOpen } from "./threads-open";

const ACTING_LINES: Readonly<Record<CommentAction, string>> = {
  accept: ANSWER_LINES.saving_accept,
  reject: ANSWER_LINES.saving_reject,
  reopen: ANSWER_LINES.saving_reopen,
  resolve: ANSWER_LINES.saving_resolve,
};

export function FocusedNodeFacts({
  isClosed,
  issueKey,
  issueStatus,
  issueTitle,
  node,
  state,
}: {
  isClosed: boolean;
  issueKey: string;
  issueStatus?: string;
  issueTitle: string;
  node: FocusedNode;
  state: UserState | undefined;
}): ReactNode {
  const agentText = useAgentText(node.author);
  const section = useRef<HTMLElement>(null);
  const askId = node.item?.kind === "ask" ? node.item.id : undefined;
  const asker = askId !== undefined && node.author?.kind === "session" ? node.author : undefined;
  const [handlesOn, setHandlesOn] = useState<string | undefined>(undefined);
  if (handlesOn !== undefined && handlesOn !== node.id) setHandlesOn(undefined);
  const handlesOpen = handlesOn === node.id;
  return (
    <section
      className={`border-b pb-2 ${pageLineBorder}`}
      data-focused-node={node.id}
      data-testid="focused-node-facts"
      ref={section}
    >
      <h2 className={`text-sm font-semibold ${pageInkText}`} {...pageChrome}>
        {PROPERTY_LABELS.focused_node}
      </h2>
      <dl className="mt-1 flex min-w-0 flex-col gap-1 text-sm">
        {node.type === "issue" ? (
          <Fact label={sentenceCase(NODE_TYPE_NAMES.issue)} value={issueTitle} />
        ) : (
          <Fact
            chrome
            label={CONTROL_LABELS.node_kind}
            value={sentenceCase(NODE_TYPE_NAMES[node.type])}
          />
        )}
        {issueStatus !== undefined ? (
          <FactRow label={PROPERTY_LABELS.status}>
            <dd className="min-w-0 break-words" {...pageChrome}>
              <StatusWord status={issueStatus} wording="page" words={PAGE_WORDS} />
            </dd>
          </FactRow>
        ) : node.state === undefined ? null : (
          <Fact chrome label={PROPERTY_LABELS.status} value={node.state} />
        )}
        {node.author === undefined ? null : asker === undefined ? (
          <Fact label={CONTROL_LABELS.written_by} value={agentText.author(node.author)} />
        ) : (
          <FactRow label={CONTROL_LABELS.written_by}>
            <dd className="flex min-w-0 flex-col items-start gap-1">
              <LineAct
                aria-expanded={handlesOpen}
                line={`${pageInkText} ${pageRowAct}`}
                onClick={() => setHandlesOn(handlesOpen ? undefined : node.id)}
                {...authorText}
              >
                {agentText.author(asker)}
              </LineAct>
              {handlesOpen ? <AskerHandles asker={asker} /> : null}
            </dd>
          </FactRow>
        )}
      </dl>{" "}
      {}
      {askId === undefined ? null : (
        <AskThreadFacts
          askId={askId}
          firstControl={() => section.current?.querySelector<HTMLElement>("button, summary")}
          issueKey={issueKey}
          key={askId}
        />
      )}
      {node.item === undefined ? null : (
        <ItemControls isClosed={isClosed} issueKey={issueKey} item={node.item} state={state} />
      )}
      {}
      <NodeReferences node={node} reference={node.reference} />
    </section>
  );
}

function AskerHandles({ asker }: { asker: Actor }): ReactNode {
  const title = asker.origin?.session_title?.trim();
  const tmux = asker.origin?.tmux;
  return (
    <PaletteScope name="page">
      <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 pb-1 md:pb-2 xl:any-pointer-coarse:gap-y-4 xl:any-pointer-coarse:pt-1">
        <CopyWordsButton
          label={`Copy session ID ${asker.id}`}
          marks={pageChrome}
          text={asker.id}
          words={CONTROL_LABELS.session_id}
        />
        {title === undefined || title === "" ? null : (
          <CopyWordsButton
            label={`Copy session title ${title}`}
            marks={pageChrome}
            text={title}
            words={CONTROL_LABELS.session_title}
          />
        )}
        {tmux === undefined || tmux === "" ? null : (
          <CopyWordsButton
            label={`Copy tmux target ${tmux}`}
            marks={authorText}
            text={tmux}
            words={tmux}
          />
        )}
      </span>
    </PaletteScope>
  );
}

function AskThreadFacts({
  askId,
  firstControl,
  issueKey,
}: {
  askId: string;
  firstControl: () => HTMLElement | null | undefined;
  issueKey: string;
}): ReactNode {
  const drawer = useMarginDrawer();
  const open = drawer === undefined || drawer.open;
  const threads = useQuery({
    enabled: false,
    queryFn: () => api.listIssueAskThreads(issueKey, "all"),
    queryKey: ["asks", issueKey, "thread"],
  });
  const held = threads.data?.find((row) => row.id === askId);
  const own = useQuery({ ...askThreadQuery(askId), enabled: open && held === undefined });
  const ownNow = useStateNow(askThreadQuery(askId).queryKey);
  const ask = held ?? own.data?.ask;
  const thread = held?.thread ?? own.data;
  const retry = useRetryHandOff(firstControl);
  return (
    <>
      {held === undefined && standsFailed(own) ? (
        <div className="mt-2">
          <DetailsErrorLine
            error={own.error}
            failure={own.errorUpdateCount}
            message={ANSWER_LINES.ask_thread_unreadable}
            onRetry={retryRead(own)}
            {...retry}
            retrying={own.fetchStatus !== "idle"}
            stateNow={ownNow}
          />
        </div>
      ) : null}
      {ask === undefined || thread === undefined ? null : (
        <div data-node-words="" {...authorText}>
          {}
          <AskEditHistory ask={ask} edits={thread.edits ?? []} renderText={markdownText} />
          <AskRecipients
            askId={ask.id}
            claimant={thread.claimant}
            followers={thread.followers ?? []}
            owner={ask}
            route={thread.route}
            routeHolder={thread.route_holder}
            routeStatus={thread.route_status}
          />
        </div>
      )}
    </>
  );
}

interface Delivery extends DeliveryOutcome {
  readonly capabilities: readonly string[] | undefined;
  readonly duplicate: boolean;
  readonly failure: string | null;
  readonly key: string;
  readonly keptFor: string | undefined;
  readonly mode: MessageDeliveryMode;
  readonly offered: boolean;
  readonly reached: string | null;
  readonly recipient: AgentPart;
  readonly retry: (mode: MessageDeliveryMode, bounds: WriteBounds) => Promise<unknown>;
  readonly withdrawn: boolean;
}

/** A send that Dispatch stopped with no session named reached nobody, so it is named by its role. */
function deliveryRecipient({
  session_id,
  stopped_at,
  target,
}: Pick<CommentDelivery, "session_id" | "stopped_at" | "target">): AgentPart {
  return stopped_at !== undefined && keptForRole(target, session_id)
    ? target
    : recipient(session_id, undefined, target);
}

function ItemControls({
  isClosed,
  issueKey,
  item,
  state,
}: {
  isClosed: boolean;
  issueKey: string;
  item: NonNullable<FocusedNode["item"]>;
  state: UserState | undefined;
}): ReactNode {
  const queryClient = useQueryClient();
  const writer = useOutlineWriter();
  const threads = useThreadsOpen();
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const comments = useQuery({
    enabled: item.kind === "comment",
    queryFn: () => api.listComments(issueKey),
    queryKey: ["comments", issueKey],
    staleTime: Number.POSITIVE_INFINITY,
  });
  const asks = useQuery({
    enabled: item.kind === "ask",
    queryFn: () => api.listIssueAsks(issueKey, "all"),
    queryKey: ["asks", issueKey],
    staleTime: Number.POSITIVE_INFINITY,
  });
  const [reading, setReading] = useState<readonly CommentActionInput[]>([]);
  const rereadComments = () => queryClient.invalidateQueries({ queryKey: ["comments", issueKey] });
  const actions = useCommentActionQueue({
    comments: comments.data,
    onError: () => void rereadComments(),
    onSuccess: (input) => {
      flushSync(() => setReading((acts) => [...acts, input]));
      void rereadComments().finally(() =>
        setReading((acts) => acts.filter((act) => act !== input))
      );
    },
  });
  const retry = useKeyedWrite({
    label: () => CONTROL_LABELS.retry_delivery,
    method: "POST",
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ["comments", issueKey] }),
    write: ({ delivery, mode }: { delivery: Delivery; mode: MessageDeliveryMode }, bounds) =>
      delivery.retry(mode, bounds),
  });
  const pinId = conversationItemId(item.kind, item.id);
  const pinned = isPinnedConversation(stateForIssue(state, issueKey).dismissed ?? [], pinId);
  const comment =
    item.kind === "comment" ? comments.data?.find((one) => one.id === item.id) : undefined;
  const openAsk =
    item.kind === "ask"
      ? asks.data?.find((one) => one.id === item.id && one.state === "open")
      : undefined;
  const actionFailure = actions.actionFailures.get(item.id);
  const head = comment !== undefined && comment.reply_to === null && comment.ask_id === null;
  const undecided = comment?.suggestion?.accepted === null;
  const decisionUnread = undecided && actionFailure?.decided === true;
  const orphaned = comment?.anchor?.orphaned === true;
  const anchored = comment?.anchor !== null && comment?.anchor !== undefined;
  const own = isReader(comment?.author, viewer);
  const deleted = postDeletion(comment) !== null;
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
  const acting =
    actions.pendingActions.get(item.id) ?? reading.find(({ id }) => id === item.id)?.kind;
  const pending = acting !== undefined;
  const actWords = (kind: CommentAction, idle: string) =>
    acting === kind ? ACTING_LINES[kind] : idle;
  const deliveries: Delivery[] = [
    ...(comment?.deliveries ?? []).map((row) => {
      const mode = deliveryMode(row.delivery) ?? "steer";
      return {
        answeredWithError: rowAnsweredWithError(row),
        createdAt: row.created_at,
        duplicate: row.duplicate,
        error: row.error,
        failure: row.error === null ? null : failedSendWords(row.error, row),
        key: `${row.target}:${row.attempt}`,
        keptFor: keptForRole(row.target, row.session_id) ? row.target : undefined,
        neverTried: sendNeverTried(row),
        takenLater: takenLater(row, comment?.deliveries ?? []),
        reached: row.session_id,
        recipient: deliveryRecipient(row, row.target),
        retry: (bounds: WriteBounds) =>
          api.createCommentDelivery(row.comment_id, row.target, mode, bounds),
        state: deliveryOutcomeState(row.state),
        surface: "mention" as const,
      };
    }),
    ...(message?.deliveries ?? []).map((row, index) => {
      const mode = deliveryMode(row.delivery) ?? "steer";
      const target = message?.target ?? undefined;
      return {
        answeredWithError: rowAnsweredWithError(row),
        createdAt: row.created_at,
        duplicate: row.duplicate,
        error: row.error,
        failure: row.error === null ? null : failedSendWords(row.error, row),
        key: `${row.message_id}:${index}`,
        keptFor: keptForRole(target, row.session_id) ? target : undefined,
        neverTried: sendNeverTried(row),
        takenLater: takenLater(row, message?.deliveries ?? []),
        reached: row.session_id,
        recipient: deliveryRecipient(row, target),
        retry: (bounds: WriteBounds) => api.createMessageDelivery(row.message_id, mode, bounds),
        state: deliveryOutcomeState(row.state),
        surface: "card" as const,
      };
    }),
  ];
=======
  const latest = latestAttempts(comment?.deliveries ?? []);
  const { agents, current } = useAgentStates(addressNames(latest.keys()), latest.size > 0);
  const listed = current ? agents : undefined;
  const pending = actions.pendingActionIds.has(item.id) || reading.includes(item.id);
  const deliveries: Delivery[] = (comment?.deliveries ?? []).map((row) => ({
    answeredWithError: rowAnsweredWithError(row),
    capabilities: capabilitiesForTarget(row.target, listed),
    duplicate: row.duplicate,
    failure: row.error === null ? null : failedSendWords(row.error, row),
    key: `${row.target}:${row.attempt}`,
    keptFor: keptForRole(row.target, row.session_id) ? row.target : undefined,
    mode: deliveryMode(row.delivery) ?? "steer",
    neverTried: sendNeverTried(row),
    offered:
      !deleted &&
      latest.get(row.target) === row.attempt &&
      !targetHasPost({ id: row.comment_id }, row, comments.data ?? []),
    reached: row.session_id,
    recipient: deliveryRecipient(row),
    retry: (mode, bounds) => api.createCommentDelivery(row.comment_id, row.target, mode, bounds),
    state: deliveryOutcomeState(row.state),
    withdrawn: row.withdrawn_at != null,
  }));

>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
  const pinControl = useRef<HTMLButtonElement>(null);
  const threadControl = useRef<HTMLButtonElement>(null);
  const failureLeft = useFocusHandOff(() => threadControl.current ?? pinControl.current);
  const held = useRef<PressWatch | null>(null);
  const hear = (event: SyntheticEvent) => held.current?.hear(event.nativeEvent);
  useEffect(() => () => held.current?.stop(), []);
  useLayoutEffect(() => {
    const lost = held.current;
    if (lost === null || lost.control.isConnected) return;
    held.current = null;
    const caused = lost.stands();
    lost.stop();
    if (caused && (document.activeElement === null || document.activeElement === document.body)) {
      (threadControl.current ?? pinControl.current)?.focus();
    }
  });
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the handlers only note which of these controls the focus is on and whether the reader pressed it, so they need no role of their own.
    <div
      className={`mt-2 flex min-w-0 flex-col gap-1 ${pressClearance} ${pressClearanceAbove}`}
      onClick={hear}
      onFocus={(event) => {
        if (held.current?.control === event.target) return;
        held.current?.stop();
        held.current = watchPresses(event.target);
      }}
      onKeyDown={hear}
    >
      <p className={`flex flex-wrap items-center gap-2 ${pressClearance}`} data-focused-controls="">
        <PageButton
          data-acts-at-once=""
          onClick={() =>
            writePin(queryClient, issueKey, (dismissed) => ({
              id: pinId,
              op: isPinnedConversation(dismissed, pinId) ? "unpin" : "pin",
            }))
          }
          ref={pinControl}
        >
          {pinned ? CONTROL_LABELS.unpin : CONTROL_LABELS.pin}
        </PageButton>
        {!isClosed && head && comment !== undefined && !decisionUnread ? (
          <PageButton
            onClick={(event) => {
              armHeldClick(event);
              actions.mutateItem({ id: item.id, kind: comment.resolved ? "reopen" : "resolve" });
            }}
            pending={pending}
            ref={threadControl}
          >
            {comment.resolved
              ? actWords("reopen", CONTROL_LABELS.reopen_thread)
              : actWords("resolve", CONTROL_LABELS.resolve)}
          </PageButton>
        ) : null}
        {!isClosed && head && undecided && !decisionUnread && !orphaned ? (
          <>
            {anchored ? (
              <PageButton
                onClick={(event) => {
                  armHeldClick(event);
                  actions.mutateItem({ id: item.id, kind: "accept" });
                }}
                pending={pending}
              >
                {actWords("accept", CONTROL_LABELS.accept)}
              </PageButton>
            ) : null}
            <PageButton
              onClick={(event) => {
                armHeldClick(event);
                actions.mutateItem({ id: item.id, kind: "reject" });
              }}
              pending={pending}
            >
              {actWords("reject", CONTROL_LABELS.reject)}
            </PageButton>
          </>
        ) : null}
        {!isClosed &&
        own &&
        !deleted &&
        comment !== undefined &&
        writer !== undefined &&
        !threads ? (
          <PageButton onClick={() => writer.edit(comment.id, comment.body)}>
            {CONTROL_LABELS.edit}
          </PageButton>
        ) : null}
      </p>
      {}
      {openAsk === undefined ? null : (
        <div {...authorText}>
          <AskHandOn ask={openAsk} assignee={null} />
        </div>
      )}
      {deliveries.length === 0 ? null : (
        <ul
          className={`flex flex-col gap-1 text-xs ${pressClearance} ${pageMutedText}`}
          data-deliveries=""
        >
          {deliveries.map((delivery) => {
            const guidance = delivery.offered ? failureGuidance(delivery) : undefined;
            const retried = delivery.offered && (delivery.state === "failed" || delivery.withdrawn);
            const canRetry = takesMode(delivery.capabilities, delivery.mode);
            return (
              <li
                className={`flex flex-wrap items-center gap-x-2 [overflow-wrap:anywhere] ${pressClearance}`}
                key={delivery.key}
                {...authorText}
              >
                <span>
                  <DeliveryRecipient reached={delivery.reached} recipient={delivery.recipient} /> ·{" "}
                  {/* A queued attempt waits for a session that is not running, or for its role's
                      next session, which is what the sender acts on, so it is read before a
                      duplicate. */}
                  {delivery.withdrawn ? (
                    withdrawnText
                  ) : delivery.state === "queued" ? (
                    <AgentParts
                      parts={queuedAttemptParts(
                        delivery.keptFor ?? delivery.recipient,
                        delivery.keptFor !== undefined
                      )}
                    />
                  ) : delivery.duplicate === true ? (
                    duplicateText
                  ) : (
                    <span {...pageChrome}>{DELIVERY_STATE_WORDS[delivery.state]}</span>
                  )}
                  {delivery.failure === null
                    ? ""
                    : ` · ${guidance === undefined ? delivery.failure : withGuidance(delivery.failure, guidance)}`}
                </span>
                {retried && canRetry ? (
                  <PageButton
                    onClick={(event) => {
                      armHeldClick(event);
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
                      if (!retry.isPending) retry.mutate(delivery);
=======
                      retry.mutate({ delivery, mode: delivery.mode });
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
                    }}
                    pending={retry.isPending}
                  >
                    {retry.isPending && retry.variables?.key === delivery.key
                      ? RETRYING
                      : CONTROL_LABELS.retry}
                  </PageButton>
                ) : null}
                {delivery.offered ? (
                  <ResendModes
                    capabilities={delivery.capabilities}
                    onRetry={(mode) => retry.mutate({ delivery, mode })}
                    retrying={retry.isPending}
                    state={delivery.state}
                    targetName={delivery.recipient}
                    used={delivery.mode}
                    variant="link"
                    withdrawn={delivery.withdrawn}
                  />
                ) : null}
                {retried && !canRetry ? (
                  <span>
                    <AgentParts
                      parts={[
                        delivery.recipient,
                        ` no longer supports ${MODE_LABELS[delivery.mode]}.`,
                      ]}
                    />
                  </span>
                ) : null}
              </li>
            );
          })}
        </ul>
      )}
      {actionFailure === undefined ? null : (
        <div {...authorText} ref={failureLeft}>
          <DetailsErrorLine
            message={actionFailure.message}
            onRetry={actionFailure.retryable ? actions.retryItem : undefined}
          />
        </div>
      )}
    </div>
  );
}

function Fact({
  chrome = false,
  label,
  value,
}: {
  chrome?: boolean;
  label: string;
  value: string;
}): ReactNode {
  return (
    <FactRow label={label}>
      <dd className="min-w-0 break-words" {...(chrome ? pageChrome : authorText)}>
        {value}
      </dd>
    </FactRow>
  );
}

function FactRow({ children, label }: { children: ReactNode; label: string }): ReactNode {
  return (
    <>
      {" "}
      <div className="flex min-w-0 flex-wrap items-baseline gap-2">
        <dt className={`font-medium ${pageQuietText}`} {...pageChrome}>
          {label}:
        </dt>{" "}
        {children}
      </div>
    </>
  );
}
