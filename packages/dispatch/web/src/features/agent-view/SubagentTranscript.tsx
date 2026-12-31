import {
  AssistantRuntimeProvider,
  ThreadPrimitive,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type { AgentStreamSubagent } from "@legion/contracts";
import { agentStreamSubagentEnded } from "@legion/contracts/agent-stream";
import { Button, TextButton } from "@legion/design/ui";
import { type ReactNode, type Ref, type RefObject, useMemo } from "react";
import { causedByReader } from "../../components/focus-place";
import { ownRead, useReadButton } from "../../components/read-button";
import { TruncatedText } from "../../components/TruncatedText";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, dangerText, textPrimaryOnCanvas } from "../../theme/shell-classes";
import { useAgentText } from "../refs/AgentName";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { StateMark, SUBAGENT_LOOKS, useNow } from "./ActivityLists";
import { keepMessage } from "./AgentRuntimeThread";
import { AgentTranscript } from "./AgentThread";
import { ranWords } from "./activity";
import { AgentImagesSession, type PictureSession } from "./agent-images-part";
import { toThreadMessages, withoutRefusedMessages } from "./conversation";
import { dispatchMetadata, messageKey } from "./dispatch-marks";
import { ThreadTakesReplies } from "./tool-parts";
import type { LineHold } from "./use-live-follow";
import { type SubagentRead, useSubagentTranscript } from "./useSubagentTranscript";

const READ_WORDS: Readonly<Record<Exclude<SubagentRead, "read">, string>> = {
  failed: "Could not read this subagent's transcript.",
  loading: "Reading this subagent's transcript…",
  "no-answer": "The session did not send this subagent's transcript.",
};

const READ_FAILED = new Error(READ_WORDS.failed);

function emptyWords(read: SubagentRead, ended: boolean): string {
  if (read !== "read") return READ_WORDS[read];
  return ended
    ? "No transcript is recorded."
    : "No transcript is recorded yet. Its turns show here once it has some.";
}

function noPlace(): void {}

async function noSend(): Promise<void> {}

function LockMark(): ReactNode {
  return (
    <svg aria-hidden="true" className="size-4 shrink-0" fill="none" viewBox="0 0 24 24">
      <rect height="10" rx="2" stroke="currentColor" strokeWidth="2" width="14" x="5" y="11" />
      <path d="M8 11V8a4 4 0 0 1 8 0v3" stroke="currentColor" strokeWidth="2" />
    </svg>
  );
}

