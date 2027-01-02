import { Button, Popover, PopoverPopup, PopoverTrigger } from "@legion/design/ui";
import { skipToken, useQuery, useQueryClient } from "@tanstack/react-query";
import { Fragment, type ReactNode, useId } from "react";
import { type Checkin, checkinSchema } from "../../../../server/surfaces/overview/checkin/contract";
import { type Overview, overviewSchema } from "../../../../server/surfaces/overview/contract";
import { laggingHost } from "../../../../server/surfaces/overview/figures";
import { pullCreditCoverageReason } from "../../../../server/surfaces/pulls/contract";
import {
  type Coverage,
  type Receipt,
  type Selection,
  selectionParams,
} from "../../../../shared/contract";
import { unverifiedSessionMembershipReason } from "../../../../shared/session-membership";
import { isStaleGeneration, readActivity, readActivityResponse, untilWarm } from "../../api";
import { LoadError } from "../../receipt";
import { formatCount, Period } from "./layout";
import { formatUtc } from "./present";

export type OverviewFact = {
  id: string;
  name: readonly [one: string, many: string];
  label: string;
  value: number | null;
  pending?: boolean;
  partial?: boolean;
  gaps: readonly string[];
  detail?: ReactNode;
};

const shown = (fact: OverviewFact) => {
  const [one, many] = fact.name;
  if (fact.pending) return `… ${many}`;
  if (fact.value === null) return `${many} ?`;
  return `${formatCount(fact.value)}${fact.partial ? "+" : ""} ${fact.value === 1 ? one : many}`;
};

function Count({ fact }: { fact: OverviewFact }) {
  const state = fact.pending
    ? "pending"
    : fact.value === null
      ? "unknown"
      : fact.partial
        ? "partial"
        : "complete";
  const text = shown(fact);
  return (
    <span className="whitespace-nowrap tabular-nums" data-fact={fact.id} data-fact-state={state}>
      {fact.detail === undefined ? (
        text
      ) : (
        <Popover>
          <PopoverTrigger render={<Button variant="link">{text}</Button>} />
          <PopoverPopup align="start" className="grid w-[min(22rem,calc(100vw-1.5rem))] gap-2 p-3">
            {fact.detail}
          </PopoverPopup>
        </Popover>
      )}
    </span>
  );
}

function gapItems(facts: readonly OverviewFact[]) {
  const holders = new Map<string, string[]>();
  for (const fact of facts)
    for (const gap of new Set(fact.gaps)) holders.set(gap, [...(holders.get(gap) ?? []), fact.id]);
  const items: { ids: string[]; texts: string[] }[] = [];
  for (const [text, ids] of holders) {
    const same = items.find((item) => item.ids.join(" ") === ids.join(" "));
    if (same) same.texts.push(text);
    else items.push({ ids, texts: [text] });
  }
  return items;
}

const lineGroups: readonly (readonly string[])[] = [
  ["issues", "finished"],
  ["openPulls", "merged"],
  ["sessions"],
];

export function OverviewFacts({
  facts,
  window,
}: {
  facts: readonly OverviewFact[];
  window?: { from: string; to: string } | undefined;
}) {
  const byId = new Map(facts.map((fact) => [fact.id, fact]));
  const groups = lineGroups
    .map((ids) => ids.flatMap((id) => byId.get(id) ?? []))
    .filter((group) => group.length > 0);
  const items = gapItems(facts);
  const labelOf = new Map(facts.map((fact) => [fact.id, fact.label]));
  const missing = items.length > 0 || window !== undefined;
  return (
    <p className="text-sm leading-7" data-counts-line="">
      {groups.map((group, index) => (
        <Fragment key={group[0]?.id}>
          {index > 0 && (
            <>
              {" "}
              <span aria-hidden="true">·</span>{" "}
            </>
          )}
          {group.map((fact, at) => (
            <Fragment key={fact.id}>
              {at > 0 && ", "}
              <Count fact={fact} />
            </Fragment>
          ))}
        </Fragment>
      ))}
      {missing && " "}
      {missing && (
        <Popover>
          <PopoverTrigger
            render={
              <Button variant="secondary-small" aria-label="What the counts miss">
                ?
              </Button>
            }
          />
          <PopoverPopup align="end" className="w-[min(22rem,calc(100vw-1.5rem))] p-3">
            <ul className="grid gap-1 text-xs wrap-anywhere" data-gaps="">
              {window !== undefined && (
                <li data-gap="window">
                  <span className="font-medium">finished, merged:</span> <Period {...window} />
                </li>
              )}
              {items.map(({ ids, texts }) => (
                <li key={`${ids.join(" ")}:${texts[0]}`} data-gap={ids.join(" ")}>
                  <span className="font-medium">
                    {ids.map((id) => labelOf.get(id)).join(", ")}:
                  </span>{" "}
                  {texts.join("; ")}
                </li>
              ))}
            </ul>
          </PopoverPopup>
        </Popover>
      )}
    </p>
  );
}

