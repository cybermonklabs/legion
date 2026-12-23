import {
  ComposerPrimitive,
  type ThreadComposerRuntime,
  ThreadPrimitive,
  type Unstable_DirectiveFormatter,
  type Unstable_TriggerItem,
  type Unstable_TriggerMatcher,
  unstable_useTriggerPopoverScopeContext,
  useAui,
  useAuiEvent,
  useAuiState,
} from "@assistant-ui/react";
import type {
  AgentStreamCommand,
  AgentStreamPlan,
  AgentStreamTurnFrame,
  MessageDeliveryMode,
} from "@legion/contracts";
import { Button, IconButton } from "@legion/design/ui";
import { armsListTabExit, cancelListTabExit } from "@legion/proof-editor/list-tab-exit";
import type { TextRange } from "@legion/proof-editor/textarea-history";
import {
  type ChangeEvent,
  type ComponentPropsWithoutRef,
  type CompositionEvent,
  createContext,
  type ReactNode,
  type RefObject,
  useContext,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { RefusableButton } from "../../components/RefusableButton";
import { useFootInset } from "../../hooks/useFootInset";
import { FIRST_CARDS, useNearCards } from "../../lib/near-cards";
import { rumTracking } from "../../lib/rum";
import { TIMING_ACTION } from "../../lib/timing-contract";
import { usePressCapture } from "../../lib/usePressCapture";
import {
  cardHoverBorder,
  selectedCardBg,
  selectedCardBorder,
  textMutedOnCanvas,
  textOptionDescription,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  inputClasses,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
} from "../../theme/shell-classes";
import { DraftUploadStatus, useDraftUploadWithCounter } from "../artifacts/ArtifactUpload";
import { deliveryMode, MODE_LABELS } from "../conversation/delivery";
import { PendingSendStatus } from "../conversation/PendingSendTurn";
import {
  refusesTyping,
  replaceInTextarea,
  replaceInTextareaOrNote,
  spliceText,
  type TextareaEdit,
} from "../conversation/textarea-edit";
import { resetTextareaHistory, useTextareaHistory } from "../conversation/textarea-history";
import { textareaListNewline } from "../conversation/textarea-list-keys";
import { textareaListKey } from "../conversation/textarea-list-tab";
import type { SessionSends } from "../conversation/useSessionSends";
import { placeInView } from "../doc/readers-place";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { ActivityPills } from "./ActivityPills";
import type { AgentStreamSubagentsFrame, AgentToolArtifact, CallChild } from "./conversation";
import { type KeyedMessage, readDispatchMarks, turnKey } from "./dispatch-marks";
import { FittedTextarea } from "./FittedTextarea";
import { FullTurn, TurnsDrawnFull, turnsDrawn, useTurnDrawnFull } from "./full-turns";
import { heldLayouts, LaidOutAhead } from "./held-layout";
import { HeldTurn } from "./held-turn";
import { useLiveAnnouncement } from "./live-announcements";
import { type AttachmentTarget, type LivePlace, useLiveViews } from "./live-views";
import { type AgentReads, AgentReadsContext } from "./parts/agent-reads";
import { EventMessage } from "./parts/event-rows";
import { CorrectedParts } from "./parts/stored-message";
import { SubagentPage, SubagentReadOnlyBar } from "./parts/task-transcript";
import { RunsProvider, useContinuedTurn, useRunsStore } from "./parts/tool-group";
import { SessionTurnParts } from "./parts/turn-parts";
import { type ReferenceKeys, ReferenceTriggers, writeTriggerPick } from "./ReferenceTriggers";
import { ReasoningThread, ReasoningTurn, useColumnWidth } from "./reasoning-body";
import { settleDraftAttachment } from "./settle-draft-attachment";
import {
  AssistantFrame,
  NOT_RUN,
  PersonBubble,
  PersonRoot,
  ReplyFrame,
  type TurnKind,
  turnKindOf,
  usePersonMarks,
  WITHDRAWN_LINE,
} from "./turn-frames";
import { BOX_WITH_KEYBOARD } from "./use-keyboard-overlay";
import { useLiveFollow } from "./use-live-follow";
import type { EarlierTurns, GapControl } from "./useAgentStream";

const composerIconButton = `flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg border ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`;

const SendControls = createContext<SessionSends | null>(null);

function LiveSendStatus({ rowKey }: { rowKey: string }): ReactNode {
  const sends = useContext(SendControls);
  if (sends === null) throw new Error("A held Send row needs SendControls");
  const held = sends.pending.find((send) => send.rowKey === rowKey);
  return held === undefined ? null : <PendingSendStatus held={held} sends={sends} />;
}

export interface SendAgainControl {
  readonly pending: ReadonlySet<string>;
  readonly press: (body: string, turn: string, press?: Event) => void;
}

const SendAgainContext = createContext<(SendAgainControl & { held: boolean }) | null>(null);

function WithdrawnMark({ body, turn }: { body: string; turn: string }): ReactNode {
  const sendAgain = useContext(SendAgainContext);
  return (
    <div className={WITHDRAWN_LINE}>
      <span>{NOT_RUN}</span>
      {sendAgain === null || body === "" ? null : (
        <RefusableButton
          busy={sendAgain.pending.has(turn) ? "Send again" : undefined}
          held={sendAgain.held}
          look="secondary-compact"
          onPress={(event) => sendAgain.press(body, turn, event.nativeEvent)}
          refusal={null}
        >
          Send again
        </RefusableButton>
      )}
    </div>
  );
}

function PersonMessage({ turn }: { turn: string }): ReactNode {
  const marks = usePersonMarks();
  const { heldSendRowKey, withdrawnBody } = marks;
  return (
    <PersonRoot marks={marks} turn={turn}>
      <PersonBubble marks={marks}>
        <CorrectedParts />
        {withdrawnBody === undefined ? null : <WithdrawnMark body={withdrawnBody} turn={turn} />}
      </PersonBubble>
      {heldSendRowKey === undefined ? null : <LiveSendStatus rowKey={heldSendRowKey} />}
    </PersonRoot>
  );
}

function AssistantMessage({ turn }: { turn: string }): ReactNode {
  const model = useAuiState((state) => readDispatchMarks(state.message.metadata.custom).model);
  const running = useAuiState((state) => state.message.status?.type === "running");
  const continued = useContinuedTurn(turn);
  const newest = useAuiState(
    (state) => state.thread.messages.length - state.message.index <= FIRST_CARDS
  );
  const reasoningTurn = useMemo(() => ({ newest, running, turn }), [newest, running, turn]);
  return (
    <AssistantFrame continued={continued} model={model} turn={turn}>
      {running && !continued ? (
        <p className={`mb-1 text-xs ${textMutedOnCanvas}`} data-testid="agent-message-running">
          writing…
        </p>
      ) : null}
      <ReasoningTurn.Provider value={reasoningTurn}>
        <SessionTurnParts />
      </ReasoningTurn.Provider>
    </AssistantFrame>
  );
}

function FullForm({ kind, turn }: { kind: TurnKind; turn: string }): ReactNode {
  switch (kind) {
    case "person":
      return <PersonMessage turn={turn} />;
    case "reply":
      return (
        <ReplyFrame turn={turn}>
          <CorrectedParts />
        </ReplyFrame>
      );
    case "assistant":
      return <AssistantMessage turn={turn} />;
    default:
      return <EventMessage kind={kind} turn={turn} />;
  }
}

const TURNS_RELEASE = "400% 0px";

const SHOWN_COMMANDS = 50;

const NO_COMMANDS: readonly AgentStreamCommand[] = [];

const SLASH = "/";

function commandNameEnd(text: string, offset: number, trigger: string): number {
  const nameEnd = text.slice(offset + trigger.length).search(/\s/u);
  return nameEnd === -1 ? text.length : offset + trigger.length + nameEnd;
}

const SKILL_PREFIX = /^skill:/u;

function slashListRows(
  commands: readonly AgentStreamCommand[],
  modes: readonly MessageDeliveryMode[],
  query: string
): Unstable_TriggerItem[] {
  return [...matchingModes(modes, query), ...matchingCommands(commands, query)];
}

function slashAtCaret(
  commands: readonly AgentStreamCommand[],
  modes: readonly MessageDeliveryMode[],
  triggerOffset: RefObject<number>
): Unstable_TriggerMatcher {
  return (text, trigger, cursor) => {
    const offset = text.slice(0, cursor).search(/\S*$/u);
    if (!text.startsWith(trigger, offset)) return null;
    const query = text.slice(offset + trigger.length, cursor);
    if (slashListRows(commands, modes, query).length === 0) return null;
    triggerOffset.current = offset;
    return { endOffset: commandNameEnd(text, offset, trigger), offset, query };
  };
}

function slashFormatter(triggerOffset: RefObject<number>): Unstable_DirectiveFormatter {
  return {
    parse: (text) => [{ kind: "text", text }],
    serialize: (item) =>
      triggerOffset.current === 0 ? `/${item.id}` : item.id.replace(SKILL_PREFIX, ""),
  };
}

const MODE_ITEM = "mode:";

function itemMode(item: Unstable_TriggerItem): MessageDeliveryMode | undefined {
  const mode = item.metadata?.mode;
  return typeof mode === "string" ? deliveryMode(mode) : undefined;
}

function matchingModes(
  modes: readonly MessageDeliveryMode[],
  query: string
): Unstable_TriggerItem[] {
  const typed = query.toLowerCase();
  return modes
    .filter((mode) => MODE_LABELS[mode].toLowerCase().startsWith(typed))
    .map((mode) => ({
      id: `${MODE_ITEM}${mode}`,
      label: MODE_LABELS[mode],
      metadata: { mode },
      type: "delivery",
    }));
}

function matchingCommands(
  commands: readonly AgentStreamCommand[],
  query: string
): Unstable_TriggerItem[] {
  const typed = query.toLowerCase();
  const seen = new Set<string>();
  const ranked: { command: AgentStreamCommand; rank: number }[] = [];
  for (const command of commands) {
    if (seen.has(command.name)) continue;
    seen.add(command.name);
    const name = command.name.toLowerCase();
    if (!name.includes(typed)) continue;
    const rank = (command.terminalOnly === true ? 2 : 0) + (name.startsWith(typed) ? 0 : 1);
    ranked.push({ command, rank });
  }
  return ranked
    .sort((left, right) => left.rank - right.rank)
    .slice(0, SHOWN_COMMANDS)
    .map(({ command }) => ({
      description: command.description,
      id: command.name,
      label: `/${command.name}`,
      metadata: { terminalOnly: command.terminalOnly === true },
      type: command.source,
    }));
}

function CommandItem({ index, item }: { index: number; item: Unstable_TriggerItem }): ReactNode {
  const highlighted = unstable_useTriggerPopoverScopeContext().highlightedIndex === index;
  const row = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    const highlightedRow = row.current;
    if (highlighted && highlightedRow !== null) placeInView(highlightedRow, { block: "nearest" });
  }, [highlighted]);
  const note =
    itemMode(item) !== undefined
      ? "delivery mode"
      : item.metadata?.terminalOnly === true
        ? "terminal only"
        : undefined;
  return (
    <ComposerPrimitive.Unstable_TriggerPopoverItem
      className={`flex min-h-11 w-full flex-col rounded-lg border px-3 py-2 text-left text-sm ${cardHoverBorder} ${
        highlighted ? `${selectedCardBg} ${selectedCardBorder}` : card
      }`}
      index={index}
      item={item}
      onMouseDown={(event) => event.preventDefault()}
      ref={row}
    >
      <span className="flex items-baseline gap-2 self-stretch">
        <span className={`font-medium ${textPrimaryOnSurface}`}>{item.label}</span>
        {note === undefined ? null : (
          <span className={`text-xs ${textOptionDescription}`}>{note}</span>
        )}
      </span>
      {item.description === undefined ? null : (
        <span className={`self-stretch text-xs ${textOptionDescription}`}>{item.description}</span>
      )}
    </ComposerPrimitive.Unstable_TriggerPopoverItem>
  );
}

