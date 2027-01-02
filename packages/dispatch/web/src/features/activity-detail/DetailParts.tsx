import { ChoiceChips } from "@legion/design/ui";
import { type ReactNode, useId, useMemo, useState } from "react";
import type { DispatchEvent } from "../../api/types";
import { safeExternalHref } from "../../lib/external-href";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText } from "../../theme/shell-classes";
import { dateKey, dayLabel } from "../activity/activity-model";
import { clockWords, exactWords, hoursWords } from "../activity-strip/time-words";
import { ReferenceLink } from "../refs/ReferenceLink";
import type { ActivityUnknown, TimelineMark } from "./activity-contract";
import { roleWords, type TimePart, type TimeTone } from "./detail-words";

export const LINK = `underline ${linkText} ${linkHoverText}`;

export function DetailSection({
  aside,
  children,
  title,
}: {
  readonly aside?: ReactNode;
  readonly children: ReactNode;
  readonly title: string;
}): ReactNode {
  const id = useId();
  return (
    <section aria-labelledby={id} className="mt-8 min-w-0">
      <div className="mb-2 flex flex-wrap items-baseline justify-between gap-x-4">
        <h2 className="text-base font-semibold" id={id}>
          {title}
        </h2>
        {aside === undefined ? null : (
          <span className={`text-xs ${textMutedOnCanvas}`}>{aside}</span>
        )}
      </div>
      {children}
    </section>
  );
}

export function NotKnown({
  unknown,
  what,
}: {
  readonly unknown: ActivityUnknown | null;
  readonly what: string;
}): ReactNode {
  return (
    <p className={`text-sm ${textMutedOnCanvas}`} data-not-known={unknown?.reason ?? "no_reason"}>
      {what} not recorded{unknown === null ? "" : `: ${unknown.detail}`}
    </p>
  );
}

const TONES: Readonly<Record<TimeTone, readonly string[]>> = {
  alert: ["bg-attention", "bg-attention/60"],
  quiet: ["bg-line-strong", "bg-line"],
  wait: ["bg-ink-muted", "bg-ink-muted/60", "bg-ink-muted/35"],
  work: ["bg-progress", "bg-progress/55", "bg-progress/30"],
};

function toneClasses(parts: readonly TimePart[]): string[] {
  const used: Record<TimeTone, number> = { alert: 0, quiet: 0, wait: 0, work: 0 };
  return parts.map((part) => {
    const shades = TONES[part.tone];
    const shade = shades[Math.min(used[part.tone], shades.length - 1)] ?? "bg-line";
    used[part.tone] += 1;
    return shade;
  });
}

export function TimeSplit({ parts }: { readonly parts: readonly TimePart[] }): ReactNode {
  const total = parts.reduce((sum, part) => sum + part.ms, 0);
  if (total === 0) return <p className={`text-sm ${textMutedOnCanvas}`}>No recorded time.</p>;
  const shades = toneClasses(parts);
  return (
    <div className="min-w-0">
      <div aria-hidden="true" className="flex h-4 w-full overflow-hidden rounded-sm">
        {parts.map((part, index) => (
          <span
            className={shades[index]}
            key={part.key}
            style={{ width: `${(part.ms / total) * 100}%` }}
            title={`${part.label}: ${hoursWords(part.ms)}`}
          />
        ))}
      </div>
      <ul className="m-0 mt-2 flex list-none flex-wrap gap-x-5 gap-y-1 p-0 text-sm">
        {parts.map((part, index) => (
          <li className="flex items-center gap-1.5 whitespace-nowrap" key={part.key}>
            <span
              aria-hidden="true"
              className={`inline-block size-2.5 rounded-sm ${shades[index]}`}
            />
            {part.label} <span className="font-semibold tabular-nums">{hoursWords(part.ms)}</span>
          </li>
        ))}
      </ul>
    </div>
  );
}

export type EventFilter = "all" | "comments" | "status" | "questions";

export const EVENT_FILTERS: readonly { readonly label: string; readonly value: EventFilter }[] = [
  { label: "All", value: "all" },
  { label: "Comments by people", value: "comments" },
  { label: "Status changes", value: "status" },
  { label: "Questions", value: "questions" },
];

export interface EventRow {
  readonly at: string;
  readonly filters: ReadonlySet<EventFilter>;
  readonly id: string;
  readonly what: ReactNode;
  readonly who: ReactNode;
}