const overviewPath = "/api/overview";
const checkinPath = "/api/overview/checkin";

const counts = {
  issues: { name: ["issue", "issues"], label: "issues" },
  finished: { name: ["finished today", "finished today"], label: "finished" },
  openPulls: {
    name: ["open pull request", "open pull requests"],
    label: "open pull requests",
  },
  merged: { name: ["merged today", "merged today"], label: "merged" },
  sessions: { name: ["agent at work", "agents at work"], label: "agents at work" },
  production: { name: ["in production", "in production"], label: "in production" },
} as const satisfies Record<string, { name: readonly [string, string]; label: string }>;
type CountId = keyof typeof counts;
const order: readonly CountId[] = [
  "issues",
  "finished",
  "openPulls",
  "merged",
  "sessions",
  "production",
];

const notKnown = "not known";

const plain = new Map<string, string>([
  [pullCreditCoverageReason, "some merge credits may be missing"],
  [unverifiedSessionMembershipReason, "which sessions belong here is not known"],
  ["the store could not verify the current deployments", "current deploys not known"],
  ["The count can miss sessions on hosts whose agent records are not complete.", ""],
  ["The read model has no session periods for the data it shows.", "no session data yet"],
]);
const rewrites: readonly [RegExp, string][] = [
  [/^(\S+): agent records read through (.+)\.$/, "host $1 read to $2"],
  [/^(\S+): no agent records read\.$/, "host $1 not read"],
  [
    /^([\d,]+) pull requests linked to the selection have no known state at .*$/,
    "$1 of unknown state",
  ],
];

function short(sentence: string) {
  const known = plain.get(sentence);
  if (known !== undefined) return known;
  const rewrite = rewrites.find(([pattern]) => pattern.test(sentence));
  return rewrite ? sentence.replace(...rewrite) : sentence;
}

function claimGaps(claim: Coverage) {
  if (claim.state === "complete") return [];
  if (claim.detail === null) return [notKnown];
  const whole = plain.get(claim.detail);
  if (whole !== undefined) return [whole];
  return claim.detail
    .split(/(?<=\.)\s+(?=\S)/)
    .map(short)
    .filter((gap) => gap !== "");
}

function claimed(
  id: CountId,
  claim: Coverage,
  value: number | null | undefined,
  more: readonly string[] = [],
  detail?: ReactNode
): OverviewFact {
  const base = { id, name: counts[id].name, label: counts[id].label };
  if (claim.state === "unknown" || value === null || value === undefined)
    return { ...base, value: null, gaps: claimGaps({ ...claim, state: "unknown" }) };
  const gaps = [...new Set([...claimGaps(claim), ...more])];
  const partial = claim.state === "partial" || gaps.length > 0;
  return {
    ...base,
    value,
    partial,
    gaps: partial && gaps.length === 0 ? ["may be more"] : gaps,
    ...(detail === undefined ? {} : { detail }),
  };
}

function FinishedIssues({ rows, more }: { rows: Checkin["doneByIssue"]; more: number }) {
  const done = rows?.rows.filter((row) => row.done === true) ?? [];
  return (
    <>
      {done.length > 0 && (
        <ul className="grid gap-1" data-finished-issues="">
          {done.map((row) => (
            <li key={row.key}>
              <a className="text-link" href={row.href} data-source-link="">
                {row.key}
                {row.title && ` ${row.title}`}
              </a>
            </li>
          ))}
        </ul>
      )}
      {more > 0 && <p className="text-xs text-text-muted">and {formatCount(more)} more</p>}
    </>
  );
}

function finishedFact(checkin: Checkin): OverviewFact {
  const finished = checkin.counts?.finished ?? null;
  const rows = checkin.doneByIssue;
  const listed = rows?.rows.filter((row) => row.done === true).length ?? 0;
  const cut = rows !== null && rows.total > rows.rows.length;
  const more = cut && finished !== null ? Math.max(0, finished - listed) : 0;
  const detail =
    finished !== null && listed + more > 0 ? <FinishedIssues rows={rows} more={more} /> : undefined;
  return claimed("finished", checkin.claims.finished, finished, [], detail);
}

function productionFact(checkin: Checkin): OverviewFact {
  const count = checkin.production?.notKnown ?? 0;
  const unplaced =
    count > 0 ? [`${formatCount(count)} ${count === 1 ? "merge" : "merges"} not placed`] : [];
  return claimed(
    "production",
    checkin.claims.production,
    checkin.production?.inProduction,
    unplaced
  );
}

