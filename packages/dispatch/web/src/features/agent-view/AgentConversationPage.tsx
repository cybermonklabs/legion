import type { MessageDeliveryMode } from "@legion/contracts";
import { DELIVERY_CAPABILITIES } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_LIVE_VIEW_MESSAGE_SOURCE } from "@legion/contracts/dispatch-api-limits";
import {
  Icon,
  Select,
  SelectItem,
  SelectPopup,
  SelectTrigger,
  SelectValue,
} from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { ApiError, agentMessageRequest, apiErrorMessage, interruptRequest } from "../../api/client";
import { dispatchNow } from "../../api/dispatch-clock";
import { agentMessagesQuery, whoAmIQuery } from "../../api/queries";
import { useReadBound } from "../../api/read-bound";
import type { Message } from "../../api/types";
import { ContextRing } from "../../components/ContextRing";
import { pressOfWrite, useFocusPlace } from "../../components/focus-place";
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
import {
  ACTIVITY_PANE_FITS_PX,
  ActivityPane,
  ActivityPaneToggle,
  useDrawnAtLeast,
} from "./ActivityPane";
import { PillSheetContainer } from "./ActivityPills";
import { AgentRuntimeThread } from "./AgentRuntimeThread";
import { type CallChild, sessionCommands, sessionSettingsView } from "./conversation";
import { interruptWrite } from "./interrupt-write";
import { SessionSettings, SessionSwitchLines } from "./SessionSettings";
import {
  HIDDEN_WITH_KEYBOARD,
  KEYBOARD_VIEW_CLASSES,
  useKeyboardOverlay,
} from "./use-keyboard-overlay";
import { type SwitchRequest, switchMessageInput, useSessionSwitch } from "./use-session-switch";
import { type AgentStreamStatus, useAgentStream } from "./useAgentStream";

type Presence = AgentStreamStatus | "not-listed";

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
  live: connectionPresence(liveDotBg, "Live"),
  "not-answering": connectionPresence(connectionDotFailed, "Not answering"),
  "not-listed": {
    dot: connectionDotFailed,
    kind: "list",
    label: "Not in the session list",
    title: LEFT_LIST_WORDS,
  },
  reconnecting: connectionPresence(connectionDotConnecting, "Reconnecting"),
  unavailable: connectionPresence(
    connectionDotFailed,
    "This session's conversation is unavailable"
  ),
};

type ListFact = "gone" | "unresponsive";

function livePresence(
  status: AgentStreamStatus,
  listFact: ListFact | undefined
): Presence | undefined {
  if (status !== "live" && status !== "connecting") return status;
  if (listFact === "unresponsive") return undefined;
  return listFact === "gone" ? "not-listed" : status;
}

const NOT_ANSWERING_WHY =
  "This session is not answering the live view: its plugin does not stream its conversation, or the session is no longer running.";

export const NOT_ANSWERING_EMPTY_TEXT = `${NOT_ANSWERING_WHY} Nothing appears here until it answers.`;

export const NOT_ANSWERING_NOTICE = `${NOT_ANSWERING_WHY} No new turns arrive until it answers.`;

export const NOT_ANSWERING_GAP_NOTICE = `${NOT_ANSWERING_WHY} Records may be missing. Nothing the session streams appears here until it answers.`;

export const MISSED_HEARTBEATS_TEXT =
  "This session has missed its heartbeats, so the live session list marks it unresponsive. It has not ended.";

export const LEFT_LIST_TEXT = `${LEFT_LIST_WORDS}.`;

export const NOTHING_YET_TEXT = "Nothing yet. This session's next turn appears here as it happens.";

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
  streamed: boolean,
  listFact: ListFact | undefined
): SilenceTexts | undefined {
  const listed = listFact === undefined ? undefined : LIST_FACT_TEXT[listFact];
  if (!relaySilent) return listed === undefined ? undefined : { empty: listed, notice: listed };
  const notice = streamed ? NOT_ANSWERING_GAP_NOTICE : NOT_ANSWERING_NOTICE;
  if (listed === undefined) {
    return { empty: NOT_ANSWERING_EMPTY_TEXT, notice };
  }
  return {
    empty: `${NOT_ANSWERING_EMPTY_TEXT} ${listed}`,
    notice: `${notice} ${listed}`,
  };
}

const MODE_ORDER: Record<MessageDeliveryMode, number> = { aside: 1, btw: 2, steer: 0 };