export function eventFilters(
  kind: string,
  byPerson: boolean,
  changedStatus: boolean
): ReadonlySet<Exclude<EventFilter, "all">> {
  const filters = new Set<Exclude<EventFilter, "all">>();
  if (kind === "comment.created" && byPerson) filters.add("comments");
  if (kind === "issue.created" || kind === "issue.closed" || changedStatus) filters.add("status");
  if (kind.startsWith("ask.")) filters.add("questions");
  return filters;
}

const MOVES: Readonly<Record<string, true>> = {
  "comment.created": true,
  "issue.claimed": true,
  "issue.closed": true,
  "issue.created": true,
  "issue.released": true,
  "issue.unclaimed": true,
};

export function isMovement(event: DispatchEvent): boolean {
  if (event.type === "issue.updated") return event.payload.changed?.includes("status") === true;
  return (
    MOVES[event.type] === true ||
    event.type.startsWith("ask.") ||
    event.type.startsWith("artifact.")
  );
}

function MarkWhat({ mark }: { readonly mark: TimelineMark }): ReactNode {
  if (mark.href?.startsWith("dispatch://") === true) {
    return <ReferenceLink label={mark.label} reference={mark.href} />;
  }
  const href = mark.href === null ? null : safeExternalHref(mark.href);
  return href === null ? (
    mark.label
  ) : (
    <a className={LINK} href={href} rel="noreferrer" target="_blank">
      {mark.label}
    </a>
  );
}

export function markRows(marks: readonly TimelineMark[]): EventRow[] {
  return [...marks]
    .sort((a, b) => Date.parse(b.at) - Date.parse(a.at))
    .map((mark) => {
      return {
        at: mark.at,
        filters: eventFilters(mark.kind, mark.author_kind === "person", false),
        id: mark.id,
        what: <MarkWhat mark={mark} />,
        who:
          mark.author === null
            ? "Someone"
            : mark.author_kind === "agent"
              ? roleWords(mark.author)
              : mark.author,
      };
    });
}

export function EventList({
  chips = true,
  empty,
  more,
  rows,
}: {
  readonly chips?: boolean;
  readonly empty: string;
  readonly more?: { readonly busy: boolean; readonly onMore: () => void } | undefined;
  readonly rows: readonly EventRow[];
}): ReactNode {
  const [filter, setFilter] = useState<EventFilter>("all");
  const shown = useMemo(
    () => (filter === "all" ? rows : rows.filter((row) => row.filters.has(filter))),
    [filter, rows]
  );
  const today = dateKey(new Date().toISOString());
  const days: { key: string; rows: EventRow[] }[] = [];
  for (const row of shown) {
    const key = dateKey(row.at);
    const day = days.at(-1);
    if (day?.key === key) day.rows.push(row);
    else days.push({ key, rows: [row] });
  }
  return (
    <div className="min-w-0">
      {chips ? (
        <ChoiceChips
          choices={EVENT_FILTERS}
          label="Show events"
          onChange={setFilter}
          smallOnPhone
          value={filter}
        />
      ) : null}
      {shown.length === 0 ? (
        <p className={`mt-3 text-sm ${textMutedOnCanvas}`}>
          {more === undefined ? empty : "None in the events loaded so far."}
        </p>
      ) : (
        days.map((day) => (
          <div className="mt-3" key={day.key}>
            <h3 className={`mb-1 text-xs font-semibold ${textMutedOnCanvas}`}>
              {dayLabel(day.key, today)}
            </h3>
            <ol className="m-0 list-none p-0">
              {day.rows.map((row) => (
                <li
                  className="grid grid-cols-[3rem_minmax(0,1fr)] gap-x-3 py-1 text-sm sm:grid-cols-[3rem_8rem_minmax(0,1fr)]"
                  data-event={row.id}
                  key={row.id}
                >
                  <time
                    className={`tabular-nums ${textMutedOnCanvas}`}
                    dateTime={row.at}
                    title={exactWords(row.at)}
                  >
                    {clockWords(row.at)}
                  </time>
                  <span className="min-w-0 break-words font-medium">{row.who}</span>
                  <span className="min-w-0 break-words max-sm:col-start-2">{row.what}</span>
                </li>
              ))}
            </ol>
          </div>
        ))
      )}
      {more === undefined ? null : (
        <button
          className={`mt-3 text-sm ${LINK}`}
          disabled={more.busy}
          onClick={more.onMore}
          type="button"
        >
          {more.busy ? "Loading older events…" : "Show older events"}
        </button>
      )}
    </div>
  );
}
