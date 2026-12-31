/**
 * The milestone history of an issue, written outside this page by someone who read the issue's
 * records, and kept as two JSON files on a Dispatch issue: the causes of the delay, and the
 * milestones with the dates promised for them. The page reads the latest version of each when it
 * reads the issue. Where the files are is configuration, `ISSUE:name`, never part of the code.
 */
import { z } from "zod";
import type { History } from "../../../shared/history";
import { dispatchLink } from "../overview/checkin/links";
import type { Ref } from "./partition";

/** Reads one Dispatch API path and returns its JSON. */
type DispatchGet = (path: string) => Promise<unknown>;

/** The issue that holds a file and the file's name; `{key}` stands for the issue key in lower case. */
export type NoteSource = { issue: string; slug: string };

/** `ISSUE-1:name-{key}-json` as a source, or null when the value is missing or not of that form. */
export function noteSource(value: string | undefined): NoteSource | null {
  const match = /^([A-Z][A-Z0-9]*-\d+):([\w.{}-]+)$/.exec(value ?? "");
  return match ? { issue: match[1] as string, slug: match[2] as string } : null;
}

const linkIn = z.object({ label: z.string(), url: z.string() });
const causesIn = z.object({
  issue: z.string(),
  as_of: z.string(),
  first_due: z.string(),
  first_due_basis: z.string(),
  first_due_ref: linkIn,
  overdue_hours: z.number(),
  lead: z.string(),
  notes: z.array(z.string()).default([]),
  periods: z.array(
    z.object({
      cause: z.string(),
      title: z.string(),
      from: z.string(),
      to: z.string(),
      hours: z.number(),
      text: z.string(),
      refs: z.array(linkIn),
    })
  ),
});
const promiseIn = z.object({
  milestone_id: z.string(),
  said_at: z.string(),
  promised_for: z.string(),
  kind: z.string(),
  outcome: z.string(),
  late_hours: z.number().nullable(),
  met_at: z.string().nullable(),
  quote: z.string(),
  ref: z.string(),
  scope: z.string().optional(),
});
const milestonesIn = z.object({
  issue: z.string(),
  as_of: z.string(),
  milestones: z.array(
    z.object({
      id: z.string(),
      name: z.string(),
      status: z.string(),
      started_at: z.string(),
      /** The record that started it: a pull request, comment or ask, or the issue itself. */
      started_ref: z.string().nullable().optional(),
      done_at: z.string().nullable(),
      ref: z.string().nullable().optional(),
    })
  ),
  promises: z.array(promiseIn),
});

/** A measurement of the agents' working hours, one entry per issue key. */
const hoursIn = z.record(
  z.string(),
  z.object({
    as_of: z.string(),
    unit: z.string(),
    totals: z.object({ agent_hours: z.number(), shared_hours: z.number(), tied_share: z.number() }),
    overdue_periods: z.array(
      z.object({ title: z.string(), share_of_time_with_an_agent_working: z.number() })
    ),
  })
);

export type CausesNote = z.infer<typeof causesIn>;
export type MilestonesNote = z.infer<typeof milestonesIn>;
export type HoursNote = z.infer<typeof hoursIn>[string];
/** The files as read, each with the link to the file it came from. */
export type Notes = {
  causes: { note: CausesNote; source: Ref } | null;
  milestones: { note: MilestonesNote; source: Ref } | null;
  hours: { note: HoursNote; source: Ref } | null;
  unknowns: { what: string; reason: string }[];
};

const iso = (value: string) => new Date(Date.parse(value)).toISOString();

