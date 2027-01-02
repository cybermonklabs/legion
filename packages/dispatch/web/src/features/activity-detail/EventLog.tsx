import { TextButton } from "@legion/design/ui";
import { type ReactNode, useMemo, useState } from "react";
import { Link } from "react-router-dom";

import { TruncatedText } from "../../components/TruncatedText";
import { useMediaQuery } from "../../hooks/useDialog";
import { textMutedOnCanvas } from "../../theme/classes";
import { TONE_TEXT, WORK_LINK } from "../activity-strip/design-tone";
import {
  figureWords,
  pluralWords,
  utcClock,
  utcDayClock,
  utcWeekday,
} from "../activity-strip/design-words";
import type { LogEntry, LogTone } from "./event-log-model";

const PHONE_QUERY = "(max-width: 719px)";
const SHOWN_ROWS = 30;
const SHOWN_ROWS_ON_PHONE = 15;
const MINUTE = 60_000;

const WORDS_TONE: Readonly<Record<LogTone, string>> = {
  bad: TONE_TEXT.bad,
  done: TONE_TEXT.done,
  plain: "",
};

interface LogRow {
  readonly entry: LogEntry;
  readonly members: readonly LogEntry[];
}

function dayOf(at: string): string {
  return new Date(Date.parse(at)).toISOString().slice(0, 10);
}

function sameMinute(a: string, b: string): boolean {
  return Math.floor(Date.parse(a) / MINUTE) === Math.floor(Date.parse(b) / MINUTE);
}

function foldsInto(row: LogRow, entry: LogEntry): boolean {
  const newest = row.entry;
  if (entry.kind === "comment.created" || entry.kind !== newest.kind) return false;
  if (entry.author !== newest.author || dayOf(entry.at) !== dayOf(newest.at)) return false;
  if (entry.kind === "artifact.approved") return true;
  if (entry.kind === "issue.role_holders_changed") return sameMinute(entry.at, newest.at);
  return entry.words.text === newest.words.text;
}

function logRows(entries: readonly LogEntry[]): LogRow[] {
  const rows: LogRow[] = [];
  for (const entry of entries) {
    const last = rows.at(-1);
    if (last !== undefined && foldsInto(last, entry)) {
      rows[rows.length - 1] = { entry: last.entry, members: [...last.members, entry] };
    } else {
      rows.push({ entry, members: [entry] });
    }
  }
  return rows;
}

function oldestOf(row: LogRow): string {
  return (row.members.at(-1) ?? row.entry).at;
}

function rowText({ entry, members }: LogRow): string {
  const count = members.length;
  if (count === 1) return entry.words.text;
  if (entry.kind === "artifact.approved") return `approved ${figureWords(count)} documents`;
  const texts = [...new Set(members.map((member) => member.words.text))];
  return texts.length === 1 ? `${entry.words.text} ×${figureWords(count)}` : texts.join("; ");
}

function OpenText({ row }: { readonly row: LogRow }): ReactNode {
  if (row.members.length === 1) {
    return (
      <span className={`block whitespace-normal ${WORDS_TONE[row.entry.words.tone]}`}>
        {row.entry.words.text}
      </span>
    );
  }
  return (
    <span className="block whitespace-normal">
      {row.members.map((member) => (
        <span className={`block ${WORDS_TONE[member.words.tone]}`} key={member.id}>
          {utcClock(member.at)} {member.words.text}
        </span>
      ))}
    </span>
  );
}