function slashEdit(
  box: HTMLTextAreaElement,
  start: number,
  end: number,
  text: string,
  settled?: TextRange
): TextareaEdit {
  if (box.ownerDocument.activeElement !== box && !refusesTyping(box)) return "unavailable";
  return replaceInTextarea(box, start, end, text, settled);
}

function SlashPicks({
  formatter,
  input,
  onPickMode,
  triggerOffset,
}: {
  formatter: Unstable_DirectiveFormatter;
  input: RefObject<HTMLTextAreaElement | null>;
  onPickMode: (mode: MessageDeliveryMode) => void;
  triggerOffset: RefObject<number>;
}): ReactNode {
  const { registerSelectItemOverride, setCursorPosition } =
    unstable_useTriggerPopoverScopeContext();
  const aui = useAui();
  useEffect(
    () =>
      registerSelectItemOverride((item) => {
        const box = input.current;
        const text = aui.composer.getState().text;
        const offset = triggerOffset.current;
        const end = commandNameEnd(text, offset, SLASH);
        const mode = itemMode(item);
        if (mode === undefined) {
          if (box === null) return false;
          return writeTriggerPick(
            box,
            offset,
            end,
            formatter.serialize(item),
            text.startsWith(" ", end),
            slashEdit
          );
        }
        const resume = text[end] === " " ? end + 1 : end;
        const last = text.length - (resume - offset);
        const settled = { end: last, start: last };
        const edit = replaceInTextareaOrNote(box, offset, resume, "", settled, slashEdit);
        if (edit === "refused") return true;
        if (edit === "unavailable") {
          aui.composer.setText(spliceText(text, offset, resume, ""));
          setCursorPosition(offset);
        }
        onPickMode(mode);
        return true;
      }),
    [
      aui,
      formatter,
      input,
      onPickMode,
      registerSelectItemOverride,
      setCursorPosition,
      triggerOffset,
    ]
  );
  return null;
}

