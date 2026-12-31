import type {
  History,
  HistoryMark,
  HistoryRow,
  HistoryState,
  WaitState,
} from "../../../../shared/history";

/**
 * The word for each state, beside its colour everywhere it is drawn. An open question is not
 * called a wait on its owner: the records cannot tell whether it held the work up.
 */
export function stateWord(state: HistoryState): string {
  switch (state) {
    case "person":
      return "Question open";
    case "unknown":
      return "Not known";
    case "queue":
      return "In the merge queue";
    case "approved":
      return "Approved, not merged";
    case "review":
      return "Waits for review";
    case "ci":
      return "Checks running";
    case "failed":
      return "Check failed, waiting for a fix";
    case "draft":
      return "Draft";
    case "work":
      return "Work recorded";
    case "idle":
      return "Nothing recorded";
  }
}

/** What each state means, in one line, for the legend and the detail panel. */
export function stateMeaning(state: HistoryState, workHours: number): string {
  switch (state) {
    case "person":
      return "A question or approval request was open. The records do not say whether it held the work up.";
    case "unknown":
      return "A record could not be read, so the page cannot say what it waited on.";
    case "queue":
      return "A pull request was in GitHub's merge queue.";
    case "approved":
      return "A pull request was approved, nothing was pushed since, and it was not merged or in the merge queue yet. Other work may have gone on.";
    case "review":
      return "A pull request was ready and had no approval yet.";
    case "ci":
      return "GitHub's checks (CI) were running on a pull request's latest push.";
    case "failed":
      return "A check on a ready pull request's latest push had failed and nothing newer was pushed: it waited for a fix.";
    case "draft":
      return "A pull request was a draft: its author had not asked for review.";
    case "work":
      return `An agent or a person wrote to the issue or its pull requests in the ${workHours} hours before.`;
    case "idle":
      return `No write that this page reads was recorded on the issue or its pull requests for ${workHours} hours or more.`;
  }
}

/** A wait in a line of the longest waits: "waiting for review". */
export function waitingWords(state: Exclude<WaitState, "unknown">, who: string | null): string {
  switch (state) {
    case "person":
      return who ? `question open, to ${who}` : "question open";
    case "queue":
      return "in the merge queue";
    case "approved":
      return "approved, not merged";
    case "review":
      return "waiting for review";
    case "ci":
      return "checks running";
    case "failed":
      return "check failed, waiting for a fix";
    case "draft":
      return "draft, not ready for review";
  }
}

/**
 * The kind of record that marks a milestone done, from its link: "pull request owner/repo#12",
 * "release v1.2", "a comment on KEY-1", "a question or approval request on KEY-1".
 */
