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
import type { Message } from "../../api/types";
import { ContextRing } from "../../components/ContextRing";
import { useFocusPlace } from "../../components/focus-place";
import { PinButton } from "../../components/PinButton";
import { AgentListRefilling } from "../../components/QueryError";
import { TruncatedText } from "../../components/TruncatedText";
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
import { AgentRuntimeThread } from "./AgentRuntimeThread";
import { type CallChild, sessionCommands, sessionSettingsView } from "./conversation";
import { SessionSettings, SessionSwitchLines } from "./SessionSettings";
import {
  HIDDEN_WITH_KEYBOARD,
  KEYBOARD_VIEW_CLASSES,
  useKeyboardOverlay,
} from "./use-keyboard-overlay";
import { type SwitchRequest, switchMessageInput, useSessionSwitch } from "./use-session-switch";
import { type AgentStreamStatus, useAgentStream } from "./useAgentStream";

/** What the header's presence can say: the relay connection and whether the session answers it,
 *  or, for a session the registry's last list no longer holds, that fact (`not-listed`,
 *  `livePresence`). Not whether the agent is running, which the header's `AgentName` mark shows. */
type Presence = AgentStreamStatus | "not-listed";

/** What the registry's last list shows of a session this view saw it hold, once it no longer
 *  holds it: the one wording of that fact, which the header's title says as it stands (`STATUS`)
 *  and the transcript as a sentence (`LEFT_LIST_TEXT`). */
export const LEFT_LIST_WORDS = "The live session list no longer holds this session";

/** How the header draws a presence: its dot, its words, its title, and what it names. A
 *  `connection` presence is the view's connection to the session's conversation, titled so and
 *  read to a screen reader after "Connection: "; a `list` presence is a fact of the registry's
 *  list, which is no connection, so it is titled with what the list shows and read as its words
 *  alone. */
interface PresenceView {
  readonly dot: string;
  readonly kind: "connection" | "list";
  readonly label: string;
  readonly title: string;
}

/** A presence that names the view's connection to the session's conversation. */
function connectionPresence(dot: string, label: string): PresenceView {
  return {
    dot,
    kind: "connection",
    label,
    title: `Connection to the session's conversation: ${label}`,
  };
}

/** Each presence as the header draws it. */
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

/** What the registry says of the session: the word of the last read of its state row, which
 *  `useAgentStates` keeps in `agents` through a failed read. `unresponsive`: the list holds the
 *  session as missing its heartbeats. `gone`: the list no longer holds the session, which this
 *  view has seen it hold - it left the registry. A failed read - the list refilling, the listener
 *  down - brings no list, so it neither ends a fact nor starts one: only a later read that returns
 *  a list does. A frame of the session's does not either, so a session that still streams keeps
 *  the list's word until the list says otherwise. */
type ListFact = "gone" | "unresponsive";

/**
 * What the header's presence says, or undefined for none. The stream's status stands as it is
 * wherever the view's connection does not: a refusal and a lost socket are the view's own
 * connection, and Not answering is the relay's word, which `streamStatus` already reads; no fact
 * of the list changes them, and the transcript goes on saying the silence beneath them. Over a
 * connection that stands, a session the registry's last list no longer holds reads as that fact
 * rather than Live. A session the list holds as unresponsive gets no presence: the header's
 * `AgentUnresponsiveNote` names its state and when it was last seen, and is the header's word on
 * it, where Live would deny what the list says and Not answering would deny the turns it may
 * still stream. No frame ends either of the list's facts, and no failed read of the list does:
 * only the next list a read returns. The note reads the same kept rows, so a refilling or
 * unreachable list never leaves Live beside it.
 */
function livePresence(
  status: AgentStreamStatus,
  listFact: ListFact | undefined
): Presence | undefined {
  if (status !== "live" && status !== "connecting") return status;
  if (listFact === "unresponsive") return undefined;
  return listFact === "gone" ? "not-listed" : status;
}

/** The relay's causes for a session nobody answers on its control subject, which each of the
 *  relay's texts below opens with. They are the relay's alone: the registry's facts show neither
 *  cause, so its texts name neither. */
const NOT_ANSWERING_WHY =
  "This session is not answering the live view: its plugin does not stream its conversation, or the session is no longer running.";