function SlashCommands({
  commands,
  input,
  modes,
  onPickMode,
}: {
  commands: readonly AgentStreamCommand[];
  input: RefObject<HTMLTextAreaElement | null>;
  modes: readonly MessageDeliveryMode[];
  onPickMode: (mode: MessageDeliveryMode) => void;
}): ReactNode {
  const triggerOffset = useRef(0);
  const formatter = useMemo(() => slashFormatter(triggerOffset), []);
  const adapter = useMemo(
    () => ({
      categories: () => [],
      categoryItems: () => [],
      search: (query: string) => slashListRows(commands, modes, query),
    }),
    [commands, modes]
  );
  const matcher = useMemo(() => slashAtCaret(commands, modes, triggerOffset), [commands, modes]);
  return (
    <ComposerPrimitive.Unstable_TriggerPopover
      adapter={adapter}
      aria-label="Slash commands"
      char={SLASH}
      className={`absolute right-0 bottom-full left-0 z-10 mb-2 flex max-h-72 flex-col gap-1 overflow-y-auto rounded-lg border p-1 shadow-lg ${card}`}
      matcher={matcher}
    >
      <ComposerPrimitive.Unstable_TriggerPopover.Directive formatter={formatter} />
      <SlashPicks
        formatter={formatter}
        input={input}
        onPickMode={onPickMode}
        triggerOffset={triggerOffset}
      />
      <ComposerPrimitive.Unstable_TriggerPopoverItems className="contents">
        {(items) =>
          items.map((item, index) => <CommandItem index={index} item={item} key={item.id} />)
        }
      </ComposerPrimitive.Unstable_TriggerPopoverItems>
    </ComposerPrimitive.Unstable_TriggerPopover>
  );
}