/** A `dispatch://KEY/kind/id` link as a link to the Dispatch web page; other links stay. */
export function noteLink(url: string, origin?: string): string {
  const match = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)(?:\/(comment|ask|artifact)\/([^/?#]+))?$/.exec(
    url
  );
  if (!match) return url;
  const kind = match[2] as "comment" | "ask" | "artifact" | undefined;
  return dispatchLink(origin, match[1] as string, kind, match[3]);
}

/** Reads the latest version of each configured file for `root`; a file not read is unknown. */
export async function readNotes(
  root: string,
  dispatch: DispatchGet,
  sources: {
    causes: NoteSource | null;
    milestones: NoteSource | null;
    hours?: NoteSource | null;
  },
  origin?: string
): Promise<Notes> {
  // Each file's unknown, kept in the files' order whichever read ends first.
  const unknowns: (Notes["unknowns"][number] | null)[] = [null, null, null];
  const read = async <T>(
    slot: number,
    what: string,
    source: NoteSource | null,
    schema: z.ZodType<T>
  ): Promise<{ note: T; source: Ref } | null> => {
    if (source === null) {
      unknowns[slot] = {
        what,
        reason:
          slot === 2
            ? "Not read: no measurement of agent hours is set up for this page."
            : "No milestone history is set up for this page.",
      };
      return null;
    }
    const slug = source.slug.replaceAll("{key}", root.toLowerCase());
    const base = `/api/v1/issues/${encodeURIComponent(source.issue)}/artifacts/${encodeURIComponent(slug)}`;
    try {
      const meta = z
        .object({ versions: z.array(z.object({ number: z.number() })) })
        .parse(await dispatch(base));
      const latest = Math.max(...meta.versions.map((version) => version.number));
      if (!Number.isFinite(latest)) throw new Error("the file has no version");
      const note = schema.parse(await dispatch(`${base}/versions/${latest}`));
      return {
        note,
        source: {
          label: `${source.issue} ${slug} v${latest}`,
          href: dispatchLink(origin, source.issue, "artifact", slug),
        },
      };
    } catch (error) {
      const message = error instanceof Error ? error.message.split("\n")[0] : String(error);
      unknowns[slot] = { what, reason: `Dispatch did not return ${slug}: ${message}` };
      return null;
    }
  };
  const [causes, milestones, allHours] = await Promise.all([
    read(0, "Why it is late (milestone history)", sources.causes, causesIn),
    read(1, "Milestones and promised dates", sources.milestones, milestonesIn),
    read(2, "Agent working hours", sources.hours ?? null, hoursIn),
  ]);
  const own = allHours?.note[root];
  if (allHours && !own)
    unknowns[2] = {
      what: "Agent working hours",
      reason: `Not read: ${allHours.source.label} has no measurement of ${root}.`,
    };
  const hours = allHours && own ? { note: own, source: allHours.source } : null;
  return { causes, milestones, hours, unknowns: unknowns.filter((item) => item !== null) };
}

/** A count of hours with thousands separated: 1234.4 reads "1,234". */
const wholeHours = (hours: number) => Math.round(hours).toLocaleString("en-US");
const percent = (share: number) => `${Math.round(share * 1000) / 10}%`;

/** The line on the agents' working hours, its unit and its source. */
export function hoursOf(read: NonNullable<Notes["hours"]>): NonNullable<History["hours"]> {
  const { note, source } = read;
  const periods = note.overdue_periods.map((period) =>
    percent(period.share_of_time_with_an_agent_working)
  );
  return {
    line: [
      `Agents worked ${wholeHours(note.totals.agent_hours)} hours on this issue, and ${wholeHours(note.totals.shared_hours)} more in sessions that also worked on other issues.`,
      periods.length > 0
        ? `At least one agent was working during ${periods.join(", ")} of the ${periods.length === 1 ? "period" : `${periods.length} periods`} past a promised date.`
        : null,
      `${percent(note.totals.tied_share)} of the hours can be tied to a milestone.`,
    ]
      .filter((part) => part !== null)
      .join(" "),
    unit: note.unit,
    asOf: iso(note.as_of),
    source,
  };
}

const days = (hours: number) => {
  const value = Math.round((hours / 24) * 10) / 10;
  return value % 1 === 0 ? String(value) : value.toFixed(1);
};

/**
 * The page's causes: the history's own lead, and one sentence that splits the time past the first
 * date by cause, largest first. Periods of one cause add up, and their titles join with "and".
 */
export function causesOf(
  read: NonNullable<Notes["causes"]>,
  origin?: string
): NonNullable<History["causes"]> {
  const { note, source } = read;
  const link = (item: { label: string; url: string }) => ({
    label: item.label,
    href: noteLink(item.url, origin),
  });
  const groups = new Map<string, { hours: number; titles: string[] }>();
  for (const period of note.periods) {
    const group = groups.get(period.cause) ?? { hours: 0, titles: [] };
    group.hours += period.hours;
    if (!group.titles.includes(period.title)) group.titles.push(period.title);
    groups.set(period.cause, group);
  }
  const parts = [...groups.values()]
    .sort((a, b) => b.hours - a.hours)
    .map(
      (group) =>
        `${days(group.hours)} on ${group.titles.map((title) => title.charAt(0).toLowerCase() + title.slice(1)).join(" and ")}`
    );
  return {
    asOf: iso(note.as_of),
    source,
    lead: note.lead,
    sentence: `${days(note.overdue_hours)} days past the first date given for the whole issue: ${parts.join(", ")}.`,
    firstDue: iso(note.first_due),
    firstDueBasis: note.first_due_basis,
    firstDueRef: link(note.first_due_ref),
    overdueHours: note.overdue_hours,
    periods: note.periods.map((period) => ({
      cause: period.cause,
      title: period.title,
      from: iso(period.from),
      to: iso(period.to),
      hours: period.hours,
      text: period.text,
      refs: period.refs.map(link),
    })),
  };
}

/** The milestones with their promised dates; a date for the whole issue is listed apart. */
export function milestonesOf(
  read: NonNullable<Notes["milestones"]>,
  origin?: string
): NonNullable<History["milestones"]> {
  const { note, source } = read;
  const promise = (item: MilestonesNote["promises"][number]) => ({
    milestone: item.milestone_id,
    saidAt: iso(item.said_at),
    promisedFor: iso(item.promised_for),
    kind: item.kind,
    outcome: item.outcome,
    lateHours: item.late_hours,
    metAt: item.met_at === null ? null : iso(item.met_at),
    quote: item.quote,
    ref: { label: "The promise", href: noteLink(item.ref, origin) },
  });
  const whole = (item: MilestonesNote["promises"][number]) =>
    item.scope === "whole" || item.milestone_id === "whole";
  const byDate = (a: { promisedFor: string }, b: { promisedFor: string }) =>
    Date.parse(a.promisedFor) - Date.parse(b.promisedFor);
  // A milestone starts at its own start record. A start record that is the issue itself (its
  // creation) counts only for the plan's first milestone, which the issue was opened for: a later
  // one has no start of its own on record, so it shows no days rather than the issue's whole age.
  const issueItself = (ref: string | null | undefined) =>
    typeof ref === "string" && /^dispatch:\/\/[A-Z][A-Z0-9]*-\d+$/.test(ref);
  return {
    asOf: iso(note.as_of),
    source,
    items: note.milestones.map((item, index) => ({
      id: item.id,
      name: item.name,
      status: item.status,
      startedAt: index > 0 && issueItself(item.started_ref) ? null : iso(item.started_at),
      doneAt: item.done_at === null ? null : iso(item.done_at),
      ref: item.ref ? { label: item.name, href: noteLink(item.ref, origin) } : null,
      promises: note.promises
        .filter((other) => other.milestone_id === item.id && !whole(other))
        .map(promise)
        .sort(byDate),
    })),
    whole: note.promises.filter(whole).map(promise).sort(byDate),
  };
}
