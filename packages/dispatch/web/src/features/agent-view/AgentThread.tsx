import {
  ComposerPrimitive,
  type DataMessagePartComponent,
  MessagePrimitive,
  type MessageState,
  type ReasoningMessagePartComponent,
  type TextMessagePartComponent,
  type ThreadComposerRuntime,
  ThreadPrimitive,
  type ToolCallMessagePartProps,
  type Unstable_DirectiveFormatter,
  type Unstable_TriggerItem,
  type Unstable_TriggerMatcher,
  unstable_useTriggerPopoverScopeContext,
  useAui,
  useAuiEvent,
  useAuiState,
} from "@assistant-ui/react";
import type { AgentStreamCommand, MessageDeliveryMode } from "@legion/contracts";
import { GrowingTextarea } from "@legion/design/ui";
import { armsListTabExit, cancelListTabExit } from "@legion/proof-editor/list-tab-exit";
import type { TextRange } from "@legion/proof-editor/textarea-history";
import {
  type ChangeEvent,
  type ComponentPropsWithoutRef,
  type CompositionEvent,
  createContext,
  type ReactNode,
  type Ref,
  type RefObject,
  startTransition,
  useCallback,
  useContext,
  useEffect,
  useId,
  useImperativeHandle,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { ChevronIcon, DisclosureToggle } from "../../components/DisclosureToggle";
import { causedByReader, ownStopOf } from "../../components/focus-place";
import { RefusableButton } from "../../components/RefusableButton";
import { ownRead, useReadButton } from "../../components/read-button";
import { ROW_MARKER } from "../../components/row-marker";
import { ScrollingText } from "../../components/ScrollingText";
import { TruncatedText } from "../../components/TruncatedText";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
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
  calloutDangerBorder,
  card,
  dangerText,
  disclosureButtonText,
  linkHoverText,
  linkText,
  primaryButtonBg,
  primaryButtonHoverBg,
  secondaryButtonBorder,
  secondaryButtonHoverBorder,
  secondaryButtonText,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { DraftUploadStatus, useDraftUploadWithCounter } from "../artifacts/ArtifactUpload";
import { deliveryMode, MODE_LABELS } from "../conversation/delivery";
import { PendingSendLabel, PendingSendStatus } from "../conversation/PendingSendTurn";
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
import { AgentName } from "../refs/AgentName";
import { MarkdownBody } from "../refs/MarkdownBody";
import { DeletedBody, EditedMark } from "../refs/PostMarks";
import type { PostDeletion } from "../refs/post-marks";
import { ReferenceHostIs } from "../refs/reference-host";
import { EMPTY_CUT, WHOLE_TEXT } from "../refs/task-comments";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { ActivityPills } from "./ActivityPills";
import type { Activity } from "./activity";
import {
  AgentImagesBlock,
  AgentImagesPart,
  AgentImagesSession,
  type PictureReadReports,
  type PictureSession,
} from "./agent-images-part";
import { BackgroundResult } from "./BackgroundResult";
import {
  AGENT_EVENT_PART,
  AGENT_IMAGES_PART,
  type AgentEventData,
  type ToolThreadPart,
} from "./conversation";
import { readDispatchMarks, turnKey } from "./dispatch-marks";
import { type AttachmentTarget, type LivePlace, useLiveViews } from "./live-views";
import { readNativeQuestion } from "./native-question";
import { type ReferenceKeys, ReferenceTriggers, writeTriggerPick } from "./ReferenceTriggers";
import { ReasoningBody, ReasoningThread, ReasoningTurn, useColumnWidth } from "./reasoning-body";
import { settleDraftAttachment } from "./settle-draft-attachment";
import { BOX_LIMIT_WITH_KEYBOARD } from "./use-keyboard-overlay";
import { type LineHold, useLiveFollow } from "./use-live-follow";
import type { EarlierTurns, GapControl } from "./useAgentStream";
import { useFrameCoalesced } from "./useFrameCoalesced";

const preClasses = `mt-2 max-h-64 overflow-auto rounded-md p-2 text-xs whitespace-pre-wrap ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`;
const composerIconButton = `flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg border ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder}`;

export const TOOL_TEXT_NAMES = {
  arguments: "Tool call arguments",
  result: "Tool call result",
} as const;

export const ThreadTakesReplies = createContext(true);

const ToolCall = ({
  toolName,
  argsText,
  result,
  isError,
  title,
  images,
}: ToolCallMessagePartProps & Pick<ToolThreadPart, "title" | "images">): ReactNode => {
  const [expanded, setExpanded] = useState(false);
  const replies = useContext(ThreadTakesReplies);
  const previewAsk = useAuiState(
    (state) =>
      toolName === "ask" && result === undefined && state.message.status?.type !== "running"
  );
  const question = useMemo(
    () => (previewAsk ? readNativeQuestion(argsText) : undefined),
    [previewAsk, argsText]
  );
  const failed = isError === true;
  const output = typeof result === "string" ? result : result === undefined ? "" : String(result);
  return (
    <div
      className={`my-1 rounded-lg border px-3 py-1 ${surfaceBg} ${failed ? calloutDangerBorder : borderDefault}`}
      data-testid="agent-tool-call"
    >
      {question === undefined ? null : (
        <div className="space-y-2 pt-2 pb-1" data-testid="agent-native-question">
          <p className="text-xs font-semibold">Question from the agent</p>
          <p className="whitespace-pre-wrap [overflow-wrap:anywhere]">{question}</p>
          <p className={`text-xs ${textSecondaryOnCanvas}`}>
            {replies ? (
              <>
                Reply in the message box with Delivery mode set to{" "}
                <strong>{MODE_LABELS.steer}</strong>. If this question stays here after your message
                is sent, the form is still open, and the agent reads your message only once the form
                is answered or closed where the session runs.
              </>
            ) : (
              "This question is answered only where the session runs."
            )}
          </p>
        </div>
      )}
      <button
        aria-expanded={expanded}
        className={`flex min-h-8 w-full items-center gap-2 text-left text-xs ${textSecondaryOnCanvas}`}
        onClick={() => setExpanded((open) => !open)}
        type="button"
      >
        <TruncatedText
          className={
            title === undefined ? "min-w-0 font-semibold" : "max-w-1/2 shrink-0 font-semibold"
          }
          title={toolName}
        >
          {toolName}
        </TruncatedText>
        {title === undefined ? null : (
          <TruncatedText className="min-w-0" title={title}>
            {title}
          </TruncatedText>
        )}
        {failed ? (
          <span className={`shrink-0 ${dangerText}`}>failed</span>
        ) : result === undefined ? (
          <span className={`shrink-0 ${textMutedOnCanvas}`}>running…</span>
        ) : (
          <span className={`shrink-0 ${textMutedOnCanvas}`}>done</span>
        )}
        <span className={`ml-auto shrink-0 ${disclosureButtonText}`}>
          <ChevronIcon expanded={expanded} />
        </span>
      </button>
      {expanded ? (
        <div className="pb-2">
          <ScrollingText className={preClasses} name={TOOL_TEXT_NAMES.arguments}>
            {argsText === "" ? "(no arguments)" : argsText}
          </ScrollingText>
          {output === "" ? null : (
            <ScrollingText
              className={preClasses}
              name={TOOL_TEXT_NAMES.result}
              testId="agent-tool-result"
            >
              {output}
            </ScrollingText>
          )}
          {images === undefined ? null : <AgentImagesBlock {...images} />}
        </div>
      ) : null}
    </div>
  );
};

const MarkdownText: TextMessagePartComponent = ({ text }) => {
  const running = useAuiState((state) => state.message.status?.type === "running");
  const draft = useFrameCoalesced(text);
  const markdown = running ? draft : text;
  return (
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      elementTiming={rumTracking() && markdown.trim() !== "" ? "agent-live-content" : undefined}
      markdown={markdown}
      preservePaintedNodes
      resolveReferences={!running}
      softBreaks="line"
      surface="agent-turn-text"
      wholeText
    />
  );
};

function useThoughtSeconds(thinking: boolean): number | undefined {
  const [since] = useState(() => (thinking ? Date.now() : undefined));
  const [seconds, setSeconds] = useState<number>();
  if (!thinking && since !== undefined && seconds === undefined) {
    setSeconds(Math.max(1, Math.round((Date.now() - since) / 1000)));
  }
  return seconds;
}

const Reasoning: ReasoningMessagePartComponent = ({ status, text }) => {
  const thinking = status.type === "running";
  const seconds = useThoughtSeconds(thinking);
  const [expanded, setExpanded] = useState(true);
  const wordsId = useId();
  return (
    <div className={`my-1 text-xs ${textMutedOnCanvas}`} data-testid="agent-reasoning">
      <DisclosureToggle
        controls={wordsId}
        expanded={expanded}
        label={
          thinking ? "Thinking…" : seconds === undefined ? "Reasoning" : `Thought for ${seconds} s`
        }
        onToggle={() => setExpanded((open) => !open)}
        testId="agent-reasoning-toggle"
      />
      {expanded ? <ReasoningBody id={wordsId} text={text} /> : <div id={wordsId} />}
    </div>
  );
};

function useTurnKey(): string {
  return useAuiState((state) => turnKey(state.message.metadata.custom, state.message.id));
}

function useCorrection(): { deleted: PostDeletion | null; edited: string | undefined } {
  const at = useAuiState((state) => readDispatchMarks(state.message.metadata.custom).deleted?.at);
  const by = useAuiState((state) => readDispatchMarks(state.message.metadata.custom).deleted?.by);
  const edited = useAuiState((state) => readDispatchMarks(state.message.metadata.custom).edited);
  return { deleted: at === undefined ? null : { at, by: by ?? null }, edited };
}

const PICTURE_PARTS = { by_name: { [AGENT_IMAGES_PART]: AgentImagesPart } };

function CorrectedParts({ deleted }: { deleted: PostDeletion | null }): ReactNode {
  return deleted === null ? (
    <MessagePrimitive.Parts components={{ data: PICTURE_PARTS, Text: MarkdownText }} />
  ) : (
    <DeletedBody deleted={deleted} />
  );
}

const EVENT_PREVIEW_CHARS = 480;
const EVENT_PREVIEW_LINES = 6;

function eventPreviewEnd(body: string): number {
  const end = Math.min(body.length, EVENT_PREVIEW_CHARS);
  let lines = 1;
  for (let offset = 0; offset < end; offset += 1) {
    if (body[offset] !== "\n") continue;
    lines += 1;
    if (lines > EVENT_PREVIEW_LINES) return offset;
  }
  return end > 0 && (body.codePointAt(end - 1) ?? 0) > 0xffff ? end - 1 : end;
}

const EventPart: DataMessagePartComponent<AgentEventData> = ({ data }) =>
  data.backgroundJobs === undefined ? (
    <GenericEventPart data={data} />
  ) : (
    <BackgroundResult
      body={data.body}
      jobsTruncated={data.backgroundJobsTruncated}
      jobs={data.backgroundJobs}
      source={data.source}
    />
  );

function GenericEventPart({ data: { body, code, source } }: { data: AgentEventData }): ReactNode {
  const [expanded, setExpanded] = useState(false);
  const bodyId = useId();
  const previewEnd = eventPreviewEnd(body);
  const foldable = previewEnd < body.length;
  const EventBodyTag = code ? "pre" : "div";
  return (
    <>
      {}
      <ReferenceHostIs host="diff">
        <p
          className={`mb-1 text-xs font-semibold whitespace-pre-wrap [overflow-wrap:anywhere] ${textSecondaryOnCanvas}`}
          data-testid="agent-event-source"
        >
          <MarkdownBody
            markdown={source}
            surface="agent-event-words"
            taskComments={WHOLE_TEXT}
            variant="inline"
          />
        </p>
        {body === "" ? null : (
          <EventBodyTag
            className={`whitespace-pre-wrap [overflow-wrap:anywhere] ${code ? "font-mono text-xs" : ""}`}
            data-testid="agent-event-body"
            id={bodyId}
          >
            <MarkdownBody
              markdown={foldable && !expanded ? `${body.slice(0, previewEnd)}…` : body}
              surface="agent-event-words"
              taskComments={foldable && !expanded ? EMPTY_CUT : WHOLE_TEXT}
              variant="inline"
            />
          </EventBodyTag>
        )}
      </ReferenceHostIs>
      {foldable ? (
        <DisclosureToggle
          controls={bodyId}
          expanded={expanded}
          label={expanded ? "Hide full event" : "Show full event"}
          onToggle={() => setExpanded((open) => !open)}
          testId="agent-event-toggle"
          textClassName={textSecondaryOnSurface}
        />
      ) : null}
    </>
  );
}

const EVENT_PARTS = {
  data: { by_name: { [AGENT_EVENT_PART]: EventPart, [AGENT_IMAGES_PART]: AgentImagesPart } },
};

function EventMessage({ turn }: { turn: string }): ReactNode {
  return (
    <div
      className={`mt-4 min-w-0 rounded-lg border px-3 py-2 text-sm ${card} ${borderDefault} ${textPrimaryOnCanvas}`}
      data-message-id={turn}
      data-testid="agent-message-event"
    >
      <MessagePrimitive.Parts components={EVENT_PARTS} />
    </div>
  );
}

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

function SendMark({
  body,
  text,
  turn,
}: {
  body: string | undefined;
  text: string;
  turn: string;
}): ReactNode {
  const sendAgain = useContext(SendAgainContext);
  return (
    <div className={`mt-1 flex items-center gap-2 text-xs ${textSecondaryOnCanvas}`}>
      <span>{text}</span>
      {sendAgain === null || body === undefined || body === "" ? null : (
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

function UserMessage(): ReactNode {
  const turn = useTurnKey();
  const event = useAuiState((state) =>
    state.message.content.some((part) => part.type === "data" && part.name === AGENT_EVENT_PART)
  );
  return event ? <EventMessage turn={turn} /> : <PersonMessage turn={turn} />;
}

function PersonMessage({ turn }: { turn: string }): ReactNode {
  const actor = useAuiState(
    (state) => readDispatchMarks(state.message.metadata.custom).author?.actor
  );
  const issue = useAuiState(
    (state) => readDispatchMarks(state.message.metadata.custom).author?.issue
  );
  const { deleted, edited } = useCorrection();
  const dispatchTurn = useAuiState(
    (state) => readDispatchMarks(state.message.metadata.custom).dispatchTurn
  );
  const heldSendRowKey = useAuiState(
    (state) => readDispatchMarks(state.message.metadata.custom).heldSendRowKey
  );
  const held = heldSendRowKey !== undefined;
  const testId = actor === undefined ? "agent-message-user" : "agent-message-other";
  const withdrawnBody = useAuiState(
    (state) => readDispatchMarks(state.message.metadata.custom).withdrawnBody
  );
  const sendStatus = useAuiState(
    (state) => readDispatchMarks(state.message.metadata.custom).sendStatus
  );
  const sendAgainBody = useAuiState(
    (state) => readDispatchMarks(state.message.metadata.custom).sendAgainBody
  );
  const withdrawn =
    withdrawnBody === undefined ? null : (
      <SendMark body={withdrawnBody} text="Not run" turn={turn} />
    );
  return (
    <div
      className={actor === undefined ? "mt-4 flex flex-col items-end gap-1" : "mt-4"}
      data-agent-turn={actor === undefined ? "user" : undefined}
      data-dispatch-turn={dispatchTurn}
      data-message-id={turn}
      data-send-held={held ? "" : undefined}
      data-testid={held ? "agent-send-held" : testId}
      {...(held ? ROW_MARKER : {})}
    >
      <div
        className={`max-w-[80%] rounded-xl px-3 py-2 text-sm ${actor === undefined ? surfaceMutedBg : `border ${borderDefault}`} ${textPrimaryOnCanvas}${held ? " opacity-80" : ""}`}
      >
        {held ? <PendingSendLabel /> : null}
        {actor === undefined ? null : (
          <p className={`mb-1 text-xs font-semibold ${textSecondaryOnCanvas}`}>
            <AgentName actor={actor} inline />
            {issue === undefined ? null : ` · ${issue}`}
            <EditedMark at={edited} deleted={deleted} />
          </p>
        )}
        <CorrectedParts deleted={deleted} />
        {withdrawn}
        {sendStatus === undefined ? null : (
          <SendMark body={sendAgainBody} text={sendStatus} turn={turn} />
        )}
      </div>
      {heldSendRowKey === undefined ? null : <LiveSendStatus rowKey={heldSendRowKey} />}
    </div>
  );
}

function AssistantMessage(): ReactNode {
  const fromDispatch = useAuiState(
    (state) => readDispatchMarks(state.message.metadata.custom).dispatch === true
  );
  const model = useAuiState((state) => readDispatchMarks(state.message.metadata.custom).model);
  const running = useAuiState((state) => state.message.status?.type === "running");
  const { deleted, edited } = useCorrection();
  const turn = useTurnKey();
  const newest = useAuiState(
    (state) => state.thread.messages.length - state.message.index <= FIRST_CARDS
  );
  const reasoningTurn = useMemo(() => ({ newest, running, turn }), [newest, running, turn]);
  if (fromDispatch) {
    return (
      <div
        className={`mt-4 rounded-xl border px-3 py-2 text-sm ${card} ${borderDefault} ${textPrimaryOnCanvas}`}
        data-message-id={turn}
        data-testid="agent-dispatch-reply"
      >
        <p className={`mb-1 text-xs font-semibold ${textSecondaryOnCanvas}`}>
          Reply via Dispatch
          <EditedMark at={edited} deleted={deleted} />
        </p>
        <CorrectedParts deleted={deleted} />
      </div>
    );
  }
  return (
    <div
      className={`mt-4 text-sm ${textPrimaryOnCanvas}`}
      data-agent-turn="assistant"
      data-message-id={turn}
      data-testid="agent-message-assistant"
    >
      {model === undefined ? null : (
        <p
          className={`mb-1 truncate text-xs ${textMutedOnCanvas}`}
          data-testid="agent-message-model"
          title={model}
        >
          <TruncatedText>{model}</TruncatedText>
        </p>
      )}
      {running ? (
        <p className={`mb-1 text-xs ${textMutedOnCanvas}`} data-testid="agent-message-running">
          writing…
        </p>
      ) : null}
      <ReasoningTurn.Provider value={reasoningTurn}>
        <MessagePrimitive.Parts
          components={{
            data: PICTURE_PARTS,
            Reasoning,
            Text: MarkdownText,
            tools: { Fallback: ToolCall },
          }}
        />
      </ReasoningTurn.Provider>
    </div>
  );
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

const NO_ANSWER = new Error("The turns could not be read.");

function HistoryPageButton({
  busyLabel,
  disabled,
  failed,
  held,
  label,
  load,
  loading,
  ref,
}: {
  busyLabel: string;
  disabled: boolean;
  failed: boolean;
  held: boolean;
  label: string;
  load?: (() => Promise<void>) | undefined;
  loading: boolean;
  ref: Ref<HTMLButtonElement>;
}): ReactNode {
  const page = useReadButton({
    held,
    reads: [ownRead(loading, failed ? NO_ANSWER : undefined)],
    ref,
    start: () => void load?.(),
    words: { busy: busyLabel, idle: label },
  });
  return (
    <button
      className={`mt-1 min-h-11 rounded-md border px-3 text-sm ${secondaryButtonBorder} ${secondaryButtonHoverBorder} ${secondaryButtonText} disabled:opacity-50 refused:cursor-not-allowed refused:opacity-50`}
      disabled={disabled && !held}
      {...page.props}
      type="button"
    >
      {page.label}
    </button>
  );
}

function EarlierTurnsControl({
  buttonRef,
  control,
  keepPlace,
}: {
  buttonRef: Ref<HTMLButtonElement>;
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
        busyLabel="Loading earlier turns…"
        disabled={control.disabled}
        failed={control.kind === "page" && control.error}
        held={control.kind === "page" && control.held}
        label="Load earlier turns"
        load={control.kind === "page" ? () => control.load(keepPlace) : undefined}
        loading={control.kind === "page" && control.loading}
        ref={buttonRef}
      />
      {control.kind === "page" && control.error ? (
        <p className={`mt-1 text-sm ${dangerText}`} role="status">
          Could not load earlier turns. Try again.
        </p>
      ) : null}
    </div>
  );
}

function MissingTurnsControl({
  buttonRef,
  control,
}: {
  buttonRef: Ref<HTMLButtonElement>;
  control: GapControl;
}): ReactNode {
  const error = control.kind === "gap" && control.error;
  return (
    <div className="pb-2" data-testid="agent-history-gap">
      <div className={`text-sm ${error ? dangerText : textMutedOnCanvas}`} role="status">
        <p>{error ? "Could not load missing turns." : "Some turns may be missing."}</p>
        {control.kind === "unavailable" ? <p>This session cannot send earlier turns.</p> : null}
      </div>
      {control.kind !== "unavailable" ? (
        <HistoryPageButton
          busyLabel="Loading missing turns…"
          disabled={control.kind !== "gap" || control.disabled}
          failed={error}
          held={control.kind === "gap" && control.held}
          label={error ? "Retry missing turns" : "Load missing turns"}
          load={control.kind === "gap" ? control.load : undefined}
          loading={control.kind === "gap" && control.loading}
          ref={buttonRef}
        />
      ) : null}
    </div>
  );
}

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
  label: string;
};

function LiveMessageBox({
  box,
  composer,
  label,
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
      render={<GrowingTextarea label={label} />}
    />
  );
}

export interface StopPresentation {
  readonly control: { readonly busy: boolean; readonly press: () => void } | undefined;
  readonly outcome: string | undefined;
  readonly unavailable: string | undefined;
}

export interface AgentTranscriptProps {
  contentIds: readonly string[];
  earlierIds?: ReadonlySet<string> | undefined;
  earlierTurns?: EarlierTurns | undefined;
  empty: string;
  firstScreenReady?: boolean | undefined;
  front: boolean;
  gapControls?: ReadonlyMap<string, GapControl> | undefined;
  historyPages?: number | undefined;
  initialPlace: LivePlace | null;
  lineHold?: Ref<LineHold> | undefined;
  notice: string | undefined;
  onPlace: (place: LivePlace | null) => void;
  onViewportClick?: (() => void) | undefined;
  ownSendCount: number;
  replayCount: number;
  resetKey: string;
  showRest?: (() => void) | undefined;
  storedPending?: boolean | undefined;
  testId?: string | undefined;
}

export function AgentTranscript({
  contentIds,
  earlierIds,
  earlierTurns,
  empty,
  firstScreenReady,
  front,
  gapControls,
  historyPages,
  initialPlace,
  lineHold,
  notice,
  onPlace,
  onViewportClick,
  ownSendCount,
  replayCount,
  resetKey,
  showRest,
  storedPending,
  testId = "agent-thread",
}: AgentTranscriptProps): ReactNode {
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
  useImperativeHandle(lineHold, () => follow.holdLine, [follow.holdLine]);
  useEffect(() => {
    if (showRest !== undefined) startTransition(showRest);
  }, [showRest]);
  const [turnList, setTurnList] = useState<HTMLDivElement | null>(null);
  const nearTurns = useNearCards(follow.placed && front ? turnList : null, {
    attribute: "data-message-id",
    release: TURNS_RELEASE,
    root: viewport,
  });
  const columnWidth = useColumnWidth(turnList);
  const reasoningThread = useMemo(
    () => ({ holdLine: follow.holdLine, turns: nearTurns, width: columnWidth }),
    [columnWidth, follow.holdLine, nearTurns]
  );
  const historyButtonLeft = useFocusHandOff((left) =>
    viewport !== null && causedByReader(left) ? ownStopOf(viewport) : null
  );
  const renderMessage = useCallback(
    ({ message }: { message: MessageState }) => {
      if (message.role !== "user" && message.role !== "assistant") return null;
      const gap = gapControls?.get(turnKey(message.metadata.custom, message.id));
      const Turn = message.role === "user" ? UserMessage : AssistantMessage;
      return (
        <>
          {gap === undefined ? null : (
            <MissingTurnsControl buttonRef={historyButtonLeft} control={gap} />
          )}
          <Turn />
        </>
      );
    },
    [gapControls, historyButtonLeft]
  );
  const threadEmpty = useAuiState((state) => state.thread.isEmpty);
  const jumpRef = useRef<HTMLButtonElement>(null);
  useFootInset(jumpRef, front && !follow.atEnd, "page");
  return (
    <ErrorBoundary region="this conversation" resetKey={resetKey}>
      {}
      <div className="relative flex min-h-0 flex-1 flex-col">
        {}
        {notice === undefined || threadEmpty ? null : (
          <p className={`mt-3 text-sm ${textMutedOnCanvas}`} data-testid="agent-silence-line">
            {notice}
          </p>
        )}
        {}
        <ThreadPrimitive.Viewport
          aria-label="Transcript"
          autoScroll={false}
          className="relative mt-3 min-h-0 flex-1 overflow-y-auto pr-1 pl-1 [overflow-anchor:none]"
          data-live-thread=""
          data-testid={testId}
          onClick={onViewportClick}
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
                buttonRef={historyButtonLeft}
                control={earlierTurns}
                keepPlace={follow.keepPlaceForPrepend}
              />
            ) : earlierTurns?.kind === "unavailable" ? (
              <p className={`pb-2 text-sm ${textMutedOnCanvas}`} role="status">
                This session cannot send earlier turns.
              </p>
            ) : earlierTurns?.kind === "checking" ? (
              <p className={`pb-2 text-sm ${textMutedOnCanvas}`}>
                Waiting to check for earlier turns.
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
            <ReasoningThread.Provider value={reasoningThread}>
              <ThreadPrimitive.Messages>{renderMessage}</ThreadPrimitive.Messages>
            </ReasoningThread.Provider>
          </div>
          <div
            aria-hidden="true"
            className="pointer-events-none invisible absolute top-0 left-0 h-[calc(100%_+_var(--live-scroll-floor))] w-px"
            ref={floorSpacer}
          />
        </ThreadPrimitive.Viewport>
        {follow.atEnd ? null : (
          // biome-ignore lint/plugin/native-control: the design's buttons take no class, so none can float this jump control over the transcript
          <button
            // biome-ignore lint/plugin/literal-style: this layer lifts the jump control over its own transcript only, below the design's popup and dialog layers
            className={`absolute bottom-3 left-1/2 z-10 min-h-11 -translate-x-1/2 rounded-full px-4 text-sm font-semibold whitespace-nowrap shadow-lg ${primaryButtonBg} ${primaryButtonHoverBg}`}
            data-testid="jump-to-latest"
            onClick={follow.jumpToEnd}
            ref={jumpRef}
            type="button"
          >
            Jump to latest{follow.newCount === 0 ? "" : ` · ${follow.newCount} new`}
          </button>
        )}
      </div>
    </ErrorBoundary>
  );
}

export function AgentThread({
  activity,
  activityShown = false,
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
  lineHold,
  modes,
  notice,
  onPickMode,
  onPlace,
  ownSendCount,
  pictureReports,
  placeholder,
  replayCount,
  resetKey,
  sendAgain,
  sends,
  sessionId,
  showRest,
  stop,
  storedPending,
  submittedAt,
}: {
  activity?: Activity | undefined;
  activityShown?: boolean;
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
  lineHold?: Ref<LineHold> | undefined;
  modes: readonly MessageDeliveryMode[];
  notice: string | undefined;
  onPickMode: (mode: MessageDeliveryMode) => void;
  onPlace: (place: LivePlace | null) => void;
  ownSendCount: number;
  pictureReports?: PictureReadReports;
  placeholder: string;
  replayCount: number;
  resetKey: string;
  sendAgain?: SendAgainControl;
  sends: SessionSends;
  sessionId: string;
  showRest?: (() => void) | undefined;
  stop?: StopPresentation;
  storedPending?: boolean;
  submittedAt?: RefObject<Event | undefined>;
}): ReactNode {
  const boxEmpty = useAuiState((state) => state.composer.isEmpty);
  const boxTextEmpty = useAuiState((state) => state.composer.text === "");
  const pictureSession = useMemo<PictureSession>(
    () => ({
      replays: replayCount,
      sessionId,
      ...(pictureReports !== undefined && { reports: pictureReports }),
    }),
    [pictureReports, replayCount, sessionId]
  );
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
  const phone = useMediaQuery(PHONE_VIEWPORT_QUERY);
  useEffect(() => {
    const node = inputRef.current;
    return () => cancelListTabExit(node);
  }, []);
  const [typing, setTyping] = useState(false);
  const keyboardLabel = typing ? "Hide keyboard" : "Show keyboard";
  return (
    <ThreadPrimitive.Root className="flex min-h-0 flex-1 flex-col">
      <SendControls.Provider value={sends}>
        <SendAgainContext.Provider value={sendAgain === undefined ? null : { ...sendAgain, held }}>
          <AgentImagesSession.Provider value={pictureSession}>
            <AgentTranscript
              contentIds={contentIds}
              earlierIds={earlierIds}
              earlierTurns={earlierTurns}
              empty={empty}
              firstScreenReady={firstScreenReady}
              front={front}
              gapControls={gapControls}
              historyPages={historyPages}
              initialPlace={initialPlace}
              lineHold={lineHold}
              notice={notice}
              onPlace={onPlace}
              onViewportClick={phone && typing ? () => inputRef.current?.blur() : undefined}
              ownSendCount={ownSendCount}
              replayCount={replayCount}
              resetKey={resetKey}
              showRest={showRest}
              storedPending={storedPending}
            />
          </AgentImagesSession.Provider>
        </SendAgainContext.Provider>
      </SendControls.Provider>
      {activity === undefined ? null : (
        <ErrorBoundary region="the to-do list and subagents" resetKey={resetKey}>
          <ActivityPills
            key={sessionId}
            paneShown={activityShown}
            plan={activity.plan}
            subagents={activity.subagents}
          />
        </ErrorBoundary>
      )}
      {}
      <ComposerPrimitive.Unstable_TriggerPopoverRoot>
        <ComposerPrimitive.Root
          className={`relative mt-3 flex flex-col gap-1 border-t pt-3 ${borderDefault}`}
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
            <div
              className={`relative min-w-0 flex-1 group-data-[keyboard=up]/live:basis-full ${BOX_LIMIT_WITH_KEYBOARD}`}
            >
              <LiveMessageBox
                box={inputRef}
                composer={composer}
                data-agent-message=""
                label={placeholder}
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
                submitMode="enter"
                title={boxTextEmpty ? placeholder : undefined}
              />
              {boxTextEmpty ? (
                <span
                  aria-hidden="true"
                  className={`pointer-events-none absolute inset-0 m-px truncate px-3 py-2 text-sm max-xl:[font-size:1rem] ${textMutedOnCanvas}`}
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
              <button
                aria-label={keyboardLabel}
                className={composerIconButton}
                onClick={() => (typing ? inputRef.current?.blur() : inputRef.current?.focus())}
                onMouseDown={(event) => event.preventDefault()}
                title={keyboardLabel}
                type="button"
              >
                <ChevronIcon expanded={!typing} />
              </button>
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
                The page reloaded before it could add every file reference. Attach any missing files
                again.
              </p>
              <button
                aria-label="Dismiss attachment notice"
                className={`min-h-11 text-sm ${linkText} ${linkHoverText}`}
                onClick={() => views.dismissInterruptedAttachment(sessionId)}
                type="button"
              >
                Dismiss
              </button>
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
    </ThreadPrimitive.Root>
  );
}
