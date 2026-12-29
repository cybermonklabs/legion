import { type ReactNode, useContext, useState } from "react";

import type { Ask } from "../../api/types";
import { useHeldThroughAnswer } from "../../components/held-press";
import { Timestamp } from "../../components/list/age";
import { PeoplePicker } from "../../components/PeoplePicker";
import { QueryError } from "../../components/QueryError";
import { usePageWords } from "../../components/tooltips";
import { badgeLow, badgePrimary, pageLabelChip, pagePaneBg } from "../../theme/classes";
import { pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
import {
  type AskHandOnWrite,
  type AskHandOnWrites,
  AskHandOnWritesContext,
  useAskHandOn,
  useInboxAskHandOn,
} from "../inbox/useAskHandOn";
import {
  badgeReachHandlers,
  badgeSelectPageBadge,
  badgeSelectPageTrigger,
  badgeSelectPageWrapper,
  badgeSelectWrapper,
} from "../issue/badge-select";
import { KeptNoteNotice } from "../writes/KeptWriteNotice";
import { ASK_HAND_ON_WORDS } from "./ask-body-words";
import { authored, type TextMarks } from "./ask-text";
import { handOnPeople } from "./hand-on-people";

const NOBODY = Object.freeze({ label: ASK_HAND_ON_WORDS.nobody, value: "" });

export function AskHandOn({
  ask,
  assignee,
  marks,
}: {
  ask: Ask;
  assignee: string | null;
  marks?: TextMarks;
}): ReactNode {
  const writes = useContext(AskHandOnWritesContext);
  return writes === undefined ? (
    <OwnAskHandOn ask={ask} assignee={assignee} marks={marks} />
  ) : (
    <InboxAskHandOn ask={ask} assignee={assignee} marks={marks} writes={writes} />
  );
}

function OwnAskHandOn({
  ask,
  assignee,
  marks,
}: {
  ask: Ask;
  assignee: string | null;
  marks: TextMarks | undefined;
}): ReactNode {
  return <HandOnControl ask={ask} assignee={assignee} marks={marks} write={useAskHandOn(ask)} />;
}

function InboxAskHandOn({
  ask,
  assignee,
  marks,
  writes,
}: {
  ask: Ask;
  assignee: string | null;
  marks: TextMarks | undefined;
  writes: AskHandOnWrites;
}): ReactNode {
  return (
    <HandOnControl
      ask={ask}
      assignee={assignee}
      marks={marks}
      write={useInboxAskHandOn(writes, ask)}
    />
  );
}

function HandOnControl({
  ask,
  assignee,
  marks,
  write,
}: {
  ask: Ask;
  assignee: string | null;
  marks: TextMarks | undefined;
  write: AskHandOnWrite;
}): ReactNode {
  const [wanted, setWanted] = useState(false);
  const [open, setOpen] = useState(false);
  const page = usePageWords();
  const held = useHeldThroughAnswer(write.pending);
  const people = handOnPeople(ask, assignee);
  const waitingOn = people.value;
  const handedOnBy = ask.asked_of_by ?? "";
  const handedOnAt = ask.asked_of_at ?? null;
  const tone = waitingOn === "" ? badgeLow : badgePrimary;
  const badgeTone =
    page === null
      ? `${tone.bg} ${tone.text}`
      : waitingOn === ""
        ? `${pagePaneBg} ${pageQuietText}`
        : pageLabelChip;
  const askedOf =
    marks === undefined ? (
      `${ASK_HAND_ON_WORDS.asked_of} ${waitingOn}`
    ) : (
      <span>
        {`${ASK_HAND_ON_WORDS.asked_of} `}
        {authored(marks, waitingOn)}
      </span>
    );
  return (
    <div
      className={`mt-1.5 flex flex-wrap items-center gap-x-1.5 gap-y-1 text-xs ${page === null ? textMutedOnSurface : pageQuietText}`}
    >
      {}
      <span
        className={page === null ? badgeSelectWrapper : badgeSelectPageWrapper}
        data-ask-hand-on={ask.id}
        {...badgeReachHandlers(() => setWanted(true))}
      >
        <PeoplePicker
          {...people}
          ariaDisabled={held}
          chevron={false}
          disabledOption={NOBODY}
          onOpenChange={(next) => setOpen(next && !held)}
          onPick={(login: string) => {
            if (held) return;
            if (login !== waitingOn) write.submit(login);
          }}
          open={open}
          triggerClassName={badgeSelectPageTrigger}
          wanted={wanted}
        >
          <span className={`${badgeSelectPageBadge} ${badgeTone}`} {...marks?.pageChrome}>
            {write.pending
              ? ASK_HAND_ON_WORDS.handing_on
              : waitingOn === ""
                ? ASK_HAND_ON_WORDS.asked_of_nobody
                : askedOf}
          </span>
        </PeoplePicker>
      </span>
      {handedOnBy === "" || handedOnAt === null ? null : (
        <span
          className={page === null ? undefined : "min-w-0 max-w-full [overflow-wrap:anywhere]"}
          {...marks?.pageChrome}
        >
          {`${ASK_HAND_ON_WORDS.handed_on_by} `}
          {authored(marks, handedOnBy)} <Timestamp at={handedOnAt} />
        </span>
      )}
      <HandOnOutcome className="basis-full" marks={marks} write={write} />
    </div>
  );
}

export function HandOnOutcome({
  className,
  marks,
  write,
}: {
  className: string;
  marks?: TextMarks;
  write: AskHandOnWrite;
}): ReactNode {
  return (
    <>
      {write.failed ? (
        <div className={className} {...marks?.authorText}>
          <QueryError
            message={write.error ?? ASK_HAND_ON_WORDS.failed}
            onRetry={write.retry}
            retrying={write.pending}
          />
        </div>
      ) : null}
      {write.kept === undefined ? null : <KeptNoteNotice className={className} kept={write.kept} />}
    </>
  );
}
