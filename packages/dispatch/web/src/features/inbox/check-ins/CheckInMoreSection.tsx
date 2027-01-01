import { TextButton } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { createPortal } from "react-dom";

import { issueCheckInQuery } from "../../../api/check-ins";
import type { IssueCheckIn } from "../../../api/client";
import { whoAmIQuery } from "../../../api/queries";
import type { Actor } from "../../../api/types";
import { QueryError } from "../../../components/QueryError";
import { pageMutedText } from "../../../theme/shell-classes";
import { useAgentText } from "../../refs/AgentName";
import { commentQuery } from "../../refs/reference-target";
import { AgentDialog } from "./AgentDialog";
import {
  type CheckInAct,
  type CheckInWrite,
  checkInWriteNote,
  useCheckInWrite,
} from "./check-in-write";
import { DEFAULT_PROMPT, MORE_HOURS, NEW_CHECK_IN_HOURS, scheduleWords } from "./words";

function MenuRow({
  children,
  onPress,
  pending,
}: {
  children: string;
  onPress: () => void;
  pending: boolean;
}): ReactNode {
  return (
    <span className="flex px-2">
      <TextButton onClick={onPress} pending={pending} role="menuitem" tone="inherit">
        {children}
      </TextButton>
    </span>
  );
}

function SectionHead({ children }: { children: string }): ReactNode {
  return (
    <span aria-hidden="true" className={`px-2 pt-1 text-xs font-semibold ${pageMutedText}`}>
      {children}
    </span>
  );
}

type SessionAuthor = Actor & { kind: "session" };

function newestSession(
  thread: { comment: { author: Actor; created_at: string }; replies?: unknown } | undefined
): SessionAuthor | undefined {
  if (thread === undefined) return undefined;
  const replies = (thread.replies ?? []) as readonly { author: Actor; created_at: string }[];
  return [thread.comment, ...replies]
    .filter(
      (write): write is { author: SessionAuthor; created_at: string } =>
        write.author.kind === "session"
    )
    .sort((one, other) => Date.parse(other.created_at) - Date.parse(one.created_at))[0]?.author;
}

function createAct(
  threadId: string,
  sessionId: string,
  hours: IssueCheckIn["interval_hours"]
): CheckInAct {
  return {
    change: {
      interval_hours: hours,
      prompt: DEFAULT_PROMPT,
      session_id: sessionId,
      thread_id: threadId,
    },
    kind: "create",
  };
}

function writeRefusal(write: CheckInWrite): ReactNode {
  const note = checkInWriteNote(write);
  return note === undefined ? null : <QueryError message={note} onRetry={write.retry} />;
}

export function NewCheckInDialog({
  issueKey,
  onClose,
  threadId,
}: {
  issueKey: string;
  onClose: () => void;
  threadId: string;
}): ReactNode {
  const write = useCheckInWrite(issueKey, onClose);
  return createPortal(
    <AgentDialog
      chosen={undefined}
      failure={writeRefusal(write)}
      onCancel={onClose}
      onChoose={(sessionId) => write.mutate(createAct(threadId, sessionId, NEW_CHECK_IN_HOURS))}
      pending={write.isPending}
      submitLabel="Get a check-in"
      threadId={threadId}
    />,
    document.body
  );
}

export function CheckInMoreSection({
  close,
  issueKey,
  onChooseAgent,
  threadId,
}: {
  close: () => void;
  issueKey: string;
  onChooseAgent: () => void;
  threadId: string;
}): ReactNode {
  const read = useQuery(issueCheckInQuery(issueKey)).data;
  const viewer = useQuery(whoAmIQuery()).data;
  const thread = useQuery({ ...commentQuery(threadId), enabled: false }).data;
  const agents = useAgentText(thread);
  const write = useCheckInWrite(issueKey, close);
  const pending = write.isPending || write.keptPending;
  if (read === undefined || viewer?.kind !== "user") return null;
  const live = read.check_in;
  const failure = writeRefusal(write);
  if (live !== null) {
    if (live.thread_id === threadId || live.owner !== viewer.login) return null;
    return (
      // biome-ignore lint/a11y/useSemanticElements: the More menu groups inline menu items, and a fieldset groups form controls.
      <span
        aria-label="Check-in"
        className="flex flex-col"
        data-check-in-more="elsewhere"
        role="group"
      >
        <SectionHead>The check-in is in another thread</SectionHead>
        <MenuRow
          onPress={() => write.mutate({ change: { thread_id: threadId }, kind: "move" })}
          pending={pending}
        >
          Move it here
        </MenuRow>
        {failure}
      </span>
    );
  }
  const newest = newestSession(thread);
  if (newest === undefined) {
    return (
      // biome-ignore lint/a11y/useSemanticElements: the More menu groups inline menu items, and a fieldset groups form controls.
      <span
        aria-label="Check-in"
        className="flex flex-col"
        data-check-in-more="choose"
        role="group"
      >
        <MenuRow onPress={onChooseAgent} pending={pending}>
          Get a check-in…
        </MenuRow>
      </span>
    );
  }
  const name = agents.sessionText(newest.id, newest.origin?.session_title || undefined);
  const label = `Get a check-in from ${name}`;
  return (
    // biome-ignore lint/a11y/useSemanticElements: the More menu groups inline menu items, and a fieldset groups form controls.
    <span aria-label={label} className="flex flex-col" data-check-in-more="create" role="group">
      <SectionHead>{label}</SectionHead>
      {MORE_HOURS.map((hours) => (
        <MenuRow
          key={hours}
          onPress={() => write.mutate(createAct(threadId, newest.id, hours))}
          pending={pending}
        >
          {scheduleWords(hours)}
        </MenuRow>
      ))}
      {failure}
    </span>
  );
}
