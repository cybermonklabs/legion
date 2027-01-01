/**
 * The milestones of an issue, written outside Activity by someone who read the issue's records,
 * and kept as a JSON file on a Dispatch issue. The rows read its latest version when they read the
 * issue. Where the file is is configuration, `ISSUE:name`, never part of the code.
 */
import { z } from "zod";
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

export type MilestonesNote = z.infer<typeof milestonesIn>;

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

/** Reads the latest version of the milestone file for `root`; a file not read is unknown. */
export async function readNotes(
  root: string,
  dispatch: DispatchGet,
  source: NoteSource | null,
  origin?: string
): Promise<{
  milestones: { note: MilestonesNote; source: Ref } | null;
  unknowns: { what: string; reason: string }[];
}> {
  const what = "Milestones traced by hand";
  if (source === null)
    return { milestones: null, unknowns: [{ what, reason: "No milestone file is set up." }] };
  const slug = source.slug.replaceAll("{key}", root.toLowerCase());
  const base = `/api/v1/issues/${encodeURIComponent(source.issue)}/artifacts/${encodeURIComponent(slug)}`;
  try {
    const meta = z
      .object({ versions: z.array(z.object({ number: z.number() })) })
      .parse(await dispatch(base));
    const latest = Math.max(...meta.versions.map((version) => version.number));
    if (!Number.isFinite(latest)) throw new Error("the file has no version");
    const note = milestonesIn.parse(await dispatch(`${base}/versions/${latest}`));
    return {
      milestones: {
        note,
        source: {
          label: `${source.issue} ${slug} v${latest}`,
          href: dispatchLink(origin, source.issue, "artifact", slug),
        },
      },
      unknowns: [],
    };
  } catch (error) {
    const message = error instanceof Error ? error.message.split("\n")[0] : String(error);
    return {
      milestones: null,
      unknowns: [{ what, reason: `Dispatch did not return ${slug}: ${message}` }],
    };
  }
}

/** A milestone file's milestones, each with its own start and done records. */
export type MilestoneNotes = {
  asOf: string;
  source: Ref;
  items: {
    id: string;
    name: string;
    status: string;
    startedAt: string | null;
    doneAt: string | null;
    ref: Ref | null;
  }[];
};
/** The milestones in the history's order, each with its own start and done records. */
export function milestonesOf(
  read: { note: MilestonesNote; source: Ref },
  origin?: string
): MilestoneNotes {
  const { note, source } = read;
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
    })),
  };
}
