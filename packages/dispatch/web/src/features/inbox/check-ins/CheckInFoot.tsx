import {
  Icon,
  Menu,
  MenuItem,
  MenuPopup,
  MenuRadioGroup,
  MenuRadioItem,
  MenuSeparator,
  MenuTrigger,
  TextButton,
} from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import type { IssueCheckIn } from "../../../api/client";
import { whoAmIQuery } from "../../../api/queries";
import { focusLost, focusOwnStop } from "../../../components/focus-place";
import { useRelativeTimeTick } from "../../../components/list/age";
import { QueryError } from "../../../components/QueryError";
import { pageMenu, pageMenuItem } from "../../../theme/classes";
import { pageMutedText } from "../../../theme/shell-classes";
import { useAgentText } from "../../refs/AgentName";
import { AgentDialog } from "./AgentDialog";
import { type CheckInWrite, checkInWriteNote, useCheckInWrite } from "./check-in-write";
import { QuestionDialog } from "./QuestionDialog";
import { takeTurnedOn } from "./turned-on";
import { footWords, nextCheckInWords, scheduleHoursFor, scheduleWords } from "./words";

type Opened = "agent" | "question";

function FootDialog({
  checkIn,
  onClose,
  opened,
  restoreFocusTo,
  write,
}: {
  checkIn: IssueCheckIn;
  onClose: () => void;
  opened: Opened;
  restoreFocusTo: () => HTMLElement | undefined;
  write: CheckInWrite;
}): ReactNode {
  const note = checkInWriteNote(write);
  const failure = note === undefined ? undefined : { message: note, onRetry: write.retry };
  return createPortal(
    opened === "agent" ? (
      <AgentDialog
        chosen={checkIn.session_id}
        failure={failure}
        onCancel={onClose}
        onChoose={(sessionId) =>
          sessionId === checkIn.session_id
            ? onClose()
            : write.mutate({ change: { session_id: sessionId }, kind: "agent" })
        }
        pending={write.isPending}
        restoreFocusTo={restoreFocusTo}
        submitLabel="Save"
        threadId={checkIn.thread_id}
      />
    ) : (
      <QuestionDialog
        failure={failure}
        onCancel={onClose}
        onSave={(prompt) =>
          prompt === checkIn.prompt
            ? onClose()
            : write.mutate({ change: { prompt }, kind: "prompt" })
        }
        pending={write.isPending}
        prompt={checkIn.prompt}
        restoreFocusTo={restoreFocusTo}
      />
    ),
    document.body
  );
}

