import { Button } from "@legion/design/ui";
import { skipToken, useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useState } from "react";
import type { z } from "zod";
import {
  card,
  linkText,
  secondaryButtonCompact,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../../../../dispatch/web/src/theme/shell-classes";
import { type Scope, type Selection, selectionParams } from "../../../../shared/contract";
import {
  experimentCollectionSchema,
  experimentItemSchema,
} from "../../../../shared/experiment-api";
import { hours } from "../../../../shared/timeline";
import { readActivityResponse, untilWarm } from "../../api";
import { receiptTime as clock, LoadError, useNow } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { TableScroll } from "../../table-scroll";
import { answerInstant, windowTime } from "./answer-time";
import { RecordPanel, recordHeading } from "./record";
import { sourceAge } from "./source-age";

export type ExperimentItem = z.output<typeof experimentItemSchema>;
type Total = ExperimentItem["total"];
type Split = Pick<Total, "parts" | "parts_unknown" | "parts_may_include">;
type PartName = keyof Split["parts"];
type Tools = Total["tools"];
type Role = ExperimentItem["roles"][number];
type Delivered = ExperimentItem["delivered"];
type Kind = Delivered["pulls"][number]["kind"];
type GradeRun = NonNullable<ExperimentItem["grades"]["measures"][number]["runs"]>[number];
type SourceName = keyof ExperimentItem["sources"];

/** The parts that together make a session's open time, so the bar draws them side by side. */
const barParts: readonly { key: PartName; label: string; fill: string }[] = [
  { key: "work", label: "Work", fill: "bg-primary" },
  { key: "waiting", label: "Waiting", fill: "bg-line-strong" },
  { key: "stalled", label: "Stalled", fill: "bg-dot-warning" },
  { key: "interrupted", label: "Interrupted", fill: "bg-badge-danger" },
  { key: "outside_classifier", label: "Outside its records", fill: "bg-line" },
  { key: "residual_gap", label: "Gaps", fill: "bg-surface-muted" },
  { key: "unknown", label: "Unknown", fill: "bg-dot-unknown" },
];
const count = new Intl.NumberFormat();
const day = new Intl.DateTimeFormat("en-GB", { month: "short", day: "numeric", timeZone: "UTC" });
const dollars = new Intl.NumberFormat("en-US", {
  style: "currency",
  currency: "USD",
  maximumFractionDigits: 0,
});
const cents = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD" });

function usd(value: number) {
  const magnitude = Math.abs(value);
  if (magnitude > 0 && magnitude < 0.01) return "<$0.01";
  return magnitude > 0 && magnitude < 1 ? cents.format(value) : dollars.format(value);
}

const sessionCount = (sessions: number) =>
  `${count.format(sessions)} session${sessions === 1 ? "" : "s"}`;
const mergeCount = (merges: number) => `${count.format(merges)} merge${merges === 1 ? "" : "s"}`;
const countOrUnknown = (value: number | null) => (value === null ? "Unknown" : count.format(value));
const panel = `min-w-0 rounded-lg border ${card} p-4`;
const heading = "mb-3 text-sm font-semibold";
const mergesHeading = "Merges by day";
/** The tool table lists this many classes and sums the rest. */
const tableClasses = 12;
/** A session row shows this many of its classes of tool call, those with the most time. */
const sessionClasses = 3;
const listLimit = 50;
const hourMs = 3_600_000;
const numberCell = "px-2 py-1 text-end tabular-nums";
const between = (from: string, to: string) => `${windowTime(from)} to ${windowTime(to)} UTC`;
const at = (time: string) => clock.format(answerInstant(time));
const sentence = (text: string) => (text.endsWith(".") ? text : `${text}.`);
/**
 * A reason as the server words it: beside a null number it says why the number is unknown, and
 * beside a known one it says what the number may miss.
 */
const why = (reason: string | null, known = false) =>
  reason === null ? [] : [known ? sentence(reason) : sentence(`Unknown: ${reason}`)];

const reasonOf = (entries: Split["parts_unknown"], part: PartName) =>
  entries.find((entry) => entry.part === part)?.reason ?? null;

/** A part of a time split in hours, with why it is null or what its known number may include. */
function partOf(split: Split, part: PartName) {
  const ms = split.parts[part];
  return ms === null
    ? { value: "Unknown", notes: why(reasonOf(split.parts_unknown, part)) }
    : { value: hours(ms), notes: why(reasonOf(split.parts_may_include, part), true) };
}

function unmeasuredNote(unmeasured: number | null, reason: string | null): string[] {
  if (unmeasured === null)
    return [sentence(`Unknown how many sessions are not measured: ${reason}`)];
  if (unmeasured === 0) return [];
  return [`${sessionCount(unmeasured)} not measured. Their work is not counted.`];
}

const byTime = (tools: Tools) =>
  tools.toSorted((a, b) => b.ms - a.ms || (a.class < b.class ? -1 : a.class > b.class ? 1 : 0));

/** A tool list's classes with the most time; an empty list is no call, or unknown with a reason. */
function toolText(tools: Tools, reason: string | null, most: number) {
  if (tools.length === 0) return reason === null ? "No tool call" : "Unknown";
  return byTime(tools)
    .slice(0, most)
    .map((tool) => `${tool.class} ${hours(tool.ms)}`)
    .join(", ");
}

function TimeBar({ split }: { split: Split }) {
  const shares = barParts.flatMap(({ key, label, fill }) => {
    const ms = split.parts[key];
    return ms === null ? [] : [{ key, label, fill, ms }];
  });
  if (shares.length < barParts.length) {
    const unknown = new Map<string, string[]>();
    for (const { key, label } of barParts)
      if (split.parts[key] === null) {
        const reason = reasonOf(split.parts_unknown, key) ?? "";
        unknown.set(reason, [...(unknown.get(reason) ?? []), label]);
      }
    return (
      <Figure
        value={<span className={textMutedOnSurface}>Unknown</span>}
        notes={[...unknown].map(([reason, labels]) =>
          sentence(`${labels.join(", ")} unknown: ${reason}`)
        )}
      />
    );
  }
  const total = shares.reduce((sum, { ms }) => sum + ms, 0);
  if (total === 0) return <span className={textMutedOnSurface}>No time</span>;
  return (
    <div
      className="flex h-2.5 w-full overflow-hidden rounded-sm"
      role="img"
      aria-label={shares
        .filter(({ ms }) => ms > 0)
        .map(({ label, ms }) => `${label} ${hours(ms)}`)
        .join(", ")}
    >
      {shares.map(({ key, fill, ms }) =>
        ms > 0 ? (
          <span key={key} className={fill} style={{ width: `${(100 * ms) / total}%` }} />
        ) : null
      )}
    </div>
  );
}

const sourceLabels: Record<SourceName, string> = {
  sessions: "Sessions",
  calls: "Tool and model calls",
  merges: "Merges",
  grades: "Grades",
  record: recordHeading,
};

const kindLabels: Record<Kind, string> = {
  proof: "Adds a proof",
  proof_change: "Changes a proof",
  other: "Other",
  unknown: "Unknown",
};

function Stat({
  label,
  value,
  detail,
  notes,
}: {
  label: string;
  value: string;
  detail: string;
  notes: readonly string[];
}) {
  return (
    <div>
      <dt className={`text-xs font-medium ${textMutedOnSurface}`}>{label}</dt>
      <dd className="text-2xl font-semibold tabular-nums">{value}</dd>
      <dd className={`text-xs ${textSecondaryOnSurface}`}>{detail}</dd>
      {[...new Set(notes)].map((text) => (
        <dd key={text} className={`text-xs ${textMutedOnSurface}`}>
          {text}
        </dd>
      ))}
    </div>
  );
}

function Notes({ texts }: { texts: readonly string[] }) {
  return [...new Set(texts)].map((text) => (
    <p key={text} className={`mb-3 text-xs ${textMutedOnSurface}`}>
      {text}
    </p>
  ));
}

function Figure({ value, notes = [] }: { value: ReactNode; notes?: readonly string[] }) {
  return (
    <>
      {value}
      {[...new Set(notes)].map((text) => (
        <span key={text} className={`block text-xs font-normal ${textMutedOnSurface}`}>
          {text}
        </span>
      ))}
    </>
  );
}

function ChangedFiles({ paths }: { paths: Delivered["pulls"][number]["changed_paths"] }) {
  return (
    <span className={`col-start-2 col-end-[-1] text-xs wrap-anywhere ${textSecondaryOnSurface}`}>
      {paths.length === 0
        ? "No changed file is listed."
        : paths.map(({ path, reason }) => (
            <span key={path} className="block">
              {path}
              {reason !== null && `: ${reason}`}
            </span>
          ))}
    </span>
  );
}

function RoleRows({ role, timelineHref }: { role: Role; timelineHref: string }) {
  const [open, setOpen] = useState(false);
  const sessionsReason = role.sessions_unknown?.detail ?? null;
  const work = partOf(role, "work");
  const waiting = partOf(role, "waiting");
  return (
    <tbody className="border-t border-line">
      <tr>
        <th scope="row" className="px-2 py-1.5 text-start font-medium capitalize">
          <button
            type="button"
            aria-expanded={open}
            className={linkText}
            onClick={() => setOpen(!open)}
          >
            {role.role}
          </button>
        </th>
        <td className={`${numberCell} ${textSecondaryOnSurface}`}>
          <Figure
            value={countOrUnknown(role.sessions)}
            notes={role.sessions === null ? why(sessionsReason) : []}
          />
        </td>
        <td className={numberCell}>
          <Figure
            value={work.value}
            notes={[...work.notes, ...unmeasuredNote(role.unmeasured, sessionsReason)]}
          />
        </td>
        <td className={`${numberCell} ${textSecondaryOnSurface}`}>
          <Figure value={waiting.value} notes={waiting.notes} />
        </td>
        <td className="px-2 py-1">
          <TimeBar split={role} />
        </td>
        <td className={numberCell}>
          <Figure
            value={role.usd === null ? "Unknown" : usd(role.usd)}
            notes={why(role.usd_unknown, role.usd !== null)}
          />
        </td>
        <td />
      </tr>
      <tr hidden={!open}>
        <td colSpan={7} className={`px-2 pt-1 text-xs ${textMutedOnSurface}`}>
          {role.top_unknown === null ? (
            <>
              Top {sessionCount(role.top.length)} for this role by agent work.{" "}
              <a className={linkText} href={timelineHref}>
                Open experiment Timeline
              </a>
              {" and choose a role and session to see its tool calls."}
            </>
          ) : (
            `The sessions of this role with the most agent work are not known: ${role.top_unknown}.`
          )}
        </td>
      </tr>
      {role.top.map((session) => {
        const sessionWork = partOf(session, "work");
        return (
          <tr key={`${session.host}/${session.session_id}`} hidden={!open}>
            <td colSpan={2} className="px-2 py-1">
              <span className="flex flex-wrap gap-x-2">
                <span className={textMutedOnSurface}>{session.issue_key ?? "No issue"}</span>
                <span className={`font-mono text-xs ${textSecondaryOnSurface}`}>
                  {session.session_id}
                </span>
              </span>
            </td>
            <td className={numberCell}>
              <Figure value={sessionWork.value} notes={sessionWork.notes} />
            </td>
            <td colSpan={2} />
            <td className={`${numberCell} ${textSecondaryOnSurface}`}>
              <Figure
                value={session.usd === null ? "Unknown" : usd(session.usd)}
                notes={why(session.usd_unknown, session.usd !== null)}
              />
            </td>
            <td className={`px-2 py-1 text-xs ${textSecondaryOnSurface}`}>
              <Figure
                value={toolText(session.tools, session.tools_unknown, sessionClasses)}
                notes={why(session.tools_unknown, session.tools.length > 0)}
              />
            </td>
          </tr>
        );
      })}
    </tbody>
  );
}

/**
 * A role's time in `classes`. A class missing from the role's list is 0 ms only while that list is
 * complete; otherwise the role's time is not known.
 */
function roleTime(role: Role, classes: Tools): number | null {
  let ms = 0;
  for (const { class: name } of classes) {
    const own = role.tools.find((tool) => tool.class === name);
    if (own) ms += own.ms;
    else if (role.tools_unknown !== null) return null;
  }
  return ms;
}

function ToolTable({ tools, roles }: { tools: Tools; roles: readonly Role[] }) {
  const sorted = byTime(tools);
  const rest = sorted.slice(tableClasses);
  const rows = [
    ...sorted.slice(0, tableClasses).map((tool) => ({ label: tool.class, classes: [tool] })),
    ...(rest.length === 0 ? [] : [{ label: `${rest.length} other kinds`, classes: rest }]),
  ];
  const incomplete = roles.filter((role) => role.tools_unknown !== null);
  const cell = "px-2 py-1 text-end tabular-nums";
  return (
    <>
      <TableScroll label="Table of tool time by kind of call">
        <table className="w-full min-w-[40rem] text-sm">
          <thead>
            <tr className={`text-xs ${textMutedOnSurface}`}>
              <th className="px-2 py-1 text-start font-medium">Kind of call</th>
              <th className={`${cell} font-medium`}>Hours</th>
              <th className={`${cell} font-medium`}>Calls started</th>
              {roles.map(({ role }) => (
                <th key={role} className={`${cell} font-medium capitalize`}>
                  {role}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {rows.map(({ label, classes }) => (
              <tr key={label} className="border-t border-line">
                <td className="px-2 py-1">{label}</td>
                <td className={`${cell} font-medium`}>
                  {hours(classes.reduce((sum, tool) => sum + tool.ms, 0))}
                </td>
                <td className={`${cell} ${textSecondaryOnSurface}`}>
                  {count.format(classes.reduce((sum, tool) => sum + tool.starts, 0))}
                </td>
                {roles.map((role) => {
                  const ms = roleTime(role, classes);
                  return (
                    <td key={role.role} className={`${cell} ${textSecondaryOnSurface}`}>
                      {ms === null ? "Unknown" : hours(ms)}
                    </td>
                  );
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </TableScroll>
      {incomplete.map(({ role, tools_unknown }) => (
        <p key={role} className={`mt-1 text-xs ${textSecondaryOnSurface}`}>
          {sentence(`The ${role} column misses some calls: ${tools_unknown}`)}
        </p>
      ))}
    </>
  );
}

function OtherSessions({ others }: { others: ExperimentItem["others"] }) {
  if (others.sessions === 0) return null;
  const where = others.hosts.length === 0 ? "" : ` on ${others.hosts.join(" and ")}`;
  const sessions =
    others.sessions === null
      ? `Other sessions${where}, how many unknown,`
      : `${count.format(others.sessions)} other sessions${where}`;
  const reasons = [
    ...(others.sessions === null && others.sessions_unknown !== null
      ? [sentence(`Their count is unknown: ${others.sessions_unknown}`)]
      : why(others.sessions_unknown, true)),
    ...(others.usd === null && others.usd_unknown !== null
      ? [sentence(`Their cost is unknown: ${others.usd_unknown}`)]
      : why(others.usd_unknown, true)),
    ...why(others.tools_unknown, others.tools.length > 0),
  ];
  return (
    <div className="mt-4 rounded-md bg-surface-muted p-3 text-sm">
      <p className="font-medium">
        {sessions}{" "}
        {others.usd === null
          ? "in the window; their cost is unknown"
          : `cost ${usd(others.usd)} in the window`}
      </p>
      {reasons.map((text) => (
        <p key={text} className={`mt-1 text-xs ${textSecondaryOnSurface}`}>
          {text}
        </p>
      ))}
      <p className={`mt-1 text-xs ${textSecondaryOnSurface}`}>
        They are the sessions of the project's other issues on these hosts, each counted once and
        only in time that no issue outside the project shares. Their most tool time:{" "}
        {toolText(others.tools, others.tools_unknown, sessionClasses)}.
      </p>
    </div>
  );
}

function runRepository(run: GradeRun) {
  return run.repo ?? (run.repository_id === null ? "Not given" : `Repository ${run.repository_id}`);
}

function GradeTable({
  runs,
  label,
}: {
  runs: readonly GradeRun[];
  /** The name of the table's box while it scrolls sideways. */
  label: string;
}) {
  const first = runs[0];
  if (first === undefined) return null;
  const firstRepository = runRepository(first);
  const caption = runs.every((run) => runRepository(run) === firstRepository)
    ? firstRepository
    : null;
  return (
    <TableScroll label={label} className="mt-3">
      <table className="w-full min-w-[32rem] text-sm tabular-nums">
        {caption !== null && <caption className="mb-1 text-start font-medium">{caption}</caption>}
        <thead>
          <tr className={`text-xs ${textMutedOnSurface}`}>
            {caption === null && <th className="text-start">Repository</th>}
            <th className="text-start">Commit</th>
            <th className="text-start">Pushed (UTC)</th>
            <th className="text-start">Graded (UTC)</th>
            <th className="text-end">Built functions</th>
            <th className="text-end">Built proofs</th>
            <th className="text-end">Built links</th>
            <th className="text-end">Points</th>
            <th className="ps-3 text-start">Reason</th>
          </tr>
        </thead>
        <tbody>
          {runs.map((run) => {
            const runLabel = run.run_id === null ? "Run not given" : `Run ${run.run_id}`;
            const attemptLabel = run.run_attempt === null ? "" : `, attempt ${run.run_attempt}`;
            const key = JSON.stringify([
              run.repository_id,
              run.repo,
              run.commit,
              run.pushed_at,
              run.graded_at,
              run.run_id,
              run.run_attempt,
            ]);
            return (
              <tr key={key} className="border-t border-line">
                {caption === null && <td>{runRepository(run)}</td>}
                <td className="font-mono text-xs">
                  {run.commit === null ? "Not given" : run.commit.slice(0, 8)}
                  {(run.run_id !== null || run.run_attempt !== null) && (
                    <span className={`block ${textMutedOnSurface}`}>
                      {`${runLabel}${attemptLabel}`}
                    </span>
                  )}
                </td>
                <td>{run.pushed_at === null ? "Not given" : at(run.pushed_at)}</td>
                <td>{run.graded_at === null ? "Not given" : at(run.graded_at)}</td>
                <td className="text-end">{countOrUnknown(run.build_functions)}</td>
                <td className="text-end">{countOrUnknown(run.build_proofs)}</td>
                <td className="text-end">{countOrUnknown(run.build_links)}</td>
                <td className="text-end">{countOrUnknown(run.points)}</td>
                <td className={`ps-3 ${textSecondaryOnSurface}`}>{run.reason}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </TableScroll>
  );
}

function perProofValue(
  value: number | null,
  proofs: number | null,
  format: (value: number) => string
) {
  if (value !== null) return format(value);
  return proofs === 0 ? "No delivered proof" : "Unknown";
}

/** What `delivered.reason` explains: the null counts it stands for, or nothing when all are known. */
function deliveredGap(delivered: Delivered) {
  if (delivered.merges === null) return "Merges unknown";
  const dayUnknown = delivered.days.some(
    (row) => row.merges === null || row.proofs === null || row.proof_changes === null
  );
  return delivered.proofs === null || delivered.proof_changes === null || dayUnknown
    ? "Delivered proofs unknown"
    : null;
}

export function ExperimentPage({
  experiment,
  timelineWindow = experiment.window,
}: {
  experiment: ExperimentItem;
  /** The shell's window, so the Timeline link keeps a rolling window rolling. */
  timelineWindow?: Selection["window"];
}) {
  const { delivered, grades, total, roles, window, per_proof: perProof, cost } = experiment;
  const now = useNow(30_000);
  const ages = (...names: SourceName[]) =>
    names.map((name) => sourceAge(experiment.sources[name], now, sourceLabels[name]));
  // The role drill-down opens the Timeline for this experiment over the shell's window, so a
  // session's row needs no link of its own.
  const timelineHref = `/timeline?${selectionParams({
    scope: { kind: "experiments", ids: [experiment.experiment] },
    window: timelineWindow,
  })}`;
  const work = partOf(total, "work");
  const waiting = total.parts.waiting;
  const divisor = `divided by the window's delivered proofs (${perProof.proofs === null ? "unknown" : count.format(perProof.proofs)})`;
  const noProof = perProof.proofs === 0;
  // The total's session count and unmeasured count are null together, with one reason.
  const unmeasured =
    total.sessions === null
      ? [sentence(`Sessions unknown, and how many are not measured: ${total.sessions_unknown}`)]
      : unmeasuredNote(total.unmeasured, total.sessions_unknown);
  const sessionNotes = [...ages("sessions"), ...unmeasured];
  const callNotes = ages("calls");
  const gap = deliveredGap(delivered);
  const gradeSource = experiment.sources.grades;
  // The grade panel shows `grades.reason` itself, so its source's age does not repeat it.
  const gradeAge = sourceAge(
    gradeSource.reason !== null && gradeSource.reason === grades.reason
      ? { ...gradeSource, reason: null }
      : gradeSource,
    now,
    sourceLabels.grades
  );
  return (
    <main className="@container grid min-w-0 gap-4">
      <section className={panel} aria-label="Summary">
        <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
          Window: {between(window.from, window.to)}
        </p>
        <dl className="grid grid-cols-2 gap-4 @min-[40rem]:grid-cols-3 @min-[64rem]:grid-cols-5">
          <Stat
            label="Delivered proofs"
            value={countOrUnknown(delivered.proofs)}
            detail={
              delivered.merges === null
                ? `Merges unknown; see ${mergesHeading}`
                : delivered.proof_changes === null
                  ? `${mergeCount(delivered.merges)}; delivered proofs unknown, see ${mergesHeading}`
                  : `${mergeCount(delivered.merges)}, ${count.format(delivered.proof_changes)} change a proof`
            }
            notes={[...ages("merges"), ...why(delivered.reason, delivered.proofs !== null)]}
          />
          <Stat
            label="Agent work"
            value={work.value}
            detail={`${total.sessions === null ? "Sessions unknown" : sessionCount(total.sessions)}; ${waiting === null ? "waiting unknown" : `${hours(waiting)} waiting`}`}
            notes={[
              ...sessionNotes,
              ...work.notes,
              ...(waiting === null
                ? [sentence(`Waiting unknown: ${reasonOf(total.parts_unknown, "waiting")}`)]
                : []),
            ]}
          />
          <Stat
            label="Work per delivered proof"
            value={perProofValue(perProof.work_ms, perProof.proofs, hours)}
            detail={`The window's total agent work ${divisor}`}
            notes={[
              ...ages("sessions", "merges"),
              ...unmeasured,
              ...why(perProof.work_ms_reason, noProof),
            ]}
          />
          <Stat
            label="Model cost"
            value={cost.usd === null ? "Unknown" : usd(cost.usd)}
            detail="Model cost of the window"
            notes={[...callNotes, ...why(cost.usd_unknown, cost.usd !== null)]}
          />
          <Stat
            label="Cost per delivered proof"
            value={perProofValue(perProof.usd, perProof.proofs, usd)}
            detail={`The window's model cost ${divisor}`}
            notes={[...ages("calls", "merges"), ...why(perProof.usd_reason, noProof)]}
          />
        </dl>
      </section>

      <section className={panel} aria-labelledby="experiment-roles">
        <h3 id="experiment-roles" className={heading}>
          Where the agents' time goes, by role
        </h3>
        <div className="mb-3 flex flex-wrap gap-x-4 gap-y-1 text-xs">
          {barParts.slice(0, 5).map(({ key, label, fill }) => (
            <span key={key} className="inline-flex items-center gap-1.5">
              <span className={`inline-block size-2.5 rounded-sm ${fill}`} />
              {label}
            </span>
          ))}
        </div>
        <TableScroll label="Agents' time by role">
          <table className="w-full min-w-[48rem] text-sm">
            <thead>
              <tr className={`text-xs ${textMutedOnSurface}`}>
                <td />
                <td colSpan={4} className="px-2 pb-2 align-bottom">
                  {sessionNotes.map((text) => (
                    <p key={text}>{text}</p>
                  ))}
                </td>
                <td colSpan={2} className="px-2 pb-2 align-bottom">
                  {callNotes.map((text) => (
                    <p key={text}>{text}</p>
                  ))}
                </td>
              </tr>
              <tr className={`text-xs ${textMutedOnSurface}`}>
                <th className="px-2 py-1 text-start font-medium">Role</th>
                <th className={`${numberCell} font-medium`}>Sessions</th>
                <th className={`${numberCell} font-medium`}>Work</th>
                <th className={`${numberCell} font-medium`}>Waiting</th>
                <th className="w-1/4 px-2 py-1 text-start font-medium">Time by state</th>
                <th className={`${numberCell} font-medium`}>Cost</th>
                <th className="px-2 py-1 text-start font-medium">Most tool time</th>
              </tr>
            </thead>
            {roles.map((role) => (
              <RoleRows key={role.role} role={role} timelineHref={timelineHref} />
            ))}
          </table>
        </TableScroll>
      </section>

      <section className={panel} aria-labelledby="experiment-tools">
        <h3 id="experiment-tools" className={heading}>
          Tool time by kind of call
        </h3>
        <Notes texts={callNotes} />
        <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
          The hours that tool calls ran in the window, {between(window.from, window.to)}, by the
          telemetry pipeline's kind of call.
        </p>
        {why(total.tools_unknown, total.tools.length > 0).map((text) => (
          <p key={text} className={`mb-3 ${textSecondaryOnSurface}`}>
            {text}
          </p>
        ))}
        {total.tools.length > 0 ? (
          <ToolTable tools={total.tools} roles={roles} />
        ) : (
          total.tools_unknown === null && (
            <p className={textSecondaryOnSurface}>No tool call ran in the window.</p>
          )
        )}
        <OtherSessions others={experiment.others} />
      </section>

      <section className={panel} aria-labelledby="experiment-delivered">
        <h3 id="experiment-delivered" className={heading}>
          {mergesHeading}
        </h3>
        <Notes texts={ages("merges")} />
        {delivered.reason !== null && (
          <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
            {sentence(gap === null ? delivered.reason : `${gap}: ${delivered.reason}`)}
          </p>
        )}
        {delivered.repositories.length > 0 && (
          <p className={`mb-3 text-xs ${textMutedOnSurface}`}>
            {`Read from ${delivered.repositories.join("; ")}.`}
          </p>
        )}
        {delivered.days.length > 0 ? (
          <TableScroll label="Table of merges by day">
            <table className="w-full text-sm tabular-nums">
              <thead>
                <tr className={`text-xs ${textMutedOnSurface}`}>
                  <th className="text-start font-medium">Day (UTC)</th>
                  <th className="text-end font-medium">Merges</th>
                  <th className="text-end font-medium">Delivered proofs</th>
                  <th className="text-end font-medium">Change a proof</th>
                </tr>
              </thead>
              <tbody>
                {delivered.days.map((row) => (
                  <tr key={row.day}>
                    <td>{day.format(answerInstant(row.day))}</td>
                    <td className="text-end">{countOrUnknown(row.merges)}</td>
                    <td className="text-end">{countOrUnknown(row.proofs)}</td>
                    <td className="text-end">{countOrUnknown(row.proof_changes)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </TableScroll>
        ) : (
          delivered.merges !== null && (
            <p className={textSecondaryOnSurface}>{mergeCount(delivered.merges)} in the window.</p>
          )
        )}
        {delivered.pulls.length > 0 && (
          <details className="mt-3">
            <summary className={`cursor-pointer text-sm ${linkText}`}>
              The {count.format(delivered.pulls.length)} merged pull requests
            </summary>
            <ol className="mt-2 grid gap-1 text-sm">
              {delivered.pulls.map((pull) => (
                <li
                  key={`${pull.repo}@${pull.sha}`}
                  className="grid grid-cols-[8rem_minmax(0,1fr)] gap-x-3 @min-[40rem]:grid-cols-[8rem_minmax(0,1fr)_6rem_8rem]"
                >
                  <span className={`text-xs ${textMutedOnSurface}`}>{kindLabels[pull.kind]}</span>
                  <span className="truncate">
                    {pull.number === null ? (
                      <span className={textSecondaryOnSurface}>
                        {pull.repo}: the merge facts give no single pull request number
                      </span>
                    ) : (
                      <a
                        className={linkText}
                        href={`https://github.com/${pull.repo}/pull/${pull.number}`}
                      >
                        {pull.repo}#{pull.number}
                      </a>
                    )}
                  </span>
                  <span className="col-start-2 font-mono text-xs @min-[40rem]:col-start-auto">
                    {pull.sha.slice(0, 8)}
                  </span>
                  <span
                    className={`col-start-2 text-xs @min-[40rem]:col-start-auto ${textMutedOnSurface}`}
                  >
                    {at(pull.merged_at)} UTC
                  </span>
                  <ChangedFiles paths={pull.changed_paths} />
                </li>
              ))}
            </ol>
          </details>
        )}
        {delivered.commits.length > 0 && (
          <section className="mt-4" aria-labelledby="experiment-direct-pushes">
            <h4 id="experiment-direct-pushes" className="mb-1 text-sm font-medium">
              Changes outside a pull request
            </h4>
            <p className={`mb-2 text-xs ${textSecondaryOnSurface}`}>
              Each is a direct push, not a merge: it is in no count, day or per-proof figure.
            </p>
            <ol className="grid gap-1 text-sm">
              {delivered.commits.map((commit) => (
                <li
                  key={`${commit.repo}@${commit.sha}`}
                  className="grid grid-cols-[8rem_minmax(0,1fr)] gap-x-3"
                >
                  <span className={`text-xs ${textMutedOnSurface}`}>{kindLabels[commit.kind]}</span>
                  <span className="truncate">
                    {commit.repo}{" "}
                    <span className="font-mono text-xs">{commit.sha.slice(0, 8)}</span>{" "}
                    <span className={`text-xs ${textMutedOnSurface}`}>
                      {at(commit.committed_at)} UTC
                    </span>
                  </span>
                  <ChangedFiles paths={commit.changed_paths} />
                </li>
              ))}
            </ol>
          </section>
        )}
      </section>

      <RecordPanel
        record={experiment.record}
        source={experiment.sources.record}
        experiment={experiment.experiment}
        now={now}
        className={panel}
        headingClassName={heading}
      />

      <section className={panel} aria-labelledby="experiment-graded">
        <h3 id="experiment-graded" className={heading}>
          Graded output
        </h3>
        <Notes texts={[gradeAge]} />
        {grades.reason !== null && (
          <p className={textSecondaryOnSurface}>{sentence(grades.reason)}</p>
        )}
        {grades.measures.length === 0 && grades.reason === null && (
          <p className={textSecondaryOnSurface}>No grade measure is listed for this window.</p>
        )}
        {grades.measures.map(({ measure, before, runs, reason }) => (
          <div key={measure}>
            <h4 className="mt-3 font-medium">{measure}</h4>
            {reason !== null && <p className={textSecondaryOnSurface}>{sentence(reason)}</p>}
            {before !== null && (
              <>
                <p className={textSecondaryOnSurface}>Baseline</p>
                <GradeTable runs={[before]} label={`${measure}: baseline`} />
              </>
            )}
            {runs !== null && <GradeTable runs={runs} label={`${measure}: graded runs`} />}
          </div>
        ))}
      </section>

      <section
        className={`text-xs ${textSecondaryOnSurface}`}
        aria-label="How these numbers are made"
      >
        <ul className="list-disc ps-4">
          {experiment.notes.map((note) => (
            <li key={note}>{note}</li>
          ))}
        </ul>
      </section>
    </main>
  );
}

const v2 = "/api/v2";

/** The item route of a scope, or null when no `/api/v2` route reads it. */
function itemPath(scope: Scope): string | null {
  if (scope.kind === "label")
    return `${v2}/projects/${encodeURIComponent(scope.project)}/activity/experiments/${encodeURIComponent(scope.label)}`;
  const [id] = scope.kind === "experiments" && scope.ids.length === 1 ? scope.ids : [];
  return id === undefined ? null : `${v2}/activity/experiments/${encodeURIComponent(id)}`;
}

/**
 * The window a `/api/v2` route reads. Those routes take exact bounds and no `hours` (plan decision
 * 7), so a rolling window is the hours up to `now`, and the answer's `window` is the part the
 * server admitted.
 */
function windowQuery(window: Selection["window"], now: number): URLSearchParams {
  if (!("hours" in window)) return new URLSearchParams(window);
  return new URLSearchParams({
    from: new Date(now - window.hours * hourMs).toISOString(),
    to: new Date(now).toISOString(),
  });
}

function ExperimentChooser({
  project,
  listWindow,
  setSelection,
}: Pick<SurfaceProps, "setSelection"> & { project: string; listWindow: Selection["window"] }) {
  const [page, setPage] = useState<{ offset: number; window: Selection["window"] }>({
    offset: 0,
    window: listWindow,
  });
  const query = useQuery({
    queryKey: ["experiment-collection", project, page],
    queryFn: async ({ signal }) => {
      const params = windowQuery(page.window, Date.now());
      params.set("limit", String(listLimit));
      params.set("offset", String(page.offset));
      const path = `${v2}/projects/${encodeURIComponent(project)}/activity/experiments`;
      return readActivityResponse(
        await untilWarm(`${path}?${params}`, { signal }),
        experimentCollectionSchema,
        "The server returned an invalid experiment list.",
        signal
      );
    },
    retry: false,
  });
  if (!query.data)
    return query.error ? (
      <LoadError error={query.error} reload={() => query.refetch()} />
    ) : (
      <p role="status" className="loading">
        Loading experiments…
      </p>
    );
  const { items, total, total_unknown: totalUnknown, limit, offset, window: answered } = query.data;
  const lastStart = total === null ? null : Math.max(0, Math.floor((total - 1) / limit) * limit);
  const more = total === null ? items.length === limit : offset + limit < total;
  const back = Math.max(0, offset - limit);
  const move = (to: number) => setPage({ offset: to, window: answered });
  return (
    <section className={`@container ${panel}`} aria-labelledby="experiment-choose">
      <h3 id="experiment-choose" className={heading}>
        Choose an experiment
      </h3>
      <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
        Experiments of the {project} project with sessions from{" "}
        {between(answered.from, answered.to)}
      </p>
      {totalUnknown !== null && (
        <p className={`mb-3 ${textSecondaryOnSurface}`}>
          {sentence(`How many experiments the list holds is unknown: ${totalUnknown.detail}`)}
        </p>
      )}
      {items.length === 0 ? (
        <p className={textSecondaryOnSurface}>
          {total === 0
            ? "No experiment has sessions in this window."
            : total === null
              ? "This page lists no experiment."
              : `This page starts past the end of the list, which now holds ${count.format(total)} experiments.`}
        </p>
      ) : (
        <ul className="grid gap-1">
          {items.map((item) => (
            <li key={item.label} className="flex items-center gap-3">
              {item.experiment === null ? (
                <span className={textSecondaryOnSurface}>
                  {item.label}: this label names no experiment ID, so it cannot be opened.
                </span>
              ) : (
                <button
                  type="button"
                  className={secondaryButtonCompact}
                  onClick={() =>
                    setSelection({
                      scope: { kind: "label", project, label: item.label },
                      window: answered,
                    })
                  }
                >
                  {item.label}
                </button>
              )}
              <span className={`text-sm tabular-nums ${textSecondaryOnSurface}`}>
                {item.sessions === null
                  ? sentence(`Sessions unknown: ${item.sessions_unknown}`)
                  : sessionCount(item.sessions)}
              </span>
            </li>
          ))}
        </ul>
      )}
      {(offset > 0 || items.length > 0) && (
        <div className="mt-3 flex flex-wrap items-center gap-3 text-sm">
          <button
            type="button"
            className={secondaryButtonCompact}
            disabled={offset === 0}
            onClick={() => move(lastStart === null ? back : Math.min(lastStart, back))}
          >
            Previous
          </button>
          {items.length > 0 && (
            <span className={`tabular-nums ${textSecondaryOnSurface}`}>
              {count.format(offset + 1)}–{count.format(offset + items.length)}
              {total === null ? "" : ` of ${count.format(total)}`}
            </span>
          )}
          <button
            type="button"
            className={secondaryButtonCompact}
            disabled={!more}
            onClick={() => move(offset + limit)}
          >
            Next
          </button>
        </div>
      )}
    </section>
  );
}
/** Leaves a project or issue-tree scope for all projects, with the same window. */
function AllProjects({
  selection,
  setSelection,
}: Pick<SurfaceProps, "selection" | "setSelection">) {
  return (
    <Button
      variant="secondary-compact"
      onClick={() => setSelection({ ...selection, scope: { kind: "all" } })}
    >
      Switch to all projects
    </Button>
  );
}

/** The page for a scope that names no single experiment and no project. */
function ChooseScope({
  selection,
  setSelection,
}: Pick<SurfaceProps, "selection" | "setSelection">) {
  const { scope, window } = selection;
  return (
    <section className={panel} aria-labelledby="experiment-choose">
      <h3 id="experiment-choose" className={heading}>
        Choose an experiment
      </h3>
      {scope.kind === "experiments" ? (
        <>
          <p className={`mb-3 ${textSecondaryOnSurface}`}>
            The page reads one experiment at a time. Choose one of the {scope.ids.length}.
          </p>
          <ul className="grid gap-1">
            {scope.ids.map((id) => (
              <li key={id}>
                <button
                  type="button"
                  className={secondaryButtonCompact}
                  onClick={() =>
                    setSelection({ scope: { kind: "experiments", ids: [id] }, window })
                  }
                >
                  {id}
                </button>
              </li>
            ))}
          </ul>
        </>
      ) : (
        <>
          <p className={`mb-3 ${textSecondaryOnSurface}`}>
            The list of experiments is read for one project. Choose One project in the scope, or
            Experiments to open one experiment by its ID.
          </p>
          {scope.kind === "roots" && (
            <AllProjects selection={selection} setSelection={setSelection} />
          )}
        </>
      )}
    </section>
  );
}

function ExperimentSurface({ selection, setSelection, onWindowRead }: SurfaceProps) {
  const path = itemPath(selection.scope);
  const query = useQuery({
    queryKey: ["experiment", selection],
    queryFn:
      path === null
        ? skipToken
        : async ({ signal }) =>
            readActivityResponse(
              await untilWarm(`${path}?${windowQuery(selection.window, Date.now())}`, { signal }),
              experimentItemSchema,
              "The server returned an invalid experiment.",
              signal
            ),
    retry: false,
  });
  const windowRead = query.data?.window;
  useEffect(() => {
    if (windowRead) onWindowRead({ selection, window: windowRead });
  }, [windowRead, onWindowRead, selection]);
  if (selection.scope.kind === "project")
    return (
      <>
        <div className="mb-3">
          <AllProjects selection={selection} setSelection={setSelection} />
        </div>
        <ExperimentChooser
          key={JSON.stringify([selection.scope.project, selection.window])}
          project={selection.scope.project}
          listWindow={selection.window}
          setSelection={setSelection}
        />
      </>
    );
  if (path === null) return <ChooseScope selection={selection} setSelection={setSelection} />;
  if (!query.data)
    return (
      <main>
        {query.error ? (
          <LoadError error={query.error} reload={() => query.refetch()} />
        ) : (
          <p role="status" className="loading">
            Loading the experiment…
          </p>
        )}
      </main>
    );
  return <ExperimentPage experiment={query.data} timelineWindow={selection.window} />;
}

const surface: SurfaceDescriptor = {
  path: "/experiment",
  label: "Experiment",
  order: 5,
  Component: ExperimentSurface,
};
export default surface;