function deliveryModes(capabilities: readonly string[]): MessageDeliveryMode[] {
  const advertised = deliveryModesOf(capabilities).sort(
    (left, right) => MODE_ORDER[left] - MODE_ORDER[right]
  );
  return advertised.length === 0 ? ["aside"] : advertised;
}

function sentAgainTurn(mutationKey: readonly string[]): string | undefined {
  const [scope, , action, turn] = mutationKey;
  return scope === "agent-live" && action === "send-again" ? turn : undefined;
}

export function AgentConversationPage({
  besideAnother = false,
  front,
  paneControls,
  sessionId,
}: {
  besideAnother?: boolean;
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
    dispatchCards,
    hasReplayOrCommands,
    history,
    replayedIds,
    replays,
    responding,
    status,
  } = useAgentStream(sessionId);
  const { turn } = conversation;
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
  const shown = livePresence(status, listFact);
  const texts = silenceTexts(responding === false, conversation.messages.length > 0, listFact);
  const settings = sessionSettingsView(conversation, responding, replays);
  const modes = useMemo(
    () => deliveryModes(current ? (agent?.capabilities ?? []) : DELIVERY_CAPABILITIES),
    [agent?.capabilities, current]
  );
  const [picked, setPicked] = useState<MessageDeliveryMode | null>(null);
  const mode = picked !== null && modes.includes(picked) ? picked : (modes[0] ?? "aside");
  const [contextOpen, setContextOpen] = useState(false);
  const listed = sessionCommands(conversation);
  const commands =
    mode === "btw" || listed === undefined || listed.length === 0 ? undefined : listed;

  const stored = useQuery(agentMessagesQuery(sessionId));
  useMarkRepliesRead(sessionId, front ? stored.data : undefined);
  const [windowRead, setWindowRead] = useState<number>();
  const { refetch: readStored } = stored;
  const onWindowEnd = useCallback(async () => {
    // Before the read: a time taken once it answered can be past an accept its rows do not show.
    const at = dispatchNow();
    let read = await readStored();
    while (read.isFetching) read = await readStored({ cancelRefetch: false });
    if (read.isError) return false;
    setWindowRead(at);
    return true;
  }, [readStored]);
  const viewer = useQuery(whoAmIQuery()).data;
  const sessionSwitch = useSessionSwitch(sessionId, stored.data);
  const [ownSendCount, setOwnSendCount] = useState(0);
  const queryClient = useQueryClient();
  const switchWrite = useKeyedWrite<Message, { request: SwitchRequest; session: string }>({
    inline: true,
    label: ({ request }) =>
      request.kind === "model"
        ? `Switch ${label}'s model to ${request.value}`
        : `Switch ${label}'s thinking level to ${request.value}`,
    onSuccess: (_message, { session }) => {
      if (session === sessionId) setOwnSendCount((previous) => previous + 1);
      void queryClient.invalidateQueries({ queryKey: agentMessagesQuery(session).queryKey });
    },
    target: ({ session }) => `session:${session}`,
    request: ({ request, session }) => agentMessageRequest(session, switchMessageInput(request)),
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
  const onPick = useCallback(
    (request: SwitchRequest) =>
      void sessionSwitch
        .run(request, () => switchWrite.mutateAsync({ request, session: sessionId }))
        .catch(() => {}),
    [sessionId, sessionSwitch, switchWrite]
  );
  const switchRefusal =
    switchWrite.isError && switchWrite.variables?.session === sessionId ? switchWrite.error : null;
  const switchPending =
    sessionSwitch.pending ||
    (switchWrite.isPending && switchWrite.variables?.session === sessionId);
  const presence = shown === undefined ? undefined : STATUS[shown];
  const noDelivery = noDeliveryLine(agent?.capabilities ?? []);
  const footerRef = useRef<HTMLDivElement>(null);
  useFootInset(footerRef, front, "page");
  const viewRef = useRef<HTMLDivElement>(null);
  useKeyboardOverlay(viewRef, front);
  const [paneOpen, setPaneOpen] = useUserPreference(
    "agents.activity-pane",
    (stored) => stored !== "closed",
    (open) => (open ? "open" : "closed")
  );
  const wide = useDrawnAtLeast(viewRef, ACTIVITY_PANE_FITS_PX);
  const paneShown = wide && paneOpen;
  const handOffToggle = useFocusPlace(
    (element) => element,
    () =>
      viewRef.current?.querySelector<HTMLElement>('[data-testid="agent-activity-toggle"]') ?? null
  );
  const [openedSubagents, setOpenedSubagents] = useState<readonly CallChild[]>([]);
  const openSubagent = useCallback((child: CallChild) => setOpenedSubagents([child]), []);

  return (
    <div
      className={`@container relative flex min-h-0 flex-1 flex-col ${canvasText} ${KEYBOARD_VIEW_CLASSES}`}
      data-testid="agent-conversation"
      ref={viewRef}
    >
      <header
        className="flex flex-wrap items-center gap-x-3 gap-y-1"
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
        {wide && !paneOpen ? (
          <ActivityPaneToggle
            handOff={handOffToggle}
            onPress={() => setPaneOpen(true)}
            open={false}
          />
        ) : null}
        {paneControls}
      </header>
      <div className="flex min-h-0 flex-1 gap-4">
        <div className="flex min-h-0 min-w-0 flex-1 flex-col">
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
          {switchRefusal === null ? null : (
            <p className={`mt-2 text-sm ${dangerText}`} data-testid="agent-send-error">
              {}
              {switchRefusal instanceof SendStoppedError
                ? stoppedWriteNote("the switch", "sent", {
                    anew: "Picking a model or thinking level again sends a new switch.",
                  })
                : `Could not send: ${apiErrorMessage(switchRefusal, "could not reach the session")}`}
            </p>
          )}
          {}
          <PillSheetContainer.Provider value={viewRef}>
            <ErrorBoundary region="this conversation" resetKey={sessionId}>
              <AgentRuntimeThread
                activity={{
                  onOpenSubagents: setOpenedSubagents,
                  openedSubagents,
                  pills: !paneShown,
                  sessionName: label,
                  wide,
                }}
                announceAs={besideAnother ? label : undefined}
                commands={commands}
                conversation={conversation}
                dispatchCards={dispatchCards}
                empty={texts?.empty ?? NOTHING_YET_TEXT}
                firstScreenReady={
                  replays > 0 || status === "not-answering" || status === "unavailable"
                }
                front={front}
                history={history}
                modes={modes}
                notice={texts?.notice}
                onPickMode={setPicked}
                onSend={onSend}
                onWindowEnd={onWindowEnd}
                ownSendCount={ownSendCount}
                sends={sends}
                placeholder={
                  switchPending
                    ? "Waiting for the session to answer the switch…"
                    : `Delivered as ${MODE_LABELS[mode]} — Message ${label}…`
                }
                replayCount={replays}
                replayedIds={replayedIds}
                resetKey={sessionId}
                sendAgain={{ pending: sendingAgain, press: onSend }}
                sendDisabled={switchPending}
                sessionId={sessionId}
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
                windowRead={windowRead}
              />
            </ErrorBoundary>
          </PillSheetContainer.Provider>
          <div
            className={`shrink-0 ${HIDDEN_WITH_KEYBOARD}`}
            hidden={openedSubagents.length > 0}
            ref={footerRef}
          >
            {}
            <div
              className="mt-2 flex items-center gap-2 text-xs"
              data-testid="agent-composer-footer"
              tabIndex={-1}
              {...{ [DIALOG_RETURN_ATTRIBUTE]: "" }}
            >
              <div
                className="flex min-w-0 flex-1 flex-wrap items-center gap-x-3 gap-y-1"
                data-testid="agent-composer-facts"
              >
                <Select<MessageDeliveryMode>
                  items={MODE_LABELS}
                  onValueChange={setPicked}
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
                    <span
                      className={`flex min-w-[8em] flex-1 items-center truncate ${textMutedOnCanvas}`}
                      data-testid="agent-footer-dir"
                    >
                      <TruncatedText className="min-w-0 flex-1" title={agent.dir}>
                        {agent.dir}
                      </TruncatedText>
                    </span>
                  </span>
                )}
                <span
                  className="flex min-w-0 max-w-full flex-wrap items-center gap-x-3 gap-y-1 empty:hidden"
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
        </div>
        {paneShown ? (
          <ErrorBoundary region="the activity pane" resetKey={sessionId}>
            <ActivityPane
              handOff={handOffToggle}
              onClose={() => setPaneOpen(false)}
              onOpenSubagent={openSubagent}
              plan={conversation.plan?.plan}
              subagents={conversation.subagents}
            />
          </ErrorBoundary>
        ) : null}
      </div>
    </div>
  );
}