export function doneByWords(href: string): string {
  const github = /^https:\/\/github\.com\/([\w.-]+\/[\w.-]+)\/(pull|releases\/tag)\/([^/?#]+)/.exec(
    href
  );
  if (github)
    return github[2] === "pull"
      ? `pull request ${github[1]}#${github[3]}`
      : `release ${decodeURIComponent(github[3] as string)}`;
  const dispatch =
    /\/issues\/([A-Z][A-Z0-9]*-\d+)(?:\/(comments|asks|artifacts)\/[^/?#]+)?\/?$/.exec(href);
  if (!dispatch) return "the linked record";
  const key = dispatch[1] as string;
  switch (dispatch[2]) {
    case "comments":
      return `a comment on ${key}`;
    case "asks":
      return `a question or approval request on ${key}`;
    case "artifacts":
      return `a document on ${key}`;
    default:
      return `the issue ${key}`;
  }
}

/**
 * Each linked pull request that could not be read, with the reason (GitHub's words, or that the
 * link names no pull request GitHub can be asked for), from the unknowns: for the lines that count
 * them, so the reason stands beside the count. At most `limit` are named.
 */
export function unreadPullWords(history: Pick<History, "unknowns">, limit = 3): string {
  const items = history.unknowns.flatMap((item) => {
    const pull = /^Pull request (.+)$/.exec(item.what);
    if (!pull) return [];
    const why = /^GitHub did not return it \((.*)\); its time shows as not known\.$/.exec(
      item.reason
    );
    if (why) return [`GitHub did not return ${pull[1]}: ${why[1]}`];
    const unaskable =
      /^Not read: (the link does not name a pull request GitHub can be asked for)\.$/.exec(
        item.reason
      );
    return unaskable ? [`${pull[1]} was not read: ${unaskable[1]}`] : [];
  });
  if (items.length === 0) return "see Not shown";
  const named = items.slice(0, limit).join("; ");
  return items.length > limit ? `${named}; ${items.length - limit} more under Not shown` : named;
}

/** A long subject cut to `limit` characters at a word, with an ellipsis. */
export function shortened(text: string, limit = 120): string {
  const flat = text.replace(/\s+/g, " ").trim();
  if (flat.length <= limit) return flat;
  const cut = flat.slice(0, limit);
  return `${cut.slice(0, Math.max(cut.lastIndexOf(" "), limit / 2)).trimEnd()}…`;
}

export const markWord: Record<HistoryMark["kind"], string> = {
  spec: "Spec version",
  plan: "Plan version",
  approved: "Approved",
  changes: "Changes asked",
  status: "Status changed",
  merged: "Merged",
  unmerged: "Closed without merge",
  comment: "Comment by a person",
};

const hour = 3_600_000;
const day = 24 * hour;

/** A length of time in a few words: days from two days up, else hours, else minutes. */
export function lengthWords(ms: number): string {
  if (ms >= 2 * day) return `${Math.round(ms / day)} days`;
  if (ms >= 2 * hour) return `${Math.round(ms / hour)} hours`;
  if (ms >= hour) return "1 hour";
  const minutes = Math.max(1, Math.round(ms / 60_000));
  return `${minutes} ${minutes === 1 ? "minute" : "minutes"}`;
}

const dayFormat = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  timeZone: "UTC",
});
const timeFormat = new Intl.DateTimeFormat("en-GB", {
  day: "numeric",
  month: "short",
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
  hourCycle: "h23",
});

export const dayLabel = (iso: string | number) => dayFormat.format(new Date(iso));
export const timeLabel = (iso: string | number) => `${timeFormat.format(new Date(iso))} UTC`;

/** Day ticks for an axis from `from` to `to`: about one per `width / 90` px, on whole days. */
export function axisTicks(from: number, to: number, count: number): number[] {
  const span = Math.max(1, to - from);
  const step = Math.max(1, Math.ceil(span / day / Math.max(1, count))) * day;
  const first = Math.ceil(from / day) * day;
  const ticks: number[] = [];
  for (let at = first; at <= to; at += step) ticks.push(at);
  return ticks;
}

/**
 * The rows to draw: each row whose parents are all open. `open` holds the keys of the rows whose
 * children show.
 */
export function visibleRows(rows: readonly HistoryRow[], open: ReadonlySet<string>): HistoryRow[] {
  const shown = new Set<string>();
  const visible: HistoryRow[] = [];
  for (const row of rows) {
    if (row.depth === 0 || (row.parent !== null && shown.has(row.parent) && open.has(row.parent))) {
      shown.add(row.key);
      visible.push(row);
    }
  }
  return visible;
}

/**
 * A session id short enough for a list: its start and its end. A session id is a UUIDv7, whose
 * first characters are its start time, so two sessions started in the same minute share them.
 */
export function sessionShort(id: string): string {
  return id.length > 14 ? `${id.slice(0, 8)}…${id.slice(-4)}` : id;
}

/** A part of the agent sessions lane in words: "2 agent sessions wrote, 5 Jan 10:00 UTC to now". */
export function presenceWords(count: number, from: string, to: string, readAt: string): string {
  const end = Date.parse(to) >= Date.parse(readAt) ? "now" : timeLabel(to);
  return `${count} agent ${count === 1 ? "session" : "sessions"} wrote, ${timeLabel(from)} to ${end}`;
}