function HistoryPageButton({
  disabled,
  label,
  load,
}: {
  disabled: boolean;
  label: string;
  load?: (() => Promise<void>) | undefined;
}): ReactNode {
  return (
    <button
      className={`mt-1 min-h-11 rounded-md border px-3 text-sm ${secondaryButtonBorder} ${secondaryButtonHoverBorder} ${secondaryButtonText} disabled:opacity-50`}
      disabled={disabled}
      onClick={load === undefined ? undefined : () => void load()}
      type="button"
    >
      {label}
    </button>
  );
}

function EarlierTurnsControl({
  control,
  keepPlace,
}: {
  control: Extract<EarlierTurns, { kind: "page" | "waiting" }>;
  keepPlace: () => void;
}): ReactNode {
  return (
    <div className="pb-2">
      <p className={`text-sm ${textMutedOnCanvas}`}>
        {control.kind === "waiting"
          ? "Waiting to check for earlier turns."
          : "Earlier turns are available."}
      </p>
      <HistoryPageButton
        disabled={control.disabled}
        label="Load earlier turns"
        load={control.kind === "page" ? () => control.load(keepPlace) : undefined}
      />
      {control.kind === "page" && control.error ? (
        <p className={`mt-1 text-sm ${dangerText}`} role="status">
          Could not load earlier turns. Try again.
        </p>
      ) : null}
    </div>
  );
}

function MissingTurnsControl({ control }: { control: GapControl }): ReactNode {
  const error = control.kind === "gap" && control.error;
  return (
    <div className="pb-2" data-testid="agent-history-gap">
      <div className={`text-sm ${error ? dangerText : textMutedOnCanvas}`} role="status">
        <p>{error ? "Could not load missing turns." : "Some turns may be missing."}</p>
        {control.kind === "unavailable" ? <p>This session cannot send earlier turns.</p> : null}
      </div>
      {control.kind !== "unavailable" ? (
        <HistoryPageButton
          disabled={control.kind !== "gap" || control.disabled}
          label={error ? "Retry missing turns" : "Load missing turns"}
          load={control.kind === "gap" ? control.load : undefined}
        />
      ) : null}
    </div>
  );
}

function useTurnKey(): string {
  return useAuiState((state) => turnKey(state.message.metadata.custom, state.message.id));
}

const GapLines = createContext<ReadonlyMap<string, GapControl> | undefined>(undefined);

function ThreadTurn(): ReactNode {
  const kind = useAuiState((state) => turnKindOf(state.message));
  const turn = useTurnKey();
  const gap = useContext(GapLines)?.get(turn);
  const full = useTurnDrawnFull(turn);
  if (kind === undefined) return null;
  return (
    <>
      {gap === undefined ? null : <MissingTurnsControl control={gap} />}
      {full ? (
        <FullTurn turn={turn}>
          <FullForm kind={kind} turn={turn} />
        </FullTurn>
      ) : (
        <HeldTurn kind={kind} turn={turn} />
      )}
    </>
  );
}

const renderTurn = () => <ThreadTurn />;

function historyRowsKey(
  top: EarlierTurns | undefined,
  gaps: ReadonlyMap<string, GapControl> | undefined
): string {
  const rows = [top === undefined ? "" : `${top.kind} ${top.kind === "page" && top.error}`];
  for (const [id, gap] of gaps ?? []) {
    rows.push(`${id} ${gap.kind} ${gap.kind === "gap" && gap.error}`);
  }
  return rows.join("\n");
}

type LiveMessageBoxProps = ComponentPropsWithoutRef<typeof ComposerPrimitive.Input> & {
  box: RefObject<HTMLTextAreaElement | null>;
  composer: ThreadComposerRuntime;
};