/** What an empty transcript says while the relay hears nobody from the session: alone, or before
 *  the registry's sentence where its last list says the session is silent too (`silenceTexts`). */
export const NOT_ANSWERING_EMPTY_TEXT = `${NOT_ANSWERING_WHY} Nothing appears here until it answers.`;

/** What the transcript says while the relay hears nobody but the view still holds turns, none of
 *  them the session's own: above the session's own it says `NOT_ANSWERING_GAP_NOTICE`. */
export const NOT_ANSWERING_NOTICE = `${NOT_ANSWERING_WHY} No new turns arrive until it answers.`;

/** The line above a transcript that holds turns of the session's own - replayed, streamed, kept
 *  through a rebuild or loaded from its history - once the relay says nobody answers: turns the
 *  session took after the last that reached the view may be missing from this view - Dispatch
 *  ends a view whose session stops answering while the view waits for its replay, and the view
 *  opened again hears that nobody answers - and nothing streams in until it answers. Alone, or
 *  before the registry's sentence (`silenceTexts`). */
export const NOT_ANSWERING_GAP_NOTICE = `${NOT_ANSWERING_WHY} Records may be missing. Nothing the session streams appears here until it answers.`;

/** What the transcript says, in its empty slot and above its turns alike, while the registry's
 *  last list holds the session as unresponsive - alone, or after the relay's text where the relay
 *  says the session is silent too (`silenceTexts`): why the list says so, and that the session has
 *  not ended - it keeps its roles and claims (`AgentUnresponsiveNote`). It says nothing of the
 *  stream, which the list does not show: turns may still arrive under it, and a refused view gets
 *  none. No frame ends the list's word, so the line stays true above turns that arrive under it. */
export const MISSED_HEARTBEATS_TEXT =
  "This session has missed its heartbeats, so the live session list marks it unresponsive. It has not ended.";

/** What the transcript says, in its empty slot and above its turns alike, once the registry's
 *  last list no longer holds a session this view saw it hold - alone, or after the relay's text
 *  where the relay says the session is silent too (`silenceTexts`): what the list shows, and
 *  neither that the session ended nor anything of its stream, which the list does not say. No
 *  frame ends the list's word, so the line stays true above turns that arrive under it. */
export const LEFT_LIST_TEXT = `${LEFT_LIST_WORDS}.`;

/** What an empty transcript says of a session that answers the view, or has not said yet. */
export const NOTHING_YET_TEXT = "Nothing yet. This session's next turn appears here as it happens.";

/** What the transcript says of a silent session: in its empty slot, and in the line above a
 *  transcript that holds turns. */
interface SilenceTexts {
  readonly empty: string;
  readonly notice: string;
}

/** The registry's sentence for each of its facts. A list fact says the same in the empty slot and
 *  above turns, since it promises nothing about the transcript. */
const LIST_FACT_TEXT: Record<ListFact, string> = {
  gone: LEFT_LIST_TEXT,
  unresponsive: MISSED_HEARTBEATS_TEXT,
};

/**
 * What the transcript says of the session's silence, each source in its own words, or undefined
 * while neither says the session is silent. The relay and the registry each see a session fall
 * silent in their own time - the relay when nobody answers its control subject (`relaySilent`),
 * the registry on its poll (`listFact`) - so either is enough, and a session that stops while its
 * view is open reads as silent once the first of them notices. Where both hold, the texts name
 * each, the relay's reason first, since it is the one that says nothing streams, and then the
 * registry's sentence: each source's words are its own, so neither is folded into the other's
 * and neither hides it. The relay has three texts: one for an empty transcript, one above turns,
 * and one above turns of the session's own that reached this view (`streamed`), which also says
 * that records may be missing. `relaySilent` is the relay's last answer, not the socket, which a
 * reconnect leaves in place until the relay answers again, so a lost socket takes back no text the
 * view showed; and `listFact` is the registry's last list, so a failed read of it takes back none
 * either.
 */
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

/** Where each mode stands in the composer. Send comes first wherever the session takes it, since
 *  that is Enter at its terminal, and Aside next, so a session that advertises Aside and no Send
 *  opens on Aside. A mode the contracts add must be placed here before it compiles. */
const MODE_ORDER: Record<MessageDeliveryMode, number> = { aside: 1, btw: 2, steer: 0 };

