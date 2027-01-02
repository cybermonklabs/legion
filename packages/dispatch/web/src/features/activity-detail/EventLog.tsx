import { Button, TextButton } from "@legion/design/ui";
import { type ReactNode, useMemo, useState } from "react";
import { Link } from "react-router-dom";

import { TruncatedText } from "../../components/TruncatedText";
import { textMutedOnCanvas } from "../../theme/classes";
import { TONE_TEXT, WORK_LINK } from "../activity-strip/design-tone";
import {
  figureWords,
  pluralWords,
  utcClock,
  utcDayClock,
  utcWeekday,
} from "../activity-strip/design-words";
import { useMediaQuery } from "../shell/useDialog";
import type { LogEntry, LogMore, LogTone } from "./event-log-model";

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
  readonly count: number;
  readonly entry: LogEntry;
  readonly oldest: string;
}

function dayOf(at: string): string {
  return new Date(Date.parse(at)).toISOString().slice(0, 10);
}

function foldsInto(row: LogRow, entry: LogEntry): boolean {
  const newest = row.entry;
  return (
    entry.kind !== "comment.created" &&
    entry.kind === newest.kind &&
    entry.author === newest.author &&
    dayOf(entry.at) === dayOf(newest.at) &&
    (entry.kind === "artifact.approved" || entry.words.text === newest.words.text)
  );
}

function logRows(entries: readonly LogEntry[]): LogRow[] {
  const rows: LogRow[] = [];
  for (const entry of entries) {
    const last = rows.at(-1);
    const sameHolders =
      last !== undefined &&
      entry.kind === "issue.role_holders_changed" &&
      last.entry.kind === entry.kind &&
      Math.floor(Date.parse(last.entry.at) / MINUTE) === Math.floor(Date.parse(entry.at) / MINUTE);
    if (last !== undefined && (sameHolders || foldsInto(last, entry))) {
      rows[rows.length - 1] = {
        count: last.count + (sameHolders ? 0 : 1),
        entry: last.entry,
        oldest: entry.at,
      };
    } else {
      rows.push({ count: 1, entry, oldest: entry.at });
    }
  }
  return rows;
}

function rowText({ count, entry }: LogRow): string {
  if (count === 1 || entry.kind === "result.recorded") return entry.words.text;
  if (entry.kind === "artifact.approved") return `approved ${figureWords(count)} documents`;
  return `${entry.words.text} ×${figureWords(count)}`;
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
            <span className={`block whitespace-normal ${WORDS_TONE[entry.words.tone]}`}>
              {text}
            </span>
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

function LoadOlder({ more }: { readonly more: LogMore }): ReactNode {
  return (
    <p className="m-0 px-3 py-2 text-sm">
      {more.failed && !more.busy ? (
        <span className={TONE_TEXT.bad}>Could not load them. </span>
      ) : null}
      <Button onClick={more.onMore} pending={more.busy} variant="link">
        {more.busy ? "Loading…" : more.failed ? "Try again" : "Show older events"}
      </Button>
    </p>
  );
}

export function EventLog({
  empty,
  entries,
  more,
}: {
  readonly empty: string;
  readonly entries: readonly LogEntry[];
  readonly more?: LogMore;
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
  const load = more === undefined ? null : <LoadOlder more={more} />;
  if (rows.length === 0) {
    return (
      <div className="min-w-0">
        <p className={`m-0 px-3 pb-3 text-sm ${textMutedOnCanvas}`}>{empty}</p>
        {load}
      </div>
    );
  }
  const limit = phone ? SHOWN_ROWS_ON_PHONE : SHOWN_ROWS;
  const older = rows.slice(limit);
  const oldest = older.at(-1)?.oldest;
  const count = pluralWords(older.length, "older event");
  return (
    <div className="min-w-0 pb-2">
      <LogDays open={open} rows={rows.slice(0, limit)} toggle={toggle} />
      {oldest === undefined ? (
        load
      ) : (
        <details className="group">
          <summary className="cursor-pointer list-none border-t border-line px-3 py-2 text-sm text-ink-secondary [&::-webkit-details-marker]:hidden">
            <span
              aria-hidden="true"
              className="mr-2 inline-block size-0 border-y-4 border-l-[6px] border-y-transparent border-l-ink-muted align-middle group-open:rotate-90"
            />
            <b className="font-semibold text-ink-primary">
              {more === undefined ? count : `${count} loaded`}
            </b>
            {` · to ${utcDayClock(oldest)}`}
          </summary>
          <LogDays open={open} rows={older} toggle={toggle} />
          {load}
        </details>
      )}
    </div>
  );
}
