import type { Actor } from "@legion/contracts";
import type { CheckInInput } from "@legion/contracts/dispatch-api-v2";
import { MenuGroup } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { createPortal } from "react-dom";
import { issueCheckInQuery } from "../../../api/check-ins";
import type { IssueCheckIn } from "../../../api/client";
import { whoAmIQuery } from "../../../api/queries";
import { usePanelParts } from "../../../components/panel-parts-store";
import { QueryError } from "../../../components/QueryError";
import { pageMutedText } from "../../../theme/shell-classes";
import { useAgentText } from "../../refs/AgentName";
import { commentQuery } from "../../refs/reference-target";
import { AgentDialog } from "./AgentDialog";
import { type CheckInAct, checkInWriteNote, useCheckInWrite } from "./check-in-write";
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
  const parts = usePanelParts();
  return parts === undefined ? null : (
    <parts.MoreMenuItem held={pending} label={children} onPress={onPress}>
      {children}
    </parts.MoreMenuItem>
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
  const note = checkInWriteNote(write);
  return createPortal(
    <AgentDialog
      chosen={undefined}
      failure={note === undefined ? undefined : { message: note, onRetry: write.retry }}
      onCancel={onClose}
      onChoose={(sessionId) => write.mutate(createAct(threadId, sessionId, NEW_CHECK_IN_HOURS))}
      pending={write.isPending}
      submitLabel="Get a check-in"
      submitting="Getting a check-in…"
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
  const kept = write.keptPendingRequest?.body as
    | { readonly check_in: CheckInInput | null }
    | undefined;
  const sent = write.isPending ? write.variables?.change : kept?.check_in;
  const bringsHere = sent?.thread_id === threadId;
  const [pressedOn, setPressedOn] = useState(read);
  const drawn = pending ? (pressedOn ?? read) : read;
  if (drawn === undefined || viewer?.kind !== "user") return null;
  const press = (act: CheckInAct) => {
    setPressedOn(read);
    write.mutate(act);
  };
  const live = drawn.check_in;
  const note = checkInWriteNote(write);
  const retry = write.retry;
  const failure =
    note === undefined ? null : (
      <>
        <div className="px-2">
          <QueryError message={note} />
        </div>
        {retry === undefined ? null : (
          <MenuRow onPress={retry} pending={pending}>
            Retry
          </MenuRow>
        )}
      </>
    );
  if (live !== null) {
    if (live.thread_id === threadId || live.owner !== viewer.login) return null;
    return (
      <MenuGroup
        aria-label="Check-in"
        className="flex flex-col"
        data-check-in-more="elsewhere"
        render={<span />}
      >
        <SectionHead>The check-in is in another thread</SectionHead>
        <MenuRow
          onPress={() => press({ change: { thread_id: threadId }, kind: "move" })}
          pending={pending}
        >
          {pending && bringsHere ? "Moving it here…" : "Move it here"}
        </MenuRow>
        {failure}
      </MenuGroup>
    );
  }
  const newest = newestSession(thread);
  if (newest === undefined) {
    return (
      <MenuGroup
        aria-label="Check-in"
        className="flex flex-col"
        data-check-in-more="choose"
        render={<span />}
      >
        <MenuRow onPress={onChooseAgent} pending={pending}>
          {pending && bringsHere ? "Getting a check-in…" : "Get a check-in…"}
        </MenuRow>
      </MenuGroup>
    );
  }
  const name = agents.sessionText(newest.id, newest.origin?.session_title || undefined);
  const label = `Get a check-in from ${name}`;
  return (
    <MenuGroup
      aria-label={label}
      className="flex flex-col"
      data-check-in-more="create"
      render={<span />}
    >
      <SectionHead>{label}</SectionHead>
      {MORE_HOURS.map((hours) => (
        <MenuRow
          key={hours}
          onPress={() => press(createAct(threadId, newest.id, hours))}
          pending={pending}
        >
          {pending && bringsHere && sent?.interval_hours === hours
            ? `${scheduleWords(hours)}: saving…`
            : scheduleWords(hours)}
        </MenuRow>
      ))}
      {failure}
    </MenuGroup>
  );
}