/** The modes a human can talk to a session in, narrowed to the ones it advertises, in
 *  `MODE_ORDER`; the first is what the composer sends until the human picks. A session that lists
 *  no delivery mode is still offered Aside, so a send to it records a failed attempt, which the
 *  page warns of above the thread. */
function deliveryModes(capabilities: readonly string[]): MessageDeliveryMode[] {
  const advertised = deliveryModesOf(capabilities).sort(
    (left, right) => MODE_ORDER[left] - MODE_ORDER[right]
  );
  return advertised.length === 0 ? ["aside"] : advertised;
}

/**
 * One session's live view: its thread, its message box, and the one row under the message box,
 * which says what a message is delivered as, where the session runs, what it runs on and how
 * full its window is. That row's groups, in this order: Facts and Window (the context ring).
 * Facts holds three groups, in this order: Delivery (the mode picker), Place (the machine and the
 * directory, or the line that the session is not listed) and Session (the model and thinking
 * pickers, `SessionSettings`). A row too narrow for all three facts moves the last group that
 * does not fit to the next line whole; inside Place the machine and the directory shorten to an
 * ellipsis, each with its whole text as its title, so on a laptop the row is one line and nothing
 * scrolls sideways at any width. Window sits outside the facts, so the ring keeps the box's right
 * edge however the facts wrap, and its panel opens upwards from there.
 */