function LiveMessageBox({
  box,
  composer,
  onChange,
  onCompositionEnd,
  ...input
}: LiveMessageBoxProps): ReactNode {
  const aui = useAui();
  const live = useSyncExternalStore(composer.subscribe, () => composer.getState().text);
  const published = useAuiState((state) => state.composer.text);
  const editing = useAuiState((state) => state.composer.isEditing);
  const [edit, setEdit] = useState<{ text: string; replaced: string } | null>(null);
  const pending = edit !== null && editing && published === edit.replaced && live === edit.text;
  if (edit !== null && !pending) setEdit(null);
  const hold = (text: string) => {
    if (aui.composer.getState().isEditing) setEdit({ text, replaced: published });
  };
  const remember = (
    event: ChangeEvent<HTMLTextAreaElement> | CompositionEvent<HTMLTextAreaElement>
  ) => {
    if (!event.defaultPrevented) hold(event.currentTarget.value);
  };
  const attachHistory = useTextareaHistory({
    hostRef: box,
    value: pending ? edit.text : published,
    write: (next) => {
      hold(next);
      aui.composer.setText(next);
    },
  });
  useAuiEvent("composer.send", () => resetTextareaHistory(box.current, ""));
  const [, setWidth] = useState(0);
  useEffect(() => {
    const node = box.current;
    if (node === null) return;
    const observer = new ResizeObserver(([entry]) => {
      if (entry !== undefined) setWidth(Math.round(entry.contentRect.width));
    });
    observer.observe(node);
    return () => observer.disconnect();
  }, [box]);
  return (
    <ComposerPrimitive.Input
      {...input}
      {...(pending ? { value: edit.text } : {})}
      onChange={(event) => {
        onChange?.(event);
        remember(event);
      }}
      onCompositionEnd={(event) => {
        onCompositionEnd?.(event);
        remember(event);
      }}
      ref={attachHistory}
      render={<FittedTextarea />}
    />
  );
}

export interface StopPresentation {
  readonly control: { readonly busy: boolean; readonly press: () => void } | undefined;
  readonly outcome: string | undefined;
  readonly unavailable: string | undefined;
}