function LogLine({
  open,
  row,
  toggle,
}: {
  readonly open: boolean;
  readonly row: LogRow;
  readonly toggle: (id: string) => void;
}): ReactNode {
  const { entry } = row;
  const { who } = entry;
  const text = rowText(row);
  return (
    <li
      className="grid grid-cols-[56px_110px_minmax(0,1fr)] items-baseline gap-x-3 border-t border-surface-muted px-3 py-1 text-sm hover:bg-surface-muted max-[719px]:grid-cols-[44px_minmax(0,1fr)]"
      data-event-id={entry.id}
    >
      <time className={`text-xs tabular-nums ${textMutedOnCanvas}`} dateTime={entry.at}>
        {utcClock(entry.at)}
      </time>
      <TruncatedText
        className={`block min-w-0 text-xs ${entry.person ? "font-semibold text-ink-primary" : "text-ink-secondary"}`}
        title={who.title ?? who.label}
      >
        {who.to === undefined ? (
          who.label
        ) : (
          <Link className={WORK_LINK} to={who.to}>
            {who.label}
          </Link>
        )}
      </TruncatedText>
      <span className="min-w-0 max-[719px]:col-span-2">
        <TextButton aria-expanded={open} onClick={() => toggle(entry.id)} tone="inherit" wrap>
          {open ? (
            <OpenText row={row} />
          ) : (
            <TruncatedText
              className={`block max-[719px]:line-clamp-2 max-[719px]:whitespace-normal ${WORDS_TONE[entry.words.tone]}`}
              title={text}
            >
              {text}
            </TruncatedText>
          )}
        </TextButton>
      </span>
    </li>
  );
}

function LogDays({
  open,
  rows,
  toggle,
}: {
  readonly open: ReadonlySet<string>;
  readonly rows: readonly LogRow[];
  readonly toggle: (id: string) => void;
}): ReactNode {
  const days: { readonly key: string; readonly rows: LogRow[] }[] = [];
  for (const row of rows) {
    const key = dayOf(row.entry.at);
    const day = days.at(-1);
    if (day?.key === key) day.rows.push(row);
    else days.push({ key, rows: [row] });
  }
  return days.map((day) => (
    <div key={day.key}>
      <h3 className="border-t border-line px-3 pt-2 pb-1 text-xs font-semibold text-ink-secondary">
        {utcWeekday(day.key)}
      </h3>
      <ol className="m-0 list-none p-0">
        {day.rows.map((row) => (
          <LogLine key={row.entry.id} open={open.has(row.entry.id)} row={row} toggle={toggle} />
        ))}
      </ol>
    </div>
  ));
}

export function EventLog({
  empty,
  entries,
}: {
  readonly empty: string;
  readonly entries: readonly LogEntry[];
}): ReactNode {
  const phone = useMediaQuery(PHONE_QUERY);
  const [open, setOpen] = useState<ReadonlySet<string>>(() => new Set());
  const rows = useMemo(() => logRows(entries), [entries]);
  const toggle = (id: string) =>
    setOpen((held) => {
      const next = new Set(held);
      if (!next.delete(id)) next.add(id);
      return next;
    });
  if (rows.length === 0) {
    return (
      <div className="min-w-0">
        <p className={`m-0 px-3 pb-3 text-sm ${textMutedOnCanvas}`}>{empty}</p>
      </div>
    );
  }
  const limit = phone ? SHOWN_ROWS_ON_PHONE : SHOWN_ROWS;
  const older = rows.slice(limit);
  const last = older.at(-1);
  const oldest = last === undefined ? undefined : oldestOf(last);
  const count = pluralWords(
    older.reduce((total, row) => total + row.members.length, 0),
    "older event"
  );
  return (
    <div className="min-w-0 pb-2">
      <LogDays open={open} rows={rows.slice(0, limit)} toggle={toggle} />
      {oldest === undefined ? null : (
        <details className="group">
          <summary className="cursor-pointer list-none border-t border-line px-3 py-2 text-sm text-ink-secondary [&::-webkit-details-marker]:hidden">
            <span
              aria-hidden="true"
              className="mr-2 inline-block size-0 border-y-4 border-l-[6px] border-y-transparent border-l-ink-muted align-middle group-open:rotate-90"
            />
            <b className="font-semibold text-ink-primary">{count}</b>
            {` · to ${utcDayClock(oldest)}`}
          </summary>
          <LogDays open={open} rows={older} toggle={toggle} />
        </details>
      )}
    </div>
  );
}