function openPullsFact(checkin: Checkin): OverviewFact {
  const unknown = checkin.pullCounts?.unknown ?? 0;
  const gap = unknown > 0 ? [`${formatCount(unknown)} of unknown state`] : [];
  return claimed("openPulls", checkin.claims.openPulls, checkin.pullCounts?.open, gap);
}

function hostGaps(claim: Coverage, checkin: Checkin | undefined) {
  const said = claim.state === "partial" ? (claim.detail ?? "") : "";
  return (checkin?.coverage ?? [])
    .filter(laggingHost)
    .filter(({ host }) => !said.includes(`${host}:`))
    .map(({ host, through }) =>
      through === null ? `host ${host} not read` : `host ${host} read to ${formatUtc(through)}`
    );
}

type Read<T> = { data: T | undefined; error: Error | null };

export function overviewFacts(overview: Read<Overview>, checkin: Read<Checkin>): OverviewFact[] {
  const waiting = (id: CountId, failed: boolean): OverviewFact => ({
    id,
    name: counts[id].name,
    label: counts[id].label,
    value: null,
    pending: !failed,
    gaps: [],
  });
  const page = overview.data;
  if (!page) return order.map((id) => waiting(id, overview.error !== null));
  const done = checkin.data;
  const pending = (id: CountId) => waiting(id, checkin.error !== null);
  const facts: Record<CountId, OverviewFact> = {
    issues: claimed("issues", page.claims.issues, page.activity.issues),
    finished: done ? finishedFact(done) : pending("finished"),
    openPulls: done ? openPullsFact(done) : pending("openPulls"),
    merged: done
      ? claimed("merged", done.claims.merged, done.pullCounts?.merged)
      : pending("merged"),
    sessions: claimed(
      "sessions",
      page.claims.sessions,
      page.activity.linkedSessions,
      hostGaps(page.claims.sessions, done)
    ),
    production: done ? productionFact(done) : pending("production"),
  };
  return order.map((id) => facts[id]);
}

const dayMs = 86_400_000;

function forWindow(facts: readonly OverviewFact[], window: Receipt["window"] | undefined) {
  if (window === undefined || Date.parse(window.to) - Date.parse(window.from) === dayMs)
    return { facts, window: undefined };
  return {
    facts: facts.map((fact) =>
      fact.id === "finished" || fact.id === "merged"
        ? { ...fact, name: [fact.label, fact.label] as const }
        : fact
    ),
    window,
  };
}

async function readCheckin(receipt: Receipt, observedAt: string | null, signal: AbortSignal) {
  const params = selectionParams(receipt);
  params.set("since", receipt.window.from);
  params.set("generation", receipt.generation);
  if (observedAt !== null) params.set("observedAt", observedAt);
  const response = await untilWarm(`${checkinPath}?${params}`, { signal });
  return readActivityResponse(
    response,
    checkinSchema,
    "The server returned an invalid check-in response.",
    signal
  );
}

export function OverviewCounts({
  selection,
  observedAt,
}: {
  selection: Selection;
  observedAt: string | null;
}) {
  const heading = useId();
  const client = useQueryClient();
  const overviewKey = [overviewPath, selection, observedAt] as const;
  const overview = useQuery({
    queryKey: overviewKey,
    queryFn: ({ signal }) =>
      readActivity(
        overviewPath,
        overviewSchema,
        selection,
        signal,
        observedAt === null ? {} : { observedAt }
      ),
    retry: false,
  });
  const receipt = overview.data?.receipt;
  const checkin = useQuery({
    queryKey: [checkinPath, receipt?.generation, receipt?.scope, receipt?.window, observedAt],
    queryFn: receipt ? ({ signal }) => readCheckin(receipt, observedAt, signal) : skipToken,
    retry: false,
  });
  const line = forWindow(overviewFacts(overview, checkin), receipt?.window);
  const error = overview.error ?? checkin.error;
  function retry() {
    if (overview.error || isStaleGeneration(checkin.error))
      void client.resetQueries({ queryKey: overviewKey, exact: true });
    else void checkin.refetch();
  }
  const state = error ? "failed" : receipt && checkin.data ? "ready" : "loading";
  return (
    <section
      className="overview mb-6 grid gap-2"
      aria-labelledby={heading}
      aria-busy={state === "loading" || undefined}
      data-overview-facts={state}
    >
      <h2 id={heading} className="sr-only">
        Counts
      </h2>
      <OverviewFacts facts={line.facts} window={line.window} />
      {error && <LoadError error={error} reload={retry} />}
    </section>
  );
}