function FootMenu({
  checkIn,
  full,
  issueKey,
  words,
}: {
  checkIn: IssueCheckIn;
  /** The schedule in full, as the menu's first line, where the trigger says it short. */
  full?: string | undefined;
  issueKey: string;
  words: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const [opened, setOpened] = useState<Opened | null>(null);
  const next = useRef<Opened | null>(null);
  const footer = useRef<HTMLDivElement>(null);
  const removal = useRef<{ readonly thread: HTMLElement; readonly pressed: HTMLElement } | null>(
    null
  );
  const trigger = useRef<HTMLButtonElement>(null);
  // A check-in the reader just turned on opens its question, as Dispatch stored it, once.
  useEffect(() => {
    if (takeTurnedOn(checkIn.thread_id)) setOpened("question");
  }, [checkIn.thread_id]);
  const write = useCheckInWrite(issueKey, (act) => {
    setOpened(null);
    if (act.kind !== "remove") return;
    const landing = removal.current;
    removal.current = null;
    if (landing === null || !landing.thread.isConnected) return;
    const active = document.activeElement;
    if (!focusLost() && active !== landing.pressed && !footer.current?.contains(active)) return;
    focusOwnStop(landing.thread);
  });
  const agents = useAgentText(checkIn);
  const agent =
    checkIn.session_id === ""
      ? agents.label({ id: "dispatch", kind: "system" })
      : agents.sessionText(
          checkIn.session_id,
          checkIn.session_title === "" ? undefined : checkIn.session_title
        );
  const paused = checkIn.state === "paused";
  const note = opened === null ? checkInWriteNote(write) : undefined;
  return (
    <div className="flex min-w-0 flex-col gap-2" data-check-in-foot="menu" ref={footer}>
      <Menu
        onOpenChange={(value) => {
          if (value) next.current = null;
          setOpen(value);
        }}
        onOpenChangeComplete={(value) => {
          if (value || next.current === null) return;
          write.reset();
          setOpened(next.current);
          next.current = null;
        }}
        open={open}
        restoreFocusTo={() => (next.current === null ? undefined : false)}
      >
        <MenuTrigger
          ref={trigger}
          render={
            <TextButton pending={write.isPending} tone="inherit" wrap>
              <span className="inline-flex items-center gap-1">
                {words}
                <Icon name="chevron-down" />
              </span>
            </TextButton>
          }
        />
        <MenuPopup align="start" aria-label="Check-in" className={pageMenu}>
          {full === undefined ? null : (
            <>
              <MenuItem className={pageMenuItem} data-check-in-foot-full="" disabled>
                {full}
              </MenuItem>
              <MenuSeparator />
            </>
          )}
          <MenuRadioGroup
            onValueChange={(value) => {
              const hours = scheduleHoursFor(checkIn.interval_hours).find(
                (shown) => shown === value
              );
              if (hours === undefined || hours === checkIn.interval_hours) return;
              write.mutate({ change: { interval_hours: hours }, kind: "interval" });
            }}
            value={checkIn.interval_hours}
          >
            {scheduleHoursFor(checkIn.interval_hours).map((hours) => (
              <MenuRadioItem className={pageMenuItem} closeOnClick key={hours} value={hours}>
                {scheduleWords(hours)}
              </MenuRadioItem>
            ))}
          </MenuRadioGroup>
          <MenuSeparator />
          <MenuItem
            className={pageMenuItem}
            onClick={() => {
              next.current = "agent";
            }}
          >
            {`Agent: ${agent}…`}
          </MenuItem>
          <MenuItem
            className={pageMenuItem}
            onClick={() => {
              next.current = "question";
            }}
          >
            Edit the question…
          </MenuItem>
          <MenuSeparator />
          <MenuItem
            className={pageMenuItem}
            onClick={() =>
              write.mutate({
                change: { state: paused ? "active" : "paused" },
                kind: paused ? "resume" : "pause",
              })
            }
          >
            {paused ? "Resume" : "Pause"}
          </MenuItem>
          <MenuItem
            className={pageMenuItem}
            onClick={(event) => {
              const thread =
                footer.current?.closest<HTMLElement>("[data-inbox-thread-card]") ??
                footer.current?.closest<HTMLElement>("[data-inbox-thread]") ??
                null;
              removal.current = thread === null ? null : { pressed: event.currentTarget, thread };
              write.mutate({ change: null, kind: "remove" });
            }}
          >
            Turn off
          </MenuItem>
        </MenuPopup>
      </Menu>
      {note === undefined ? null : <QueryError message={note} onRetry={write.retry} />}
      {opened === null ? null : (
        <FootDialog
          checkIn={checkIn}
          onClose={() => setOpened(null)}
          opened={opened}
          restoreFocusTo={() => trigger.current ?? undefined}
          write={write}
        />
      )}
    </div>
  );
}

export function CheckInFoot({
  checkIn,
  issueKey,
}: {
  checkIn: IssueCheckIn;
  issueKey: string;
}): ReactNode {
  const viewer = useQuery(whoAmIQuery()).data;
  useRelativeTimeTick();
  const words = footWords(checkIn, Date.now());
  const owns = viewer?.kind === "user" && viewer.login === checkIn.owner;
  return (
    <div className={`text-sm ${pageMutedText}`} data-check-in-foot-line={checkIn.state}>
      {owns ? (
        <FootMenu checkIn={checkIn} issueKey={issueKey} words={words} />
      ) : (
        <p data-check-in-foot="text">{words}</p>
      )}
    </div>
  );
}

/** The check-in's schedule in the head of its pane: how long until the next check-in, with its
 *  clock time, zone and schedule in the menu it opens for the check-in's owner, and in the words'
 *  title for anyone else. */
export function CheckInSchedule({
  checkIn,
  issueKey,
}: {
  checkIn: IssueCheckIn;
  issueKey: string;
}): ReactNode {
  const viewer = useQuery(whoAmIQuery()).data;
  useRelativeTimeTick();
  const now = Date.now();
  const words = nextCheckInWords(checkIn, now);
  const full = footWords(checkIn, now, undefined, true);
  const owns = viewer?.kind === "user" && viewer.login === checkIn.owner;
  return (
    <span className={`min-w-0 ${pageMutedText}`} data-check-in-schedule={checkIn.state}>
      {owns ? (
        <FootMenu checkIn={checkIn} full={full} issueKey={issueKey} words={words} />
      ) : (
        <span title={full}>{words}</span>
      )}
    </span>
  );
}