export function AgentConversationPage({
  besideAnother = false,
  front,
  paneControls,
  sessionId,
}: {
  /** Whether the page shows another live view beside this one, so each announcement of its live
   *  region begins with the session's name. */
  besideAnother?: boolean;
  /** A visible pane marks replies read. A mounted view behind it does not. */
  front: boolean;
  paneControls?: ReactNode;
  /** The session this view shows. It comes from the shell, not from the route: the view outlives
   *  the address that opened it. */
  sessionId: string;
}): ReactNode {
  const { agents, current, isPending, refilling } = useAgentStates({ sessions: [sessionId] });
  const agent = agents.find((candidate) => candidate.session_id === sessionId);
  // The session a list has held, while this view shows it: only a session the view has seen
  // listed can leave the list. `agents` holds only rows a read returned, kept through a failed
  // one, so a row there is a list's word whether or not the latest read succeeded. One the list
  // never held may still answer the relay, and its view reads live. Kept by id, so a view moved to
  // another session starts with nothing seen.
  const [seenListed, setSeenListed] = useState<string | null>(null);
  if (agent !== undefined && seenListed !== sessionId) setSeenListed(sessionId);
  // The registry gives the composer and pin control the same name as the header.
  const label = useAgentText(sessionId).sessionText(sessionId, undefined);
  // The pin is the person's, not this browser's (INFRA-812): pinning here lists the session in
  // the rail, as pinning its row on the Agents page does, and either place unpins it.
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
  // What the registry's last list says of the session, read from the kept rows: it holds the
  // session as unresponsive, or no longer at all. That list's word stands through a failed read -
  // refilling or unreachable - since only a read that returns a list changes it, as it does for
  // the header's `AgentUnresponsiveNote`, which reads the same kept rows: the header never reads
  // Live beside that note. The header's presence reads it over a connection that stands; the
  // empty slot and the line read it, after the relay's word, whatever the socket does.
  const listFact: ListFact | undefined =
    agent?.state === "unresponsive"
      ? "unresponsive"
      : agent === undefined && seenListed === sessionId
        ? "gone"
        : undefined;
  const shown = livePresence(status, listFact);
  // What the transcript says in its empty slot and in the line above its turns: the words of
  // whichever of the relay and the registry's last list says the session is silent, or of both,
  // or, for a session that answers the view or has not said yet, `NOTHING_YET_TEXT` in
  // the slot and no line. Saying "the next turn appears here" to a viewer of a silent session
  // was a promise the page could not keep. A session the relay hears nobody from is not always
  // one with a newer plugin to install - it may have been started without its plugin, or have
  // ended - so the relay's texts name what may be true of the session rather than telling their
  // reader to upgrade, and the list's texts say only what the list shows. The relay keeps asking
  // and the registry is read again on its poll, so a session that answers again turns this
  // around without a reload, and the wording stays neutral until either says it is silent.
  // `conversation.messages` holds the session's own turns alone - replayed, streamed, kept through
  // a rebuild or loaded from its history - and none of the messages Dispatch keeps (`stored`).
  const texts = silenceTexts(responding === false, conversation.messages.length > 0, listFact);
  // The model and thinking level the session runs now (INFRA-195), next to its title: what its
  // newest `settings` frame reports, or, for a session that reports none, the most recent
  // assistant turn's own model (LEGION-548), nothing guessed for a client that never sends one.
  const settings = sessionSettingsView(conversation, responding, replays);
  // Only a current list says what the session takes: while it is refilling or unreachable every
  // mode is offered, as unknown, rather than narrowed to what an empty or earlier list says. One
  // list until either changes: the page renders at every frame of the stream, and the `/` list
  // would put its highlight back on its first row for a new one (`AgentThread`'s `NO_COMMANDS`).
  const modes = useMemo(
    () => deliveryModes(current ? (agent?.capabilities ?? []) : DELIVERY_CAPABILITIES),
    [agent?.capabilities, current]
  );
  // The human's pick holds only while the session still offers it: the session list loads after
  // the page, and a pick the session does not advertise would be refused.
  const [picked, setPicked] = useState<MessageDeliveryMode | null>(null);
  const mode = picked !== null && modes.includes(picked) ? picked : (modes[0] ?? "aside");
  // Whether the context ring's panel stands open. The reader opens and closes it; a session that
  // stops reporting its window leaves an open panel open, saying so (`ContextRing`).
  const [contextOpen, setContextOpen] = useState(false);
  // The slash commands the composer completes (LEGION-394). The session runs typed input only
  // from a Send or an Aside, so a BTW, a side question it answers, offers none; nor does a
  // session that sent no list, whose host cannot run typed input.
  const listed = sessionCommands(conversation);
  const commands =
    mode === "btw" || listed === undefined || listed.length === 0 ? undefined : listed;

  // The human's direct messages and the session's replies to them, as Dispatch stores them. A
  // person's Send or Aside to a session that takes one becomes the session's own user turn, which
  // the stream carries tagged with this message's id, and the thread shows it once; one the
  // stream carries untagged shows twice (`packages/pi-envoy/README.md`, "A person's message from
  // Dispatch", says when). A BTW, an issue message, and any message to a session that takes no
  // user turn from Envoy arrive as notices the stream has no frame for, and the session answers
  // them with a `dispatch message` command, which the stream shows only as a `bash` tool call whose
  // arguments hold that command. Without these the thread would show replies to messages the human
  // cannot see, and no replies at all.
  const stored = useQuery(agentMessagesQuery(sessionId));
  // Seeing them is reading them, so only the view the person is looking at marks them read, as
  // the Agents page's collapsed row does.
  useMarkRepliesRead(sessionId, front ? stored.data : undefined);
  // Dispatch's time as the page started the last stored read made at a Send's accept window's end
  // that answered (`AgentRuntimeThread`). The page holds it, not the view: a render of the page
  // draws the read's newest answer, so the read's rows reach the view with the time, where a
  // render of the view alone would draw that time over the rows of the read before.
  const [windowRead, setWindowRead] = useState<number>();
  const { refetch: readStored } = stored;
  const onWindowEnd = useCallback(async () => {
    // Taken before the read: Dispatch serves it some time after, and a time read once it answered
    // can be past an accept made after it was served, which its rows do not show.
    const at = dispatchNow();
    let read = await readStored();
    // A read that starts while this one is out cancels it, and that one started later still.
    while (read.isFetching) read = await readStored({ cancelRefetch: false });
    if (read.isError) return false;
    setWindowRead(at);
    return true;
  }, [readStored]);
  const viewer = useQuery(whoAmIQuery()).data;
  // The header's switch, one at a time; while one waits for the session's answer neither picker
  // nor Send takes another, so this page's next prompt reaches the session after the switch.
  const sessionSwitch = useSessionSwitch(sessionId, stored.data);
  // One per message of this viewer's the session accepted, which takes the thread back to its
  // live end (`use-live-follow.ts`). Bumped after the write lands, only if the reader is still on
  // the session it went to, and never on a refusal: the reason renders in the message's own turn,
  // where a reader who has scrolled back can read it without being taken away from what they
  // were reading.
  const [ownSendCount, setOwnSendCount] = useState(0);
  // A header pick is its own keyed write, not a composer send: it needs the stored message id to
  // follow the session's answer, and its pending state holds the next message until that answer.
  // It goes in the session's line with every message to it (`session:<id>`), and its refusal is
  // shown here, on the session it went to.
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
  // MountedLiveViews keys the page by session. A replay can replace the thread, but not this
  // press or its outcome. An undefined result is still pending; null means an uncertain stop.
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
  const stopWrite = useKeyedWrite({
    inline: true,
    label: () => "Stop turn",
    made: STOPPED_TURN_STOP_WORDS.made,
    request: (turnId: string) => interruptRequest(sessionId, { turn_id: turnId }),
    target: () => `stop:${sessionId}`,
  });
  const onStop = async (turnId: string) => {
    if (stopping.current) return;
    stopping.current = true;
    setStopPress({ ended: false, turnId });
    let result: string | null;
    try {
      const answer = await stopWrite.mutateAsync(turnId);
      switch (answer?.outcome) {
        case "stopped":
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
      // A stop that ended without Dispatch's verdict - the reader stopped it, its key ran out, or
      // Dispatch refused it after an attempt that may have landed unseen - may have been made, so
      // it never says the turn could not be stopped, as Dispatch's own refusal or an error does.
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
  // Each message is a write of its own in the app's write store, held for its session rather than
  // this view, so every attempt carries its key and a refusal stays for Retry or Discard. The
  // session's Agents row shows and acts on the same writes.
  const sends = useSessionSends(sessionId, () => setOwnSendCount((previous) => previous + 1));
  const sendingAgain = useMemo(() => {
    const turns = new Set<string>();
    for (const { mutationKey, status } of sends.pending) {
      const [scope, , action, turn] = mutationKey;
      if (
        scope === "agent-live" &&
        action === "send-again" &&
        turn !== undefined &&
        status !== "refused"
      ) {
        turns.add(turn);
      }
    }
    return turns;
  }, [sends.pending]);
  // Each press names its send beneath the live view's own name, not the Agents row's, so a message
  // out from here holds nothing of the row's - its issue picker, its Reply - which addresses its
  // own sends; both surfaces still show every message to the session (`useSessionSends`).
  // A Send again from the live view is a live-view send too, so both paths name the live view as
  // the message's source.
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
  // The switch's status follows the whole keyed write, from the press until Dispatch answers,
  // however many attempts that takes.
  const onPick = useCallback(
    (request: SwitchRequest) =>
      void sessionSwitch
        .run(request, () => switchWrite.mutateAsync({ request, session: sessionId }))
        .catch(() => {}),
    [sessionId, sessionSwitch, switchWrite]
  );
  const switchRefusal =
    switchWrite.isError && switchWrite.variables?.session === sessionId ? switchWrite.error : null;
  // A switch holds only the session it went to, from the press until the session answers.
  const switchPending =
    sessionSwitch.pending ||
    (switchWrite.isPending && switchWrite.variables?.session === sessionId);
  const presence = shown === undefined ? undefined : STATUS[shown];
  // The warning of a session whose capabilities hold no delivery mode; undefined for one that
  // takes a mode.
  const noDelivery = noDeliveryLine(agent?.capabilities ?? []);
  // The rows under the message box - the row of pickers and the switch lines - sit at the foot of
  // a page that fills the screen, so the one box that holds them is in the foot's page layer
  // (`hooks/useFootInset.ts` lists the foot's layers and the elements in each), and the floats
  // above that layer keep clear of the pickers, the ring and the lines. Only the view in front:
  // one the shell keeps behind it is laid over the page, invisible.
  const footerRef = useRef<HTMLDivElement>(null);
  useFootInset(footerRef, front, "page");
  // On a phone with the keyboard up, the view lies over the part of the page the person can see,
  // and the rows under the message box give the thread their height (`useKeyboardOverlay`). The
  // canvas is the shell's own, so in the page's flow it changes nothing; over the page it hides
  // the shell's header.
  const viewRef = useRef<HTMLDivElement>(null);
  useKeyboardOverlay(viewRef, front);
  // The activity pane stands at the right of the transcript while the person keeps it open and
  // the view is wide enough for it; else the same lists show as pills above the message box. The
  // choice is the person's, kept for every session they open.
  const [paneOpen, setPaneOpen] = useUserPreference(
    "agents.activity-pane",
    (stored) => stored !== "closed",
    (open) => (open ? "open" : "closed")
  );
  const wide = useDrawnAtLeast(viewRef, ACTIVITY_PANE_FITS_PX);
  const paneShown = wide && paneOpen;
  // A press of the pane's toggle takes that toggle away and draws the other one, in the pane's
  // header or the view's: the focus goes to it. Each toggle is its own place, which goes with it.
  const handOffToggle = useFocusPlace(
    (element) => element,
    () =>
      viewRef.current?.querySelector<HTMLElement>('[data-testid="agent-activity-toggle"]') ?? null
  );
  // The subagents whose own pages stand over the transcript, opened from a row in the transcript
  // or in the pins, each over the one whose page opened it.
  const [openedSubagents, setOpenedSubagents] = useState<readonly CallChild[]>([]);
  const openSubagent = useCallback((child: CallChild) => setOpenedSubagents([child]), []);

  // The shell hands this route the viewport below its header as a flex column; the page takes
  // all of it and the thread is its only scroller, so the header and composer never leave the
  // screen and the document never scrolls. The activity pane is the column beside it, and the view
  // is the container whose width shows it (`ActivityPane`).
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
        {/* This is that agent's own live conversation, so its name links nowhere: `AgentName`
            draws it, with its running state, without a link. */}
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
          {/* A line of the page, not of a send, so it stays after a send to the session fails. */}
          {current && agent !== undefined && noDelivery !== undefined ? (
            <p className={`mt-2 text-sm ${dangerText}`} data-testid="agent-takes-no-messages">
              {noDelivery}
            </p>
          ) : null}
          {switchRefusal === null ? null : (
            <p className={`mt-2 text-sm ${dangerText}`} data-testid="agent-send-error">
              {/* A switch the reader stopped, or whose key ran out, may have reached the session.
              The header offers no Retry of it: picking again is a switch of its own, under a
              key of its own, so the error's words - a composer's Retry - are not said here. */}
              {switchRefusal instanceof SendStoppedError
                ? stoppedWriteNote("the switch", "sent", {
                    anew: "Picking a model or thinking level again sends a new switch.",
                  })
                : `Could not send: ${apiErrorMessage(switchRefusal, "could not reach the session")}`}
            </p>
          )}
          {/* Everything that reads a frame lives inside this boundary, in `AgentRuntimeThread`:
          assistant-ui converts every message while the runtime is built, so a message it
          refuses throws in the render of whichever component calls `useExternalStoreRuntime`.
          While that was this page, this boundary sat above nothing and a bad frame took the
          header and the delivery controls with the thread. The transcript has a boundary of its
          own inside `AgentThread`, which keeps the composer when the thread's own rendering is
          what failed. */}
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
                  status === "live" && turn?.running === true && turn.stoppable
                    ? {
                        busy: stopPress !== null && stopPress.result === undefined,
                        press: () => void onStop(turn.turnId),
                      }
                    : undefined,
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
          {/* The rows under the message box set how this session takes a message and what it runs
            on: a subagent's own page, read-only, draws neither the box nor them. */}
          <div
            className={`shrink-0 ${HIDDEN_WITH_KEYBOARD}`}
            hidden={openedSubagents.length > 0}
            ref={footerRef}
          >
            {/* The place a dialog gives the focus back to when the ring it was opened from has gone:
            a ring with no reading is drawn only while its panel is open, and a dialog opening
            over that panel closes it (`closeUnderDialogs`). The row takes it, not the ring's own
            group, which holds nothing once the ring has gone: the row always draws the delivery
            picker, so the focus lands on a part of the page the reader can see. */}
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
                {/* A claim that the session is gone starts only from a current list. The header's
                presence and the transcript's line keep that fact through a failed read, from the
                kept rows of the last read that returned a list; this line waits for a current one,
                and while the list refills or is unreachable the header names why it has none. */}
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
                    {/* The flex item the ellipsis applies to is the span inside, not this one
                    (`packages/dispatch/AGENTS.md`): a flex container never draws one on its own
                    text. `min-w-[8em]` keeps a shortened directory readable: the machine gives way
                    before it does. */}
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
            {/* Under the row, not in it: the facts wrap as groups, and a status sentence among them
            would be one more flex item that shrinks to a sliver beside the pickers
            (`SessionSwitchLines`). */}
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