export function AgentThread({
  announceAs,
  commands,
  composer,
  contentIds,
  earlierIds,
  earlierTurns,
  empty,
  firstScreenReady,
  front,
  gapControls,
  held,
  historyPages,
  initialPlace,
  messages,
  modes,
  notice,
  onOpenSubagents,
  onPickMode,
  onPlace,
  openedSubagents,
  ownSendCount,
  pills,
  placeholder,
  plan,
  replayCount,
  resetKey,
  sendAgain,
  sends,
  sessionId,
  stop,
  storedPending,
  subagents,
  submittedAt,
  turn,
  sessionName,
  wide,
}: {
  announceAs?: string | undefined;
  commands: readonly AgentStreamCommand[] | undefined;
  composer: ThreadComposerRuntime;
  contentIds: readonly string[];
  earlierIds?: ReadonlySet<string> | undefined;
  earlierTurns?: EarlierTurns | undefined;
  empty: string;
  firstScreenReady?: boolean;
  front: boolean;
  gapControls?: ReadonlyMap<string, GapControl> | undefined;
  held: boolean;
  historyPages?: number | undefined;
  initialPlace: LivePlace | null;
  modes: readonly MessageDeliveryMode[];
  notice: string | undefined;
  onPickMode: (mode: MessageDeliveryMode) => void;
  onPlace: (place: LivePlace | null) => void;
  ownSendCount: number;
  placeholder: string;
  plan?: AgentStreamPlan | undefined;
  replayCount: number;
  resetKey: string;
  sendAgain?: SendAgainControl;
  sends: SessionSends;
  sessionId: string;
  stop?: StopPresentation;
  storedPending?: boolean;
  subagents?: AgentStreamSubagentsFrame | undefined;
  submittedAt?: RefObject<Event | undefined>;
  turn?: AgentStreamTurnFrame | undefined;
  messages: readonly KeyedMessage[];
  openedSubagents: readonly CallChild[];
  onOpenSubagents: (pages: readonly CallChild[]) => void;
  pills: boolean;
  wide: boolean;
  sessionName: string;
}): ReactNode {
  const [viewport, setViewport] = useState<HTMLDivElement | null>(null);
  const floorSpacer = useRef<HTMLDivElement>(null);
  const follow = useLiveFollow({
    contentIds,
    earlierIds,
    front,
    historyPages,
    historyRows: historyRowsKey(earlierTurns, gapControls),
    initialPlace,
    onPlace,
    ownSendCount,
    replayCount,
    spacer: floorSpacer,
    storedPending,
    viewport,
  });
  const asking = useAuiState((state) => {
    const ids: string[] = [];
    for (const message of state.thread.messages) {
      if (message.role !== "assistant") continue;
      for (const part of message.content) {
        if (part.type !== "tool-call") continue;
        const artifact = part.artifact as AgentToolArtifact | undefined;
        if (artifact?.question?.waiting === true) ids.push(part.toolCallId);
      }
    }
    return ids.join("\n");
  });
  const questions = useMemo(() => (asking === "" ? [] : asking.split("\n")), [asking]);
  const announcement = useLiveAnnouncement(
    { plan, questions, subagents: subagents?.subagents, turn },
    announceAs
  );
  const reads = useMemo<AgentReads>(
    () => ({ openSubagent: (child) => onOpenSubagents([child]), sessionId }),
    [onOpenSubagents, sessionId]
  );
  const runs = useRunsStore(initialPlace?.id);
  const subagentsById = useMemo(
    () => new Map(subagents?.subagents.map((each) => [each.id, each])),
    [subagents]
  );
  const opened = openedSubagents[0]?.id;
  useEffect(() => {
    if (opened !== undefined) runs.openStarter(opened);
  }, [opened, runs]);
  const reading = openedSubagents.length > 0;
  const topPage = openedSubagents.at(-1);
  const runBreaks = useMemo(() => new Set(gapControls?.keys()), [gapControls]);
  const [turnList, setTurnList] = useState<HTMLDivElement | null>(null);
  const nearTurns = useNearCards(follow.placed && front ? turnList : null, {
    attribute: "data-message-id",
    release: TURNS_RELEASE,
    root: viewport,
  });
  const [drawnFull] = useState(turnsDrawn);
  const [layouts] = useState(heldLayouts);
  useEffect(() => {
    layouts.inFront(front);
    return () => layouts.inFront(false);
  }, [front, layouts]);
  const columnWidth = useColumnWidth(front ? turnList : null);
  const reasoningThread = useMemo(
    () => ({ holdLine: follow.holdLine, turns: nearTurns, width: columnWidth }),
    [columnWidth, follow.holdLine, nearTurns]
  );
  const threadEmpty = useAuiState((state) => state.thread.isEmpty);
  const boxEmpty = useAuiState((state) => state.composer.isEmpty);
  const boxTextEmpty = useAuiState((state) => state.composer.text === "");
  const refusal = boxEmpty && !held ? "Type a message first." : null;
  const [refusedPress, setRefusedPress] = useState(false);
  const shownRefusal = refusedPress ? refusal : null;
  if (refusal === null && refusedPress) setRefusedPress(false);
  const sendPress = usePressCapture(submittedAt !== undefined && front);
  const hintId = useId();
  const views = useLiveViews();
  const attachmentTarget = views.attachmentTarget(sessionId);
  const inputRef = useRef<HTMLTextAreaElement>(null);
  const attachmentsPending = useSyncExternalStore(views.subscribe, () =>
    views.pendingAttachments(sessionId)
  );
  const interrupted = useSyncExternalStore(views.subscribe, () =>
    views.hasInterruptedAttachment(sessionId)
  );
  const upload = useDraftUploadWithCounter<AttachmentTarget>({
    add: (count, target) => views.startAttachments(sessionId, count, target),
    pending: attachmentsPending,
    settle: (reference, target) =>
      settleDraftAttachment(views, sessionId, inputRef.current, front, reference, target),
  });
  const fileInputRef = useRef<HTMLInputElement>(null);
  const uploading = upload.pending > 0;
  const referenceKeys = useRef<ReferenceKeys | null>(null);
  const composerRef = useRef<HTMLFormElement>(null);
  useFootInset(composerRef, front, "page");
  const jumpRef = useRef<HTMLButtonElement>(null);
  useFootInset(jumpRef, front && !follow.atEnd, "page");
  const phone = useMediaQuery(PHONE_VIEWPORT_QUERY);
  useEffect(() => {
    const node = inputRef.current;
    return () => cancelListTabExit(node);
  }, []);
  const [typing, setTyping] = useState(false);
  const keyboardLabel = typing ? "Hide keyboard" : "Show keyboard";
  return (
    <ThreadPrimitive.Root className="flex min-h-0 flex-1 flex-col">
      <AgentReadsContext.Provider value={reads}>
        <ErrorBoundary region="this conversation" resetKey={resetKey}>
          <RunsProvider breaks={runBreaks} messages={messages} store={runs}>
            <div className="relative flex min-h-0 flex-1 flex-col">
              {}
              {notice === undefined || threadEmpty ? null : (
                <p className={`mt-3 text-sm ${textMutedOnCanvas}`} data-testid="agent-silence-line">
                  {notice}
                </p>
              )}
              {}
              <ThreadPrimitive.Viewport
                inert={reading ? true : undefined}
                aria-label="Transcript"
                autoScroll={false}
                className="relative mt-3 min-h-0 flex-1 overflow-y-auto pr-1 pl-1 [overflow-anchor:none]"
                data-live-thread=""
                data-testid="agent-thread"
                onClick={phone && typing ? () => inputRef.current?.blur() : undefined}
                ref={setViewport}
                role="region"
                scrollToBottomOnInitialize={false}
                scrollToBottomOnRunStart={false}
                scrollToBottomOnThreadSwitch={false}
              >
                {}
                <div className="flow-root" ref={setTurnList}>
                  {earlierTurns?.kind === "page" || earlierTurns?.kind === "waiting" ? (
                    <EarlierTurnsControl
                      control={earlierTurns}
                      keepPlace={follow.keepPlaceForPrepend}
                    />
                  ) : earlierTurns?.kind === "unavailable" ? (
                    <p className={`pb-2 text-sm ${textMutedOnCanvas}`} role="status">
                      This session cannot send earlier turns.
                    </p>
                  ) : null}
                  <ThreadPrimitive.Empty>
                    {}
                    <p
                      className={`mt-6 text-sm ${textMutedOnCanvas}`}
                      data-testid="agent-thread-empty"
                      {...{
                        elementtiming:
                          firstScreenReady && rumTracking() ? "agent-live-content" : undefined,
                      }}
                    >
                      {empty}
                    </p>
                  </ThreadPrimitive.Empty>
                  <SendControls.Provider value={sends}>
                    <SendAgainContext.Provider
                      value={sendAgain === undefined ? null : { ...sendAgain, held }}
                    >
                      <GapLines.Provider value={gapControls}>
                        <TurnsDrawnFull.Provider value={drawnFull}>
                          <ReasoningThread.Provider value={reasoningThread}>
                            <LaidOutAhead.Provider value={layouts}>
                              <ThreadPrimitive.Messages>{renderTurn}</ThreadPrimitive.Messages>
                            </LaidOutAhead.Provider>
                          </ReasoningThread.Provider>
                        </TurnsDrawnFull.Provider>
                      </GapLines.Provider>
                    </SendAgainContext.Provider>
                  </SendControls.Provider>
                </div>
                <div
                  aria-hidden="true"
                  className="pointer-events-none invisible absolute top-0 left-0 h-[calc(100%_+_var(--live-scroll-floor))] w-px"
                  ref={floorSpacer}
                />
              </ThreadPrimitive.Viewport>
              {follow.atEnd || reading ? null : (
                <div className="absolute bottom-3 left-1/2 -translate-x-1/2 rounded-md shadow-lg">
                  <Button
                    data-testid="jump-to-latest"
                    onClick={follow.jumpToEnd}
                    ref={jumpRef}
                    variant="primary"
                  >
                    {`Jump to latest${follow.newCount === 0 ? "" : ` · ${follow.newCount} new`}`}
                  </Button>
                </div>
              )}
              {openedSubagents.map((child, depth) => {
                const under = openedSubagents[depth - 1];
                const inFront = depth === openedSubagents.length - 1;
                return (
                  <SubagentPage
                    child={child}
                    front={front && inFront}
                    hidden={!inFront}
                    key={`${depth}:${child.id}`}
                    live={subagentsById.get(child.id)}
                    onBack={() => onOpenSubagents(openedSubagents.slice(0, depth))}
                    onOpen={(next) =>
                      onOpenSubagents([...openedSubagents.slice(0, depth + 1), next])
                    }
                    parentName={
                      under === undefined
                        ? sessionName
                        : (subagentsById.get(under.id)?.title ?? under.title)
                    }
                    sessionId={sessionId}
                    subagents={subagents?.subagents}
                  />
                );
              })}
            </div>
          </RunsProvider>
        </ErrorBoundary>
        {pills ? (
          <ErrorBoundary region="the to-do list and subagents" resetKey={resetKey}>
            <ActivityPills
              onOpenSubagent={(child) => onOpenSubagents([child])}
              plan={plan}
              subagents={subagents}
              wide={wide}
            />
          </ErrorBoundary>
        ) : null}
        <p aria-live="polite" className="sr-only" data-testid="agent-live-announcer" role="status">
          {announcement}
        </p>
        {topPage === undefined ? null : (
          <SubagentReadOnlyBar title={subagentsById.get(topPage.id)?.title ?? topPage.title} />
        )}
        <ComposerPrimitive.Unstable_TriggerPopoverRoot>
          <ComposerPrimitive.Root
            className={`relative mt-3 flex flex-col gap-1 border-t pt-3 ${borderDefault}`}
            hidden={reading}
            data-testid="agent-composer"
            onClickCapture={sendPress.onClickCapture}
            onDragOver={(event) => event.preventDefault()}
            onDrop={(event) => upload.drop(event, { session: sessionId }, attachmentTarget)}
            onKeyDownCapture={sendPress.onKeyDownCapture}
            onPaste={(event) => upload.paste(event, { session: sessionId }, attachmentTarget)}
            onSubmit={(event) => {
              const press = sendPress.take(event);
              if (views.pendingAttachments(sessionId) > 0) {
                event.preventDefault();
              } else if (submittedAt !== undefined) {
                submittedAt.current = press;
              }
            }}
            ref={composerRef}
          >
            <SlashCommands
              commands={commands ?? NO_COMMANDS}
              input={inputRef}
              modes={modes}
              onPickMode={onPickMode}
            />
            {}
            <ReferenceTriggers input={inputRef} keys={referenceKeys} />
            <input
              hidden
              multiple
              onChange={(event) =>
                upload.selectFiles(event, { session: sessionId }, attachmentTarget)
              }
              ref={fileInputRef}
              type="file"
            />
            <div className="flex items-end gap-2 group-data-[keyboard=up]/live:flex-wrap">
              {}
              <div className="relative min-w-0 flex-1 group-data-[keyboard=up]/live:basis-full">
                <LiveMessageBox
                  aria-label={placeholder}
                  box={inputRef}
                  className={`block max-h-[40dvh] min-h-11 w-full overflow-y-auto rounded-lg px-3 py-2 text-sm ${BOX_WITH_KEYBOARD} ${inputClasses(false)}`}
                  composer={composer}
                  data-agent-message=""
                  onBlur={() => setTyping(false)}
                  onFocus={() => setTyping(true)}
                  onKeyDownCapture={(event) => {
                    referenceKeys.current?.(event);
                    if (textareaListNewline(event, event.currentTarget, "Shift+Enter")) return;
                    if (event.key !== "Tab" && !armsListTabExit(event)) return;
                    if (!event.currentTarget.closest("form")?.querySelector('[role="listbox"]')) {
                      textareaListKey(event, event.currentTarget);
                    }
                  }}
                  placeholder=""
                  rows={1}
                  submitMode="enter"
                  title={boxTextEmpty ? placeholder : undefined}
                />
                {boxTextEmpty ? (
                  <span
                    aria-hidden="true"
                    className={`pointer-events-none absolute inset-0 m-px truncate px-3 py-2 text-sm ${textMutedOnCanvas}`}
                  >
                    {placeholder}
                  </span>
                ) : null}
              </div>
              <button
                aria-label="Attach file"
                className={composerIconButton}
                onClick={() => fileInputRef.current?.click()}
                onMouseDown={phone ? (event) => event.preventDefault() : undefined}
                title="Attach file"
                type="button"
              >
                <svg aria-hidden="true" className="size-4" fill="none" viewBox="0 0 24 24">
                  <path
                    d="M21.4 11.6 12.2 20.8a6 6 0 0 1-8.5-8.5l9.2-9.2a4 4 0 0 1 5.7 5.7l-9.2 9.2a2 2 0 0 1-2.9-2.9l8.5-8.5"
                    stroke="currentColor"
                    strokeLinecap="round"
                    strokeWidth="2"
                  />
                </svg>
              </button>
              {}
              {phone && (typing || !boxEmpty) ? (
                <span
                  className={`inline-flex shrink-0 transition-transform ${typing ? "" : "rotate-180"}`}
                >
                  <IconButton
                    icon="chevron-down"
                    label={keyboardLabel}
                    onClick={() => (typing ? inputRef.current?.blur() : inputRef.current?.focus())}
                    onMouseDown={(event) => event.preventDefault()}
                    title={keyboardLabel}
                    variant="secondary"
                  />
                </span>
              ) : null}
              {}
              <RefusableButton
                busy={held ? "Send" : uploading ? "Uploading file…" : undefined}
                className="min-h-11"
                describedBy={held ? hintId : undefined}
                onMouseDown={phone ? (event) => event.preventDefault() : undefined}
                onRefusedPress={() => setRefusedPress(true)}
                refusal={refusal}
                refusalShownBy={shownRefusal === null ? undefined : hintId}
                type="submit"
                wordsMark={{
                  "data-dd-action-name": TIMING_ACTION.liveSend,
                  "data-timing-submit": "",
                }}
              >
                Send
              </RefusableButton>
              {stop?.control === undefined ? null : (
                <RefusableButton
                  busy={stop.control.busy ? "Stopping…" : undefined}
                  className="min-h-11 shrink-0"
                  look="secondary"
                  onMouseDown={phone ? (event) => event.preventDefault() : undefined}
                  onPress={stop.control.press}
                  refusal={null}
                >
                  Stop
                </RefusableButton>
              )}
            </div>
            {}
            <DraftUploadStatus upload={upload} />
            {interrupted ? (
              <div className="flex flex-wrap items-center gap-x-3">
                <p className={`text-sm ${textMutedOnCanvas}`} role="status">
                  The page reloaded before it could add every file reference. Attach any missing
                  files again.
                </p>
                <Button
                  aria-label="Dismiss attachment notice"
                  onClick={() => views.dismissInterruptedAttachment(sessionId)}
                  variant="ghost"
                >
                  Dismiss
                </Button>
              </div>
            ) : null}
            {}
            <p
              className={`text-xs ${textMutedOnCanvas}`}
              data-testid="agent-composer-hint"
              id={hintId}
            >
              {held ? placeholder : shownRefusal}
            </p>
            {stop?.outcome === undefined ? null : (
              <p
                className={`text-xs ${textMutedOnCanvas}`}
                data-testid="agent-stop-outcome"
                role="status"
              >
                {stop.outcome}
              </p>
            )}
            {stop?.unavailable === undefined ? null : (
              <p className={`text-xs ${textMutedOnCanvas}`} data-testid="agent-stop-unavailable">
                {stop.unavailable}
              </p>
            )}
          </ComposerPrimitive.Root>
        </ComposerPrimitive.Unstable_TriggerPopoverRoot>
      </AgentReadsContext.Provider>
    </ThreadPrimitive.Root>
  );
}