export function SubagentTranscript({
  back,
  front,
  lineHold,
  listed,
  refusedMessages,
  sessionId,
  subagent,
  viewRef,
}: {
  back: () => void;
  front: boolean;
  lineHold: Ref<LineHold>;
  listed: boolean;
  refusedMessages: ReadonlySet<string> | undefined;
  sessionId: string;
  subagent: AgentStreamSubagent & { readonly transcriptCursor: string };
  viewRef: RefObject<HTMLElement | null>;
}): ReactNode {
  const { state, transcriptCursor } = subagent;
  const ended = agentStreamSubagentEnded(subagent);
  const transcript = useSubagentTranscript(
    sessionId,
    transcriptCursor,
    `${listed}\n${JSON.stringify(subagent)}`,
    front
  );
  const { refused } = transcript;
  const title = refused ? "Subagent" : subagent.title;
  const known = !refused && (listed || ended);
  const look = SUBAGENT_LOOKS[state];
  const now = useNow(!refused && listed && !ended && subagent.startedAt !== undefined);
  const ran = known ? ranWords(subagent, now) : undefined;
  const phone = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const parent = useAgentText(sessionId).sessionText(sessionId, undefined);
  const conversation = useMemo(
    () => withoutRefusedMessages(transcript.conversation, refusedMessages),
    [transcript.conversation, refusedMessages]
  );
  const messages = useMemo(
    () =>
      toThreadMessages(conversation).map((message) =>
        message.role === "user" && message.metadata === undefined
          ? {
              ...message,
              metadata: dispatchMetadata({ author: { actor: { id: sessionId, kind: "session" } } }),
            }
          : message
      ),
    [sessionId, conversation]
  );
  const runtime = useExternalStoreRuntime({
    convertMessage: keepMessage,
    isRunning: false,
    messages,
    onNew: noSend,
  });
  const contentIds = useMemo(() => messages.map(messageKey), [messages]);
  const pictureSession = useMemo<PictureSession>(
    () => ({ replays: transcript.replaced, sessionId }),
    [sessionId, transcript.replaced]
  );
  const { historyMessages } = transcript.conversation;
  const failed = transcript.read === "failed" || transcript.read === "no-answer";
  const againLeft = useFocusHandOff((left) => (causedByReader(left) ? viewRef.current : null));
  const retry = useReadButton({
    reads: [ownRead(transcript.retrying, failed ? READ_FAILED : undefined)],
    ref: againLeft,
    start: transcript.retry,
    words: { busy: "Trying again…", idle: "Try again" },
  });
  return (
    <section
      aria-label={refused ? "Subagent transcript" : `Transcript of ${title}`}
      className="flex min-h-0 min-w-0 flex-1 flex-col outline-none"
      data-testid="agent-subagent-transcript"
      ref={viewRef}
      tabIndex={-1}
    >
      <div
        className={`mt-3 flex flex-wrap items-center gap-x-2 gap-y-1 border-b pb-2 ${borderDefault}`}
        data-testid="agent-subagent-bar"
      >
        <span className="flex min-w-0 max-w-full items-center gap-2">
          <TextButton
            aria-label={`Back to ${parent}`}
            onClick={back}
            title={`Back to ${parent}`}
            tone="muted"
          >
            {`← ${parent}`}
          </TextButton>
          <span aria-hidden="true" className={textMutedOnCanvas}>
            ›
          </span>
        </span>
        <span className="flex min-w-0 flex-1 basis-40 items-center gap-2">
          {known ? <StateMark mark={look.mark} /> : null}
          <TruncatedText className={`text-sm font-semibold ${textPrimaryOnCanvas}`} title={title}>
            {title}
          </TruncatedText>
        </span>
        {refused ? null : (
          <span className={`min-w-0 text-xs ${textMutedOnCanvas}`}>
            {subagent.agent === undefined ? null : `${subagent.agent} · `}
            {known ? <span className={look.tone}>{look.word}</span> : null}
            {ran === undefined ? null : ` ${ran}`}
            {listed ? null : `${known ? " · " : ""}No longer in the session's list`}
          </span>
        )}
      </div>
      <ThreadTakesReplies.Provider value={false}>
        <AssistantRuntimeProvider runtime={runtime}>
          <ThreadPrimitive.Root className="flex min-h-0 flex-1 flex-col">
            <AgentImagesSession.Provider value={pictureSession}>
              <AgentTranscript
                contentIds={contentIds}
                earlierIds={historyMessages}
                earlierTurns={transcript.earlierTurns}
                empty={emptyWords(transcript.read, ended || !listed)}
                front={front}
                historyPages={transcript.pages}
                lineHold={lineHold}
                initialPlace={null}
                notice={undefined}
                onPlace={noPlace}
                ownSendCount={0}
                replayCount={transcript.replaced}
                resetKey={transcriptCursor}
                testId="agent-subagent-thread"
              />
            </AgentImagesSession.Provider>
          </ThreadPrimitive.Root>
        </AssistantRuntimeProvider>
      </ThreadTakesReplies.Provider>
      {failed && messages.length > 0 ? (
        <p className={`mt-2 text-sm ${dangerText}`} role="status">
          {READ_WORDS[transcript.read === "failed" ? "failed" : "no-answer"]}
        </p>
      ) : null}
      <div
        className={`mt-3 flex flex-wrap items-center gap-x-3 gap-y-1 border-t pt-3 text-sm ${borderDefault} ${textMutedOnCanvas}`}
        data-testid="agent-read-only"
      >
        {refused ? null : (
          <span className="flex min-w-0 items-center gap-2">
            <LockMark />
            <TruncatedText className="min-w-0" title={`Read-only: ${title}'s own session`}>
              Read-only: {title}'s own session
            </TruncatedText>
          </span>
        )}
        {phone ? null : (
          <span className="shrink-0">
            <kbd className="font-sans">Esc</kbd> goes back
          </span>
        )}
        {failed || transcript.retrying ? (
          <Button {...retry.props} pending={retry.out} variant="link">
            {retry.label}
          </Button>
        ) : null}
      </div>
    </section>
  );
}
