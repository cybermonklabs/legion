import type { MessageDeliveryMode } from "@legion/contracts";
import { DELIVERY_CAPABILITIES } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_LIVE_VIEW_MESSAGE_SOURCE } from "@legion/contracts/dispatch-api-limits";
import {
  Button,
  Icon,
  Select,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
} from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  useCallback,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import {
  ApiError,
  agentMessageRequest,
  agentSettingRequest,
  apiErrorMessage,
  interruptRequest,
} from "../../api/client";
import { agentMessagesQuery, whoAmIQuery } from "../../api/queries";
import { useReadBound } from "../../api/read-bound";
import { ContextRing } from "../../components/ContextRing";
import { pressOfWrite } from "../../components/focus-place";
import { PinButton } from "../../components/PinButton";
import { AgentListRefilling } from "../../components/QueryError";
import { TruncatedText } from "../../components/TruncatedText";
import { useHoldUntilDrawn } from "../../components/useHoldUntilDrawn";
import { useFootInset } from "../../hooks/useFootInset";
import {
  connectionDotConnecting,
  connectionDotFailed,
  textMutedOnCanvas,
} from "../../theme/classes";
import {
  canvasText,
  dangerText,
  linkHoverText,
  linkText,
  liveDotBg,
  pressClearance,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { useAgentPinWrite, usePinnedAgents } from "../agents/pins";
import { useMarkRepliesRead } from "../agents/unread";
import { deliveryModesOf, MODE_LABELS, noDeliveryLine } from "../conversation/delivery";
import { useSessionSendLandings } from "../conversation/held-sends";
import { useSessionSends } from "../conversation/useSessionSends";
import { AgentName, AgentUnresponsiveNote, useAgentText } from "../refs/AgentName";
import { useAgentStates } from "../refs/agent-registry";
import { sessionMachineAndHost } from "../refs/session-machine";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { DIALOG_RETURN_ATTRIBUTE } from "../shell/useDialog";
import { useUserPreference } from "../shell/userPreference";
import { endedWithoutVerdict, SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { STOPPED_TURN_STOP_WORDS } from "../writes/write-words";
import { ACTIVITY_PANE_FITS_PX, ActivityPane } from "./ActivityPane";
import { PillSheet } from "./ActivityPills";
import { AgentRuntimeThread } from "./AgentRuntimeThread";
import { hasPlan, hasSubagents } from "./activity";
import { sessionCommands, sessionSettingsView } from "./conversation";
import { interruptWrite } from "./interrupt-write";
import { LiveAnnouncer, useLiveAnnouncement } from "./live-announcements";
import { useLiveViews } from "./live-views";
import { useColumnWidth } from "./reasoning-body";
import { SessionSettings, SessionSwitchLines } from "./SessionSettings";
import { SubagentTranscript } from "./SubagentTranscript";
import { SubagentOpener, useOpenedSubagent } from "./subagent-opener";
import {
  HIDDEN_WITH_KEYBOARD,
  KEYBOARD_VIEW_CLASSES,
  useKeyboardOverlay,
} from "./use-keyboard-overlay";
import type { LineHold } from "./use-live-follow";
import {
  type SwitchAnswer,
  type SwitchRequest,
  switchMessageInput,
  useSessionSwitch,
} from "./use-session-switch";
import { type AgentStreamStatus, useAgentStream } from "./useAgentStream";

type Presence = AgentStreamStatus | "not-listed" | "silent";

export const LEFT_LIST_WORDS = "The live session list no longer holds this session";

interface PresenceView {
  readonly dot: string;
  readonly kind: "connection" | "list";
  readonly label: string;
  readonly title: string;
}

function connectionPresence(dot: string, label: string): PresenceView {
  return {
    dot,
    kind: "connection",
    label,
    title: `Connection to the session's conversation: ${label}`,
  };
}

const STATUS: Record<Presence, PresenceView> = {
  connecting: connectionPresence(connectionDotConnecting, "Connecting to the session"),
  crowded: connectionPresence(connectionDotFailed, "Too many open views"),
  live: connectionPresence(liveDotBg, "Live"),
  "not-answering": connectionPresence(connectionDotFailed, "Not answering"),
  "not-listed": {
    dot: connectionDotFailed,
    kind: "list",
    label: "Not in the session list",
    title: LEFT_LIST_WORDS,
  },
  reconnecting: connectionPresence(connectionDotConnecting, "Reconnecting"),
  silent: connectionPresence(connectionDotFailed, "The agent does not answer"),
  unavailable: connectionPresence(
    connectionDotFailed,
    "This session's conversation is unavailable"
  ),
};

type ListFact = "gone" | "unresponsive";

function livePresence(
  status: AgentStreamStatus,
  silent: boolean,
  listFact: ListFact | undefined
): Presence | undefined {
  if (status !== "live" && status !== "connecting") return status;
  if (silent) return "silent";
  if (listFact === "unresponsive") return undefined;
  return listFact === "gone" ? "not-listed" : status;
}

function unansweredChange(refusal: Error): string | undefined {
  if (!(refusal instanceof ApiError) || refusal.code !== "AGENT_NO_ANSWER") return undefined;
  return refusal.stopNoAnswerCause === "no_responder"
    ? "The change reached no session. Nothing changed."
    : "The session did not answer the change. The header shows the model and thinking level it last reported.";
}

const NOT_ANSWERING_WHY =
  "This session is not answering the live view: its plugin does not stream its conversation, or the session is no longer running.";

export const NOT_ANSWERING_EMPTY_TEXT = `${NOT_ANSWERING_WHY} Nothing appears here until it answers.`;

export const NOT_ANSWERING_NOTICE = `${NOT_ANSWERING_WHY} No new turns arrive until it answers.`;

export const NOT_ANSWERING_GAP_NOTICE = `${NOT_ANSWERING_WHY} Records may be missing. Nothing the session streams appears here until it answers.`;

export const SILENT_AGENT_TEXT =
  "The agent's program does not answer. It has not ended. What you send reaches it when it answers again.";

export const TOO_MANY_VIEWS_TEXT =
  "Too many live views are open in Dispatch at the moment, so this one waits. New turns appear here when there is room.";

export const MISSED_HEARTBEATS_TEXT =
  "This session has missed its heartbeats, so the live session list marks it unresponsive. It has not ended.";

export const LEFT_LIST_TEXT = `${LEFT_LIST_WORDS}.`;

export const NOTHING_YET_TEXT = "Nothing yet. This session's next turn appears here as it happens.";

export const WAITING_TEXT =
  "Waiting for this session to answer. A busy session can be slow to answer. Its conversation appears here when it does.";

interface SilenceTexts {
  readonly empty: string;
  readonly notice: string;
}

const LIST_FACT_TEXT: Record<ListFact, string> = {
  gone: LEFT_LIST_TEXT,
  unresponsive: MISSED_HEARTBEATS_TEXT,
};

function silenceTexts(
  relaySilent: boolean,
  silent: boolean,
  crowded: boolean,
  streamed: boolean,
  listFact: ListFact | undefined
): SilenceTexts | undefined {
  const listed = listFact === undefined ? undefined : LIST_FACT_TEXT[listFact];
  if (!relaySilent && !silent)
    return listed === undefined ? undefined : { empty: listed, notice: listed };
  const known = relaySilent ? (crowded ? TOO_MANY_VIEWS_TEXT : undefined) : SILENT_AGENT_TEXT;
  const { empty, notice } = known
    ? { empty: known, notice: known }
    : {
        empty: NOT_ANSWERING_EMPTY_TEXT,
        notice: streamed ? NOT_ANSWERING_GAP_NOTICE : NOT_ANSWERING_NOTICE,
      };
  if (listed === undefined) return { empty, notice };
  return { empty: `${empty} ${listed}`, notice: `${notice} ${listed}` };
}

const MODE_ORDER: Record<MessageDeliveryMode, number> = { aside: 1, btw: 2, steer: 0 };

function deliveryModes(capabilities: readonly string[]): MessageDeliveryMode[] {
  const advertised = deliveryModesOf(capabilities).sort(
    (left, right) => MODE_ORDER[left] - MODE_ORDER[right]
  );
  return advertised.length === 0 ? ["aside"] : advertised;
}

function heldLine(count: number, reason: string | undefined): string {
  const messages = `${count} ${count === 1 ? "message" : "messages"} held`;
  return reason === "record_unsaved"
    ? `${messages}: the session's record cannot be saved`
    : messages;
}

function sentAgainTurn(mutationKey: readonly string[]): string | undefined {
  const [scope, , action, turn] = mutationKey;
  return scope === "agent-live" && action === "send-again" ? turn : undefined;
}

export const LISTS_WAIT_MS = 1_000;

function afterResize(then: () => void): void {
  requestAnimationFrame(() => requestAnimationFrame(then));
}

export function AgentConversationPage({
  front,
  paneControls,
  sessionId,
}: {
  front: boolean;
  paneControls?: ReactNode;
  sessionId: string;
}): ReactNode {
  const { agents, current, isPending, refilling } = useAgentStates({ sessions: [sessionId] });
  const agent = agents.find((candidate) => candidate.session_id === sessionId);
  const [seenListed, setSeenListed] = useState<string | null>(null);
  if (agent !== undefined && seenListed !== sessionId) setSeenListed(sessionId);
  const label = useAgentText(sessionId).sessionText(sessionId, undefined);
  const pinned = usePinnedAgents().includes(sessionId);
  const writePin = useAgentPinWrite();

  const {
    conversation,
    crowded,
    fromLauncherLog,
    hasReplayOrCommands,
    history,
    pictureReports,
    replayedIds,
    replays,
    responding,
    restored,
    rowsSince,
    status,
  } = useAgentStream(sessionId);
  const { plan, subagents, turn } = conversation;
  const announcement = useLiveAnnouncement(sessionId, label, {
    conversation,
    replays,
    restored,
    status,
  });
  const [holdLine, setHoldLine] = useState<LineHold>();
  const lineHold = useCallback((hold: LineHold | null) => setHoldLine(() => hold ?? undefined), []);
  const [holdChildLine, setHoldChildLine] = useState<LineHold>();
  const childLine = useCallback(
    (hold: LineHold | null) => setHoldChildLine(() => hold ?? undefined),
    []
  );
  const views = useLiveViews();
  const active = hasPlan(plan) || hasSubagents(subagents);
  const [seenActive, setSeenActive] = useState(() => views.hadActivity(sessionId));
  if (active && !seenActive) setSeenActive(true);
  const [panes, setPanes] = useState<HTMLDivElement | null>(null);
  const width = useColumnWidth(front ? panes : null);
  const paneHasRoom = width !== null && width >= ACTIVITY_PANE_FITS_PX;
  const paneFits = seenActive && paneHasRoom;
  const [paneOpen, setPaneOpen] = useUserPreference(
    "agents.activity-pane",
    (stored) => stored !== "closed",
    (open) => (open ? "open" : "closed")
  );
  const listsIn = paneFits && paneOpen ? "pane" : "pills";
  const listsWanted = width === null ? null : seenActive ? listsIn : "nowhere";
  const [listsDrawn, setListsDrawn] = useState<typeof listsWanted>(null);
  useLayoutEffect(() => {
    if (!front || listsWanted === listsDrawn) return;
    if (listsDrawn === "nowhere" && holdLine === undefined) {
      const wait = setTimeout(() => setListsDrawn(listsWanted), LISTS_WAIT_MS);
      return () => clearTimeout(wait);
    }
    const releases = listsDrawn === null ? [] : [holdLine?.(), holdChildLine?.()];
    setListsDrawn(listsWanted);
    if (releases.length === 0) return;
    afterResize(() => {
      for (const release of releases) release?.();
    });
  }, [front, holdChildLine, holdLine, listsDrawn, listsWanted]);
  const listsShown = listsDrawn === "pane" || listsDrawn === "pills";
  useLayoutEffect(() => {
    if (listsShown) views.rememberActivity(sessionId);
  }, [listsShown, sessionId, views]);
  const paneShown = listsDrawn === "pane";
  const paneId = useId();
  let stopUnavailable: string | undefined;
  if (status === "live") {
    stopUnavailable =
      turn === undefined && hasReplayOrCommands
        ? "This session does not report its turns, so Dispatch cannot stop it."
        : turn?.reason;
  }
  const listFact: ListFact | undefined =
    agent?.state === "unresponsive"
      ? "unresponsive"
      : agent === undefined && seenListed === sessionId
        ? "gone"
        : undefined;
  const silent = status === "live" && turn?.silent === true;
  const shown = livePresence(status, silent, listFact);
  const texts = silenceTexts(
    responding === false,
    silent,
    crowded,
    conversation.messages.length > 0,
    listFact
  );
  const settings = sessionSettingsView(conversation, responding, replays);
  const modes = useMemo(
    () => deliveryModes(current ? (agent?.capabilities ?? []) : DELIVERY_CAPABILITIES),
    [agent?.capabilities, current]
  );
  const [picked, setPicked] = useState<MessageDeliveryMode | null>(null);
  const mode = picked !== null && modes.includes(picked) ? picked : (modes[0] ?? "aside");
  const [modesOpen, setModesOpen] = useState(false);
  if (modesOpen && !front) setModesOpen(false);
  const [contextOpen, setContextOpen] = useState(false);
  if (contextOpen && !front) setContextOpen(false);
  const listed = sessionCommands(conversation);
  const commands =
    mode === "btw" || listed === undefined || listed.length === 0 ? undefined : listed;

  const stored = useQuery(agentMessagesQuery(sessionId));
  const viewer = useQuery(whoAmIQuery()).data;
  const sessionSwitch = useSessionSwitch(sessionId, stored.data);
  const [ownSendCount, setOwnSendCount] = useState(0);
  const queryClient = useQueryClient();
  const switchWrite = useKeyedWrite<SwitchAnswer, { request: SwitchRequest; session: string }>({
    inline: true,
    label: ({ request }) =>
      request.kind === "model"
        ? `Switch ${label}'s model to ${request.value}`
        : `Switch ${label}'s thinking level to ${request.value}`,
    onSuccess: (_answer, { request, session }) => {
      if (request.settable) return;
      if (session === sessionId) setOwnSendCount((previous) => previous + 1);
      void queryClient.invalidateQueries({ queryKey: agentMessagesQuery(session).queryKey });
    },
    target: ({ session }) => `session:${session}`,
    request: ({ request, session }) =>
      request.settable
        ? agentSettingRequest(
            session,
            request.kind === "model" ? { model: request.value } : { thinking: request.value }
          )
        : agentMessageRequest(session, switchMessageInput(request)),
  });
  const [stopPress, setStopPress] = useState<{
    turnId: string;
    ended: boolean;
    result?: string | null;
  } | null>(null);
  if (
    stopPress !== null &&
    !stopPress.ended &&
    stopPress.result == null &&
    turn !== undefined &&
    turn.turnId !== stopPress.turnId
  ) {
    setStopPress({ ...stopPress, ended: true });
  }
  const stopOutcome =
    stopPress?.result === null
      ? stopPress.ended
        ? "The turn has ended."
        : "The session did not answer. The turn may still stop."
      : stopPress?.result;
  const stopping = useRef(false);
  const stopTurn =
    status === "live" && turn?.running === true && turn.stoppable ? turn.turnId : null;
  const [stopEnding, holdUntilTurnEnds] = useHoldUntilDrawn(stopTurn);
  const stopWrite = useKeyedWrite({
    detail: () => null,
    inline: true,
    kind: interruptWrite,
    label: () => "Stop turn",
    made: STOPPED_TURN_STOP_WORDS.made,
    request: (turnId: string) => interruptRequest(sessionId, { turn_id: turnId }),
    target: () => `stop:${sessionId}`,
  });
  const onStop = async (turnId: string) => {
    if (stopping.current) return;
    stopping.current = true;
    const press = pressOfWrite();
    setStopPress({ ended: false, turnId });
    let result: string | null;
    try {
      const answer = await stopWrite.mutateAsync(turnId);
      switch (answer?.outcome) {
        case "stopped":
          holdUntilTurnEnds(press);
          void queryClient.invalidateQueries({ queryKey: agentMessagesQuery(sessionId).queryKey });
          result = "The turn stopped.";
          break;
        case "nothing_to_stop":
          result = "There was nothing to stop.";
          break;
        case "cannot_stop":
          result = answer.reason ?? "This session could not stop the turn.";
          break;
        default:
          result = "Dispatch could not confirm whether the turn stopped.";
      }
    } catch (error) {
      const { anew, made, what } = STOPPED_TURN_STOP_WORDS;
      result =
        error instanceof ApiError && error.status === 409 && error.code === "AGENT_NO_ANSWER"
          ? error.stopNoAnswerCause === "no_responder"
            ? "The stop reached no session. Nothing stopped."
            : null
          : endedWithoutVerdict(error)
            ? stoppedWriteNote(
                what,
                made,
                error instanceof SendStoppedError ? { anew, stopped: error } : { anew }
              )
            : apiErrorMessage(error, "Could not stop the turn.");
    } finally {
      stopping.current = false;
    }
    setStopPress((press) => (press === null ? null : { ...press, result }));
  };
  const sends = useSessionSends(sessionId, () => setOwnSendCount((previous) => previous + 1));
  const [, holdThroughRead] = useReadBound(agentMessagesQuery(sessionId).queryKey);
  const [againReads, setAgainReads] = useState<ReadonlySet<string>>(() => new Set());
  useSessionSendLandings(sessionId, (send, _answer, readBack) => {
    const turn = sentAgainTurn(send.mutationKey);
    if (turn === undefined || readBack === undefined) return;
    setAgainReads((turns) => new Set(turns).add(turn));
    void holdThroughRead(readBack, send.focus ?? null).then(() =>
      setAgainReads((turns) => {
        const rest = new Set(turns);
        rest.delete(turn);
        return rest;
      })
    );
  });
  const sendingAgain = useMemo(() => {
    const turns = new Set(againReads);
    for (const { mutationKey, status } of sends.pending) {
      const turn = sentAgainTurn(mutationKey);
      if (turn !== undefined && status !== "refused") turns.add(turn);
    }
    return turns;
  }, [againReads, sends.pending]);
  const onSend = useCallback(
    (body: string, again?: string, press?: Event) => {
      setStopPress((press) => (press?.result === undefined ? press : null));
      if (again === undefined) {
        sends.send(["agent-live", sessionId], body, mode, press, {
          messageSource: DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
        });
      } else {
        sends.send(["agent-live", sessionId, "send-again", again], body, mode, press, {
          messageSource: DISPATCH_LIVE_VIEW_MESSAGE_SOURCE,
          singleFlight: true,
        });
      }
    },
    [mode, sends, sessionId]
  );
  const settable = settings.reported ? settings.settings.settable : undefined;
  const onPick = useCallback(
    (picked: SwitchRequest) => {
      const request = { ...picked, settable };
      void sessionSwitch
        .run(request, () => switchWrite.mutateAsync({ request, session: sessionId }))
        .catch(() => {});
    },
    [sessionId, sessionSwitch, settable, switchWrite]
  );
  const switchRefusal =
    switchWrite.isError && switchWrite.variables?.session === sessionId ? switchWrite.error : null;
  const switchPending =
    sessionSwitch.pending ||
    (switchWrite.isPending && switchWrite.variables?.session === sessionId);
  const presence = shown === undefined ? undefined : STATUS[shown];
  const noDelivery = noDeliveryLine(agent?.capabilities ?? []);
  const footerRef = useRef<HTMLDivElement>(null);
  const footerRow = useRef<HTMLDivElement>(null);
  const viewRef = useRef<HTMLDivElement>(null);
  const holdParent = useCallback(() => holdLine?.(), [holdLine]);
  const opened = useOpenedSubagent({
    front,
    holdParent,
    returnTo: footerRow,
    root: viewRef,
    sessionId,
    subagents,
  });
  const { child } = opened;
  const threadFront = front && child === null;
  useMarkRepliesRead(sessionId, threadFront ? stored.data : undefined);
  useFootInset(footerRef, threadFront, "page");
  useKeyboardOverlay(viewRef, front);

  const top = (
    <>
      <header
        className={`flex flex-wrap items-center gap-x-3 gap-y-1 pt-1 pr-1 xl:any-pointer-coarse:py-2 xl:any-pointer-coarse:pr-2 ${pressClearance}`}
        data-testid="agent-view-header"
      >
        <Link className={`text-sm ${linkText} ${linkHoverText}`} to="/agents">
          ← Agents
        </Link>
        {}
        <h1 className={`min-w-0 truncate text-lg font-semibold ${textPrimaryOnCanvas}`}>
          <AgentName kind="static" sessionId={sessionId} storedTitle={undefined} />
        </h1>
        {presence === undefined ? null : (
          <span className="flex items-center gap-1.5" title={presence.title}>
            <span
              aria-hidden="true"
              className={`inline-block h-2 w-2 rounded-full ${presence.dot}`}
            />
            <span className={`text-xs ${textMutedOnCanvas}`}>
              {presence.kind === "connection" ? (
                <span className="sr-only">Connection: </span>
              ) : null}
              {presence.label}
            </span>
          </span>
        )}
        {current ? null : refilling ? (
          <AgentListRefilling className={`text-xs ${textMutedOnCanvas}`} />
        ) : isPending ? (
          <span className={`text-xs ${textMutedOnCanvas}`} data-testid="agent-list-loading">
            Loading the live session list…
          </span>
        ) : (
          <span className={`text-xs ${dangerText}`} data-testid="agent-list-unreachable">
            Could not check the live session list — Envoy listener unreachable.
          </span>
        )}
        {agent === undefined ? null : (
          <AgentUnresponsiveNote
            lastSeen={agent.last_seen ?? undefined}
            state={agent.state === "unresponsive" ? "unresponsive" : "running"}
          />
        )}
        <PinButton
          label={pinned ? `Unpin ${label}` : `Pin ${label}`}
          onClick={() => writePin(sessionId, !pinned)}
          pinned={pinned}
          title={pinned ? "Unpin agent" : "Pin agent"}
        />
        <div className="ml-auto flex shrink-0 items-center gap-2">
          {paneHasRoom ? (
            <span className={paneFits ? "flex" : "invisible flex"}>
              <Button
                aria-controls={paneShown ? paneId : undefined}
                aria-expanded={paneShown}
                data-testid="agent-activity-toggle"
                onClick={() => setPaneOpen(!paneOpen)}
                variant="secondary-compact"
              >
                Activity
              </Button>
            </span>
          ) : null}
          {paneControls}
        </div>
      </header>
      {stored.isError ? (
        <p className={`mt-2 text-sm ${dangerText}`}>
          Could not load your messages with this session.
        </p>
      ) : null}
      {status === "unavailable" ? (
        <p className={`mt-2 text-sm ${dangerText}`} data-testid="agent-stream-unavailable">
          This Dispatch cannot reach the session's conversation.
        </p>
      ) : null}
      {}
      {current && agent !== undefined && noDelivery !== undefined ? (
        <p className={`mt-2 text-sm ${dangerText}`} data-testid="agent-takes-no-messages">
          {noDelivery}
        </p>
      ) : null}
      {current && agent?.held_messages?.count ? (
        <p className={`mt-2 text-sm ${dangerText}`} data-testid="agent-holds-messages">
          {heldLine(agent.held_messages.count, agent.held_messages.reason)}
        </p>
      ) : null}
      {switchRefusal === null ? null : (
        <p className={`mt-2 text-sm ${dangerText}`} data-testid="agent-send-error">
          {}
          {switchRefusal instanceof SendStoppedError
            ? stoppedWriteNote("the switch", "sent", {
                anew: "Picking a model or thinking level again sends a new switch.",
              })
            : (unansweredChange(switchRefusal) ??
              `Could not send: ${apiErrorMessage(switchRefusal, "could not reach the session")}`)}
        </p>
      )}
      {}
    </>
  );
  const thread = (
    <>
      <ErrorBoundary region="this conversation" resetKey={sessionId}>
        <AgentRuntimeThread
          activityShown={listsDrawn !== "pills"}
          commands={commands}
          conversation={conversation}
          empty={texts?.empty ?? (replays > 0 ? NOTHING_YET_TEXT : WAITING_TEXT)}
          firstScreenReady={
            replays > 0 || ["crowded", "not-answering", "unavailable"].includes(status)
          }
          front={threadFront}
          history={history}
          lineHold={lineHold}
          pictureReports={pictureReports}
          modes={modes}
          notice={texts?.notice}
          onPickMode={setPicked}
          onSend={onSend}
          ownSendCount={ownSendCount}
          sends={sends}
          placeholder={
            switchPending
              ? "Waiting for the session to answer the switch…"
              : `Delivered as ${MODE_LABELS[mode]} — Message ${label}…`
          }
          replayCount={replays}
          replayedIds={replayedIds}
          reportsSaved={fromLauncherLog || agent?.capabilities?.includes("acp") === true}
          resetKey={sessionId}
          rowsSince={rowsSince}
          sendAgain={{ pending: sendingAgain, press: onSend }}
          sendDisabled={switchPending}
          sessionId={sessionId}
          sessionListed={current ? agent !== undefined : undefined}
          stop={{
            control:
              stopTurn === null
                ? undefined
                : {
                    busy: (stopPress !== null && stopPress.result === undefined) || stopEnding,
                    press: () => void onStop(stopTurn),
                  },
            outcome: stopOutcome,
            unavailable: stopUnavailable,
          }}
          stored={stored.data}
          storedPending={stored.isPending}
          streamStatus={status}
          viewer={viewer?.kind === "user" ? viewer.login : undefined}
        />
      </ErrorBoundary>
      <div className={`shrink-0 ${HIDDEN_WITH_KEYBOARD}`} ref={footerRef}>
        {}
        <div
          className="mt-2 flex items-center gap-2 text-xs xl:any-pointer-coarse:pb-2"
          data-testid="agent-composer-footer"
          ref={footerRow}
          tabIndex={-1}
          {...{ [DIALOG_RETURN_ATTRIBUTE]: "" }}
        >
          <div
            className="flex min-w-0 flex-1 flex-wrap items-center gap-x-3 gap-y-1 xl:any-pointer-coarse:gap-y-4"
            data-testid="agent-composer-facts"
          >
            <Select<MessageDeliveryMode>
              items={MODE_LABELS}
              onOpenChange={setModesOpen}
              onValueChange={setPicked}
              open={modesOpen}
              value={mode}
            >
              <SelectTrigger
                aria-label="Delivery mode"
                className="shrink-0"
                data-testid="agent-delivery-picker"
                sizing="content"
              >
                <SelectValue />
                <Icon name="chevron-down" />
              </SelectTrigger>
              <SelectPopup align="start" aria-label="Delivery modes">
                {modes.map((candidate) => (
                  <SelectItem key={candidate} value={candidate}>
                    {MODE_LABELS[candidate]}
                  </SelectItem>
                ))}
              </SelectPopup>
            </Select>
            {}
            {agent === undefined && current ? (
              <span className={`min-w-0 ${textMutedOnCanvas}`} data-testid="agent-not-listed">
                Not in the live session list — it may have ended.
              </span>
            ) : null}
            {agent === undefined ? null : (
              <span className="flex min-w-0 flex-1 basis-48 items-center gap-x-3">
                <span
                  className={`min-w-0 truncate ${textMutedOnCanvas}`}
                  data-testid="agent-footer-machine"
                  title={`The machine this session runs on: ${sessionMachineAndHost(agent)}`}
                >
                  {sessionMachineAndHost(agent)}
                </span>
                {}
                <span
                  className={`flex min-w-24 flex-1 items-center truncate ${textMutedOnCanvas}`}
                  data-testid="agent-footer-dir"
                >
                  <TruncatedText className="min-w-0 flex-1" title={agent.dir}>
                    {agent.dir}
                  </TruncatedText>
                </span>
              </span>
            )}
            <span
              className="flex min-w-0 max-w-full flex-wrap items-center gap-x-3 gap-y-1 empty:hidden xl:any-pointer-coarse:gap-y-4"
              data-testid="agent-session-group"
            >
              <SessionSettings onPick={onPick} pending={switchPending} view={settings} />
            </span>
          </div>
          <span className="flex shrink-0 items-center">
            <ContextRing
              onOpenChange={setContextOpen}
              open={contextOpen}
              usage={conversation.context}
            />
          </span>
        </div>
        {}
        <SessionSwitchLines notice={settings.notice} status={sessionSwitch.status} />
      </div>
    </>
  );
  return (
    <div
      className={`flex min-h-0 flex-1 flex-col ${canvasText} ${KEYBOARD_VIEW_CLASSES}`}
      data-testid="agent-conversation"
      ref={viewRef}
    >
      {top}
      <SubagentOpener.Provider value={opened.open}>
        <div className="flex min-h-0 flex-1 gap-4" ref={setPanes}>
          <div className="relative flex min-h-0 min-w-0 flex-1 flex-col">
            <div
              aria-hidden={child === null ? undefined : true}
              className={
                child === null
                  ? "flex min-h-0 min-w-0 flex-1 flex-col"
                  : "invisible absolute inset-0 flex min-h-0 min-w-0 flex-col"
              }
              inert={child !== null}
            >
              <PillSheet.Provider value={width === null || paneHasRoom ? null : panes}>
                {thread}
              </PillSheet.Provider>
            </div>
            {child === null ? null : (
              <ErrorBoundary
                key={child.transcriptCursor}
                region="this subagent's transcript"
                resetKey={child.transcriptCursor}
              >
                <SubagentTranscript
                  back={opened.back}
                  front={front}
                  lineHold={childLine}
                  listed={opened.listed}
                  sessionId={sessionId}
                  subagent={child}
                  viewRef={opened.viewRef}
                />
              </ErrorBoundary>
            )}
          </div>
          {paneShown ? (
            <ErrorBoundary region="the activity pane" resetKey={sessionId}>
              <ActivityPane id={paneId} plan={plan} subagents={subagents} />
            </ErrorBoundary>
          ) : null}
        </div>
      </SubagentOpener.Provider>
      <LiveAnnouncer {...announcement} />
    </div>
  );
}
