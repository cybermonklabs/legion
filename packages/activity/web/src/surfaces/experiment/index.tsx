import { QueryObserver, queryOptions, skipToken, useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useState } from "react";
import {
  card,
  linkText,
  secondaryButtonCompact,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../../../../dispatch/web/src/theme/shell-classes";
import {
  type ChangedPathsReason,
  type Experiment,
  experimentListSchema,
  experimentSchema,
  type MergeKind,
  toolCostCoverageSource,
  toolDayCutLimit,
  toolDaySource,
} from "../../../../server/surfaces/experiment/contract";
import {
  type Coverage,
  replicaStatusUnavailable,
  type Selection,
  selectionParams,
  sessionCutCoverageSources,
} from "../../../../shared/contract";
import {
  answerWindowAttribute,
  answerWindowKey,
  contentWindowAttribute,
  experimentChooserId,
  experimentRolesId,
  loadingClass,
  type ReadRole,
  windowKey,
} from "../../../../shared/page-markers";
import { hours, type TimeParts } from "../../../../shared/timeline";
import { activityAddress } from "../../address";
import { readActivity, readActivityResponse, untilWarm } from "../../api";
import { receiptTime as clock } from "../../data-age";
import { readTag, usePageReadRole } from "../../query-client";
import { CoverageNotice, LoadError, ReplicaStatusNotice, useNow } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { TableScroll } from "../../table-scroll";
import { previousWindow, useReadAhead, WindowPending } from "../../window-change";
import { experimentFirstRead, experimentListLimit } from "./first-read";
import { RecordPanel, recordHeading } from "./record";
import { sourceAge } from "./source-age";

const parts: readonly { key: keyof TimeParts; label: string; fill: string }[] = [
  { key: "work", label: "Work", fill: "bg-primary" },
  { key: "waiting", label: "Waiting", fill: "bg-line-strong" },
  { key: "stalled", label: "Stalled", fill: "bg-dot-warning" },
  { key: "interrupted", label: "Interrupted", fill: "bg-badge-danger" },
  { key: "outsideClassifier", label: "Outside its records", fill: "bg-line" },
  { key: "residualGap", label: "Gaps", fill: "bg-surface-muted" },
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
const panel = `min-w-0 rounded-lg border ${card} p-4`;
const heading = "mb-3 text-sm font-semibold";
const mergesHeading = "Merges by day";
/** The tool table lists this many classes and sums the rest. */
const tableClasses = 12;
const listLimit = experimentListLimit;
const numberCell = "px-2 py-1 text-end tabular-nums";
const windowClock = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  fractionalSecondDigits: 3,
  timeZone: "UTC",
});
const windowTime = (bound: string) => {
  const at = new Date(bound);
  return (at.getTime() % 60_000 === 0 ? clock : windowClock).format(at);
};
const between = (from: string, to: string) => `${windowTime(from)} to ${windowTime(to)} UTC`;
const sentence = (text: string) => (text.endsWith(".") ? text : `${text}.`);
const why = (reason: string | null | undefined, known = false) =>
  reason
    ? [
        sentence(
          known ? `${reason.charAt(0).toUpperCase()}${reason.slice(1)}` : `Unknown: ${reason}`
        ),
      ]
    : [];
const measuredThrough = (through: string | null | undefined) =>
  through ? [`Measured through ${clock.format(new Date(through))} UTC.`] : [];

function perProofValue(
  value: number | null,
  proofs: number | null,
  format: (value: number) => string
) {
  if (value !== null) return format(value);
  return proofs === 0 ? "No delivered proof" : "Unknown";
}

function timeOf(value: TimeParts | null, key: keyof TimeParts) {
  return value === null ? null : value[key];
}

function TimeBar({ value }: { value: TimeParts | null }) {
  if (value === null) return <span className={textMutedOnSurface}>Unknown</span>;
  const total = parts.reduce((sum, { key }) => sum + value[key], 0);
  if (total === 0) return <span className={textMutedOnSurface}>No time</span>;
  return (
    <div
      className="flex h-2.5 w-full overflow-hidden rounded-sm"
      role="img"
      aria-label={parts
        .filter(({ key }) => value[key] > 0)
        .map(({ key, label }) => `${label} ${hours(value[key])}`)
        .join(", ")}
    >
      {parts.map(({ key, fill }) =>
        value[key] > 0 ? (
          <span key={key} className={fill} style={{ width: `${(100 * value[key]) / total}%` }} />
        ) : null
      )}
    </div>
  );
}

const sourceLabels: Record<keyof Experiment["sources"], string> = {
  sessions: "Sessions",
  calls: "Tool and model calls",
  merges: "Merges",
  grades: "Grades",
  record: recordHeading,
};
const kindLabels: Record<MergeKind, string> = {
  proof: "Adds a proof",
  proofChange: "Changes a proof",
  other: "Other",
  unknown: "Unknown",
};

const pathsReason: Record<ChangedPathsReason, string> = {
  attribution: "The facts do not identify the pull request for this merge.",
  comparison_unavailable: "The collector could not compare the changed files.",
  count: "The collector could not count placeholders in a proof file or declaration.",
  declarations: "The file observations contain no declaration evidence.",
  files: "The collector could not verify that the file list is complete.",
  fit: "The compared file information is inconsistent.",
  name: "The collector could not read a proof declaration’s name.",
  no_proof_paths: "The comparison found no changed proof paths to list.",
  saved: "A fresh declaration comparison is needed to verify the changed files.",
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
      {notes.map((text) => (
        <dd key={text} className={`text-xs ${textMutedOnSurface}`}>
          {text}
        </dd>
      ))}
    </div>
  );
}

function Notes({ texts }: { texts: readonly string[] }) {
  return texts.map((text) => (
    <p key={text} className={`mb-3 text-xs ${textMutedOnSurface}`}>
      {text}
    </p>
  ));
}

function Figure({
  value,
  reason,
  notes = [],
}: {
  value: ReactNode;
  reason: string | null | undefined;
  notes?: readonly string[];
}) {
  return (
    <>
      {value}
      {[...why(reason, true), ...notes].map((text) => (
        <span key={text} className={`block text-xs font-normal ${textMutedOnSurface}`}>
          {text}
        </span>
      ))}
    </>
  );
}

function ChangedFiles({
  revision,
}: {
  revision: Experiment["delivered"]["pulls"][number] | Experiment["delivered"]["commits"][number];
}) {
  if (revision.changedPaths === null)
    return (
      <span
        className={`col-start-2 col-end-[-1] text-xs wrap-anywhere ${textSecondaryOnSurface}`}
        data-changed-paths-reason={revision.changedPathsReason}
      >
        {pathsReason[revision.changedPathsReason]}
      </span>
    );
  return (
    <span className={`col-start-2 col-end-[-1] text-xs wrap-anywhere ${textSecondaryOnSurface}`}>
      {revision.changedPaths.map(({ path, reason }) => (
        <span key={path} className="block">
          {path}
          {reason !== null && `: ${reason}`}
        </span>
      ))}
    </span>
  );
}

function Audit({ repositoryId, runKey }: { repositoryId: number; runKey: string }) {
  return (
    <span className={`text-xs ${textMutedOnSurface}`}>
      repository {repositoryId} · run {runKey}
    </span>
  );
}

function timelineHref(issueKey: string, window: Selection["window"]) {
  return `/timeline?${selectionParams({ scope: { kind: "roots", roots: [issueKey] }, window })}`;
}

function unmeasuredWorkNote(sessions: number | null): string | null {
  if (sessions === null)
    return "Sessions not measured: unknown for this data set, so some work may not be counted.";
  if (sessions === 0) return null;
  return `${sessionCount(sessions)} not measured. Their work is not counted.`;
}

function RoleRows({
  role,
  timelineWindow,
  toolLimit,
}: {
  role: Experiment["roles"][number];
  timelineWindow: Selection["window"];
  toolLimit: string | null;
}) {
  const [open, setOpen] = useState(false);
  const cutoff = role.parts === null ? [] : measuredThrough(role.workMeasuredThrough);
  const missingWork = role.parts === null ? role.workMsReason : null;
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
        <td className={`${numberCell} ${textSecondaryOnSurface}`}>{count.format(role.sessions)}</td>
        <td className={numberCell}>
          <Figure
            value={role.parts ? hours(role.parts.work) : "Unknown"}
            reason={role.workMsReason}
            notes={[...why(unmeasuredWorkNote(role.unmeasured), true), ...cutoff]}
          />
        </td>
        <td className={`${numberCell} ${textSecondaryOnSurface}`}>
          <Figure
            value={role.parts ? hours(role.parts.waiting) : "Unknown"}
            reason={missingWork}
            notes={cutoff}
          />
        </td>
        <td className="px-2 py-1">
          <Figure value={<TimeBar value={role.parts} />} reason={missingWork} notes={cutoff} />
        </td>
        <td className={numberCell}>
          <Figure
            value={role.usd === null ? "Unknown" : usd(role.usd)}
            reason={role.usdReason}
            notes={role.usd === null || toolLimit === null ? [] : [toolLimit]}
          />
        </td>
        <td />
      </tr>
      <tr hidden={!open}>
        <td colSpan={7} className={`px-2 pt-1 text-xs ${textMutedOnSurface}`}>
          The {role.top.length} sessions of this role with the most agent work. Open an issue in the
          Timeline, then a session, to see its tool calls.
        </td>
      </tr>
      {role.top.map((session) => (
        <tr key={`${session.host}/${session.sessionId}`} hidden={!open}>
          <td colSpan={2} className="px-2 py-1">
            <span className="flex flex-wrap gap-x-2">
              {session.issueKey ? (
                <a className={linkText} href={timelineHref(session.issueKey, timelineWindow)}>
                  {session.issueKey}
                </a>
              ) : (
                <span className={textMutedOnSurface}>No issue</span>
              )}
              <span className={textSecondaryOnSurface}>
                {session.title ?? <span className="font-mono text-xs">{session.sessionId}</span>}
              </span>
            </span>
          </td>
          <td className={numberCell}>
            <Figure
              value={session.workMs === null ? "Unknown" : hours(session.workMs)}
              reason={session.workMsReason}
              notes={session.workMs === null ? [] : measuredThrough(session.workMeasuredThrough)}
            />
          </td>
          <td colSpan={2} />
          <td className={`${numberCell} ${textSecondaryOnSurface}`}>
            <Figure
              value={session.usd === null ? "Unknown" : usd(session.usd)}
              reason={session.usdReason}
              notes={session.usd === null || toolLimit === null ? [] : [toolLimit]}
            />
          </td>
          <td className={`px-2 py-1 text-xs ${textSecondaryOnSurface}`}>
            {session.tools.map((tool) => `${tool.class} ${hours(tool.ms)}`).join(", ")}
            {session.tools.length > 0 && toolLimit !== null && (
              <span className="block">{toolLimit}</span>
            )}
          </td>
        </tr>
      ))}
    </tbody>
  );
}

function ToolTable({
  tools,
  roles,
}: {
  tools: Extract<Experiment["tools"], { state: "costed" }>;
  roles: readonly string[];
}) {
  const shown = tools.classes.slice(0, tableClasses);
  const rest = tools.classes.slice(tableClasses);
  const restRow =
    rest.length === 0
      ? null
      : {
          class: `${rest.length} other kinds`,
          ms: rest.reduce((sum, row) => sum + row.ms, 0),
          calls: rest.reduce((sum, row) => sum + row.calls, 0),
          byRole: Object.fromEntries(
            roles.map((role) => [role, rest.reduce((sum, row) => sum + (row.byRole[role] ?? 0), 0)])
          ),
        };
  const cell = "px-2 py-1 text-end tabular-nums";
  return (
    <TableScroll label="Table of tool time by kind of call">
      <table className="w-full min-w-[40rem] text-sm">
        <thead>
          <tr className={`text-xs ${textMutedOnSurface}`}>
            <th className="px-2 py-1 text-start font-medium">Kind of call</th>
            <th className={`${cell} font-medium`}>Hours</th>
            <th className={`${cell} font-medium`}>Calls</th>
            {roles.map((role) => (
              <th key={role} className={`${cell} font-medium capitalize`}>
                {role}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {[...shown, ...(restRow ? [restRow] : [])].map((row) => (
            <tr key={row.class} className="border-t border-line">
              <td className="px-2 py-1">{row.class}</td>
              <td className={`${cell} font-medium`}>{hours(row.ms)}</td>
              <td className={`${cell} ${textSecondaryOnSurface}`}>{count.format(row.calls)}</td>
              {roles.map((role) => (
                <td key={role} className={`${cell} ${textSecondaryOnSurface}`}>
                  {row.byRole[role] ? hours(row.byRole[role]) : ""}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </TableScroll>
  );
}

type LegacyGrade = Experiment["graded"]["repositories"][number]["grades"][number];
type GradeMeasure = NonNullable<Experiment["graded"]["measures"]>[number];
type GradeRun = NonNullable<GradeMeasure["runs"]>[number];

function gradeRepository(grade: LegacyGrade | GradeRun) {
  if (!("repo" in grade)) return "Unknown";
  return (
    grade.repo ?? (grade.repositoryId === null ? "Unknown" : `Repository ${grade.repositoryId}`)
  );
}

function GradeTable({
  grades,
  repo,
  label,
}: {
  grades: readonly (LegacyGrade | GradeRun)[];
  repo?: string;
  /** The name of the table's box while it scrolls sideways. */
  label: string;
}) {
  const first = grades[0];
  if (first === undefined) return null;
  const firstRepository = gradeRepository(first);
  const caption =
    repo ??
    (grades.every((grade) => gradeRepository(grade) === firstRepository) ? firstRepository : null);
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
          {grades.map((grade) => {
            const run = "runId" in grade ? grade : null;
            const runId = run?.runId ?? null;
            const runAttempt = run?.runAttempt ?? null;
            const runLabel = runId === null ? "Run unknown" : `Run ${runId}`;
            const attemptLabel = runAttempt === null ? "" : `, attempt ${runAttempt}`;
            const key = JSON.stringify([
              run?.repositoryId,
              run?.repo,
              grade.commit,
              grade.pushedAt,
              grade.gradedAt,
              runId,
              runAttempt,
            ]);
            return (
              <tr key={key} className="border-t border-line">
                {caption === null && <td>{gradeRepository(grade)}</td>}
                <td className="font-mono text-xs">
                  {grade.commit === null ? "Unknown" : grade.commit.slice(0, 8)}
                  {(runId !== null || runAttempt !== null) && (
                    <span className={`block ${textMutedOnSurface}`}>
                      {`${runLabel}${attemptLabel}`}
                    </span>
                  )}
                </td>
                <td>
                  {grade.pushedAt === null ? "Unknown" : clock.format(new Date(grade.pushedAt))}
                </td>
                <td>
                  {grade.gradedAt === null ? "Unknown" : clock.format(new Date(grade.gradedAt))}
                </td>
                <td className="text-end">
                  {grade.functions === null ? "Unknown" : count.format(grade.functions)}
                </td>
                <td className="text-end">
                  {grade.proofs === null ? "Unknown" : count.format(grade.proofs)}
                </td>
                <td className="text-end">
                  {grade.links === null ? "Unknown" : count.format(grade.links)}
                </td>
                <td className="text-end">
                  {grade.points === null ? "Unknown" : count.format(grade.points)}
                </td>
                <td className={`ps-3 ${textSecondaryOnSurface}`}>{grade.reason}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </TableScroll>
  );
}

const noGradeRuns = "No graded runs were pushed in this window.";

function SessionCoverage({ coverage }: { coverage: readonly Coverage[] }) {
  if (coverage.length === 0) return null;
  return (
    <ul className="mt-3 grid gap-1 text-sm" aria-label="Session coverage">
      {coverage.map(({ source, host, detail }) => (
        <li key={JSON.stringify([source, host, detail])}>{detail ?? source}</li>
      ))}
    </ul>
  );
}

/**
 * One read of the chosen experiments. While a window change reads `pendingWindow`, the page shows
 * the old window's answer under its pending status. `readFor` is the window the answer was read
 * for, which a caller that holds an answer of its own, such as a test, need not supply.
 */
export function ExperimentPage({
  experiment,
  pendingWindow,
}: {
  experiment: Experiment & { readFor?: string };
  pendingWindow?: Selection["window"];
}) {
  const { delivered, graded, record, total, roles, receipt, perProof, cost, tools } = experiment;
  const gradeMeasures = graded.measures;
  const scopedGrades = graded.scoped === true;
  const gradeSource = experiment.sources.grades;
  const gradeAgeSource =
    gradeMeasures === undefined
      ? { ...gradeSource, reason: gradeSource.reason === graded.reason ? null : gradeSource.reason }
      : {
          ...gradeSource,
          publishedAt:
            gradeSource.publishedAt === undefined
              ? gradeSource.observedAt
              : gradeSource.publishedAt,
          reason: gradeSource.refreshReason ?? null,
        };
  const sessionCoverage = receipt.coverage.filter(({ source }) =>
    sessionCutCoverageSources.includes(source)
  );
  const gradeCoverage = receipt.coverage.filter(({ source }) => source === "events.graded_runs");
  const gradeUnavailable = gradeCoverage.some(
    ({ state, detail }) => state === "unknown" && detail === replicaStatusUnavailable
  );
  const toolCoverage = receipt.coverage.find(({ source }) => source === toolDaySource);
  const toolHold = receipt.coverage.find(({ source }) => source === toolCostCoverageSource)?.detail;
  const toolReplicaCoverage = receipt.coverage.filter(({ source }) =>
    [
      "events.tool_call_days",
      "transcripts.loads",
      "transcripts.load_starts",
      "transcripts.resets",
      "transcripts.usage",
    ].includes(source)
  );
  const toolLimit = toolCoverage ? toolDayCutLimit : null;
  const confirmedSessions =
    total.sessions === 0 && sessionCoverage.some(({ state }) => state === "unknown")
      ? "Session count unknown"
      : sessionCoverage.length > 0
        ? `${count.format(total.sessions)} confirmed sessions`
        : sessionCount(total.sessions);
  const waiting = timeOf(total.parts, "waiting");
  const work = timeOf(total.parts, "work");
  const now = useNow(30_000);
  const ages = (...names: (keyof Experiment["sources"])[]) =>
    names.flatMap((name) => {
      const source = name === "grades" ? gradeAgeSource : experiment.sources[name];
      const text = sourceAge(source, receipt.ageLimitSeconds, now, sourceLabels[name]);
      return text === null ? [] : [text];
    });
  const divisor = `divided by the window's delivered proofs (${perProof.proofs === null ? "unknown" : count.format(perProof.proofs)})`;
  const unmeasured = why(unmeasuredWorkNote(total.unmeasured), true);
  const noProof = perProof.proofs === 0;
  const sessionNotes = [...ages("sessions"), ...unmeasured];
  const callNotes = [
    ...ages("calls"),
    ...why(toolHold === (tools.state === "costed" ? null : tools.reason) ? null : toolHold, true),
  ];
  const costReason =
    cost !== null ? cost.usdReason : tools.state === "costed" ? null : tools.reason;
  const workCutoff = work === null ? [] : measuredThrough(total.workMeasuredThrough);
  const inert = pendingWindow !== undefined;
  return (
    <main
      className="@container grid min-w-0 gap-4"
      aria-busy={pendingWindow ? true : undefined}
      {...{
        [contentWindowAttribute]: experiment.readFor,
        [answerWindowAttribute]: answerWindowKey(receipt.window),
      }}
    >
      {pendingWindow && <WindowPending window={pendingWindow} />}
      <div inert={inert}>
        <CoverageNotice receipt={receipt} />
      </div>
      <section className={panel} aria-label="Summary" inert={inert}>
        <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
          Window: {between(receipt.window.from, receipt.window.to)}
        </p>
        <dl className="grid grid-cols-2 gap-4 @min-[40rem]:grid-cols-3 @min-[64rem]:grid-cols-5">
          <Stat
            label="Delivered proofs"
            value={delivered.proofs === null ? "Unknown" : count.format(delivered.proofs)}
            detail={
              delivered.merges === null
                ? `Merges unknown; see ${mergesHeading}`
                : delivered.proofChanges === null
                  ? `${mergeCount(delivered.merges)}; delivered proofs unknown, see ${mergesHeading}`
                  : `${mergeCount(delivered.merges)}, ${count.format(delivered.proofChanges)} change a proof`
            }
            notes={[...ages("merges"), ...why(delivered.reason, delivered.proofs !== null)]}
          />
          <Stat
            label="Agent work"
            value={work === null ? "Unknown" : hours(work)}
            detail={`${confirmedSessions}; ${waiting === null ? "waiting unknown" : `${hours(waiting)} waiting`}`}
            notes={[
              ...ages("sessions"),
              ...unmeasured,
              ...why(total.workMsReason, work !== null),
              ...workCutoff,
            ]}
          />
          <Stat
            label="Work per delivered proof"
            value={perProofValue(perProof.workMs, perProof.proofs, hours)}
            detail={`The window's total agent work ${divisor}`}
            notes={[
              ...ages("sessions", "merges"),
              ...unmeasured,
              ...why(perProof.workMsReason, noProof),
              ...(perProof.workMs === null ? [] : workCutoff),
            ]}
          />
          <Stat
            label="Model cost"
            value={cost?.usd == null ? "Unknown" : usd(cost.usd)}
            detail="Model cost of the window"
            notes={[
              ...ages("calls"),
              ...why(costReason, cost?.usd != null),
              ...why(
                toolLimit === null ? null : `Cost coverage uses tool records. ${toolLimit}`,
                true
              ),
            ]}
          />
          <Stat
            label="Cost per delivered proof"
            value={perProofValue(perProof.usd, perProof.proofs, usd)}
            detail={`The window's model cost ${divisor}`}
            notes={[
              ...ages("calls", "merges"),
              ...why(perProof.usdReason, noProof),
              ...why(perProof.usd === null ? null : toolLimit, true),
            ]}
          />
        </dl>
        <ReplicaStatusNotice coverage={receipt.coverage} />
        <SessionCoverage coverage={sessionCoverage} />
      </section>

      <section className={panel} aria-labelledby={experimentRolesId} inert={inert}>
        <h3 id={experimentRolesId} className={heading}>
          Where the agents' time goes, by role
        </h3>
        <div className="mb-3 flex flex-wrap gap-x-4 gap-y-1 text-xs">
          {parts.slice(0, 5).map(({ key, label, fill }) => (
            <span key={key} className="inline-flex items-center gap-1.5">
              <span className={`inline-block size-2.5 rounded-sm ${fill}`} />
              {label}
            </span>
          ))}
        </div>
        <TableScroll label="Agents' time by role">
          <table className="w-full min-w-[48rem] text-sm">
            <thead>
              {sessionNotes.length + callNotes.length > 0 && (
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
              )}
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
              <RoleRows
                key={role.role}
                role={role}
                timelineWindow={receipt.window}
                toolLimit={toolLimit}
              />
            ))}
          </table>
        </TableScroll>
      </section>

      <section className={panel} aria-labelledby="experiment-tools" inert={inert}>
        <h3 id="experiment-tools" className={heading}>
          Tool time by kind of call
        </h3>
        <Notes texts={callNotes} />
        <ReplicaStatusNotice coverage={toolReplicaCoverage} />
        {toolCoverage && (
          <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
            {toolCoverage.source}. {toolLimit}
          </p>
        )}
        {tools.state === "costed" ? (
          <>
            <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
              The hours that tool calls ran in the window, {between(tools.from, tools.through)}, by
              the telemetry pipeline's kind of call.
            </p>
            <ToolTable tools={tools} roles={roles.map((role) => role.role)} />
            {experiment.others && experiment.others.sessions > 0 && (
              <div className={`mt-4 rounded-md bg-surface-muted p-3 text-sm`}>
                <p className="font-medium">
                  {count.format(experiment.others.sessions)} other sessions on{" "}
                  {experiment.others.hosts.join(" and ")}{" "}
                  {experiment.others.usd === null
                    ? "in the window; their cost is unknown"
                    : `cost ${usd(experiment.others.usd)} in the window`}
                </p>
                {why(experiment.others.usdReason, experiment.others.usd !== null).map((text) => (
                  <p key={text} className={`mt-1 text-xs ${textSecondaryOnSurface}`}>
                    {text}
                  </p>
                ))}
                <p className={`mt-1 text-xs ${textSecondaryOnSurface}`}>
                  They belong to no experiment, for example a controller and its helpers, which work
                  outside an experiment's workspace. Every experiment on these hosts shares them.
                  Their most tool time:{" "}
                  {experiment.others.tools
                    .map((tool) => `${tool.class} ${hours(tool.ms)}`)
                    .join(", ")}
                  . {toolLimit}
                </p>
              </div>
            )}
          </>
        ) : (
          <p className={textSecondaryOnSurface}>{sentence(tools.reason)}</p>
        )}
      </section>

      <section className={panel} aria-labelledby="experiment-delivered" inert={inert}>
        <h3 id="experiment-delivered" className={heading}>
          {mergesHeading}
        </h3>
        <Notes texts={ages("merges")} />
        <ReplicaStatusNotice
          coverage={receipt.coverage.filter(({ source }) => source === "events.github_deliveries")}
        />
        {delivered.reason !== null && (
          <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
            {sentence(
              `${delivered.merges === null ? "Merges unknown" : "Delivered proofs unknown"}: ${delivered.reason}`
            )}
          </p>
        )}
        {delivered.repositories.length > 0 && (
          <p className={`mb-3 text-xs ${textMutedOnSurface}`}>
            Read from{" "}
            {delivered.repositories.map((source, index) => (
              <span key={`${source.repo}\u0000${source.repositoryId}\u0000${source.runKey}`}>
                {index === 0 ? "" : "; "}
                {source.repo} (<Audit repositoryId={source.repositoryId} runKey={source.runKey} />)
              </span>
            ))}
          </p>
        )}
        {delivered.merges !== null &&
          (delivered.days.length === 0 ? (
            <p className={textSecondaryOnSurface}>{mergeCount(delivered.merges)} in the window.</p>
          ) : (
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
                      <td>{day.format(new Date(row.day))}</td>
                      <td className="text-end">{count.format(row.merges)}</td>
                      <td className="text-end">
                        {row.proofs === null ? "Unknown" : count.format(row.proofs)}
                      </td>
                      <td className="text-end">
                        {row.proofChanges === null ? "Unknown" : count.format(row.proofChanges)}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </TableScroll>
          ))}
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
                    )}{" "}
                    <Audit repositoryId={pull.repositoryId} runKey={pull.runKey} />
                  </span>
                  <span className="col-start-2 font-mono text-xs @min-[40rem]:col-start-auto">
                    {pull.sha.slice(0, 8)}
                  </span>
                  <span
                    className={`col-start-2 text-xs @min-[40rem]:col-start-auto ${textMutedOnSurface}`}
                  >
                    {clock.format(new Date(pull.mergedAt))} UTC
                  </span>
                  <ChangedFiles revision={pull} />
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
                    <Audit repositoryId={commit.repositoryId} runKey={commit.runKey} />{" "}
                    <span className="font-mono text-xs">{commit.sha.slice(0, 8)}</span>{" "}
                    <span className={`text-xs ${textMutedOnSurface}`}>
                      {commit.committedAt === null
                        ? "time unknown"
                        : `${clock.format(new Date(commit.committedAt))} UTC`}
                    </span>
                  </span>
                  <ChangedFiles revision={commit} />
                </li>
              ))}
            </ol>
          </section>
        )}
      </section>

      <RecordPanel
        record={record}
        source={experiment.sources.record}
        ageLimitSeconds={receipt.ageLimitSeconds}
        now={now}
        className={panel}
        headingClassName={heading}
        inert={inert}
      />

      <section className={panel} aria-labelledby="experiment-graded" inert={inert}>
        <h3 id="experiment-graded" className={heading}>
          Graded output
        </h3>
        <Notes texts={ages("grades")} />
        <ReplicaStatusNotice coverage={gradeCoverage} />
        {gradeMeasures === undefined ? (
          <>
            {graded.reason !== null && (
              <p className={textSecondaryOnSurface}>{sentence(graded.reason)}</p>
            )}
            {scopedGrades &&
              graded.repositories.map(({ repo, grades }) => (
                <GradeTable
                  key={repo}
                  repo={repo}
                  grades={grades}
                  label={`Graded output of ${repo}`}
                />
              ))}
            {scopedGrades &&
              !gradeUnavailable &&
              graded.reason === null &&
              graded.repositories.every(({ grades }) => grades.length === 0) && (
                <p className={textSecondaryOnSurface}>{noGradeRuns}</p>
              )}
          </>
        ) : (
          gradeMeasures.map(({ measure, before, runs, reason }) => {
            const explanation =
              reason ??
              (runs === null
                ? "Graded runs were not read."
                : scopedGrades && runs.length === 0
                  ? gradeUnavailable
                    ? "Grades in this window are unknown."
                    : noGradeRuns
                  : null);
            return (
              <div key={measure}>
                <h4 className="mt-3 font-medium">{measure}</h4>
                {explanation !== null && (
                  <p className={textSecondaryOnSurface}>{sentence(explanation)}</p>
                )}
                {before !== null && (
                  <>
                    <p className={textSecondaryOnSurface}>Baseline</p>
                    <GradeTable grades={[before]} label={`${measure}: baseline`} />
                  </>
                )}
                {scopedGrades && runs !== null && (
                  <GradeTable grades={runs} label={`${measure}: graded runs`} />
                )}
              </div>
            );
          })
        )}
      </section>

      <section
        className={`text-xs ${textSecondaryOnSurface}`}
        aria-label="How these numbers are made"
        inert={inert}
      >
        <p className="mb-1">{delivered.rule}</p>
        <ul className="list-disc ps-4">
          {experiment.notes.map((note) => (
            <li key={note}>{note}</li>
          ))}
        </ul>
      </section>
    </main>
  );
}

/** One page of the chooser's list, held while the reader stays on the selected window. */
interface ListPage {
  /** The selected window this paging belongs to: a change to it starts at the first page again. */
  of: string;
  /** The window to read: the first page takes the selection's, a later page the answered bounds. */
  window: Selection["window"];
  offset: number;
}

const firstPage = (window: Selection["window"]): ListPage => ({
  of: windowKey(window),
  window,
  offset: 0,
});

/**
 * The paging fields of the list's query key, which a change of window sets back to the first page.
 * The key takes them from here, so `previousWindow` always ignores every field that pages.
 */
const listPaging = ["offset"] as const satisfies readonly (keyof ListPage)[];
const pagingOf = (page: ListPage) =>
  Object.fromEntries(listPaging.map((name) => [name, page[name]]));

/**
 * The experiments with sessions in the window, the page's first read when no experiment is chosen:
 * the chooser's query and its read ahead both take these options. The first page sends the paging
 * parameters that `first-read.ts` names, so its address is the one the server starts in the page's
 * HTML answer and the page takes that answer instead of reading again. A later page keeps the
 * bounds the list answered, so the pages cannot come from two windows.
 */
function experimentListQuery(selection: Selection, readRole: ReadRole, page: ListPage) {
  const read = experimentFirstRead.read({ scope: selection.scope, window: page.window });
  const query: Record<string, string> = { ...read.query };
  query.limit = String(listLimit);
  query.offset = String(page.offset);
  return queryOptions({
    queryKey: ["experiment-list", { ...read.selection, ...pagingOf(page) }],
    meta: { readRole },
    queryFn: async (context) => {
      const answer = await readActivityResponse(
        await untilWarm(
          activityAddress({ path: read.path, selection: read.selection, query }),
          { signal: context.signal },
          readTag(context, read.selection)
        ),
        experimentListSchema,
        "The server returned an invalid experiment list.",
        context.signal
      );
      return { ...answer, readFor: windowKey(read.selection.window) };
    },
    retry: false,
  });
}

/** The chosen experiments: the page's query and its read ahead both take these options. */
function experimentQuery(selection: Selection, readRole: ReadRole) {
  return queryOptions({
    queryKey: ["experiment", selection],
    meta: { readRole },
    queryFn: (context) => {
      const read = experimentFirstRead.read(selection);
      return readActivity(
        read.path,
        experimentSchema,
        read.selection,
        context.signal,
        read.query,
        readTag(context, read.selection)
      );
    },
    retry: false,
  });
}

function ExperimentChooser({
  selection,
  setSelection,
}: Pick<SurfaceProps, "selection" | "setSelection">) {
  // The page offers the list only when no experiment is chosen, which is when the first read is
  // the list.
  const [role, markDrawn] = usePageReadRole(selection);
  const [page, setPage] = useState<ListPage>(() => firstPage(selection.window));
  // A change of the selected window reads that window's first page, never a later page of the
  // window before it.
  const current = page.of === windowKey(selection.window) ? page : firstPage(selection.window);
  if (current !== page) setPage(current);
  const list = experimentListQuery(selection, role, current);
  // A change of window reads the new window's first page, which reads the selected window itself,
  // and the page the reader was on stays, marked as old, until it comes. A move to another page
  // reads the bounds the list answered and shows the loading state.
  const windowChange = current.offset === 0 && windowKey(current.window) === current.of;
  const query = useQuery({
    ...list,
    placeholderData: windowChange ? previousWindow(list.queryKey, listPaging) : undefined,
  });
  const pending = query.isPlaceholderData;
  markDrawn(query.isSuccess && !pending);
  // The read ahead belongs to the scope, not to the page inside it: it reads the first page of
  // each offered window, which is what a change of the window then asks for, and a move to
  // another page of this window leaves its observers in place.
  const ahead = experimentListQuery(selection, "ahead", firstPage(selection.window));
  useReadAhead(selection, ahead.queryKey, query.isSuccess && !pending, (client, other) =>
    new QueryObserver(
      client,
      experimentListQuery(other, "ahead", firstPage(other.window))
    ).subscribe(() => undefined)
  );
  if (!query.data)
    return (
      <main>
        {query.error ? (
          <LoadError error={query.error} reload={() => query.refetch()} />
        ) : (
          <p role="status" className={loadingClass}>
            Loading experiments…
          </p>
        )}
      </main>
    );
  const { items, total, limit, offset, window: answered, total_unknown } = query.data;
  const lastStart = total === null ? offset : Math.max(0, Math.floor((total - 1) / limit) * limit);
  const move = (to: number) => setPage({ of: current.of, window: answered, offset: to });
  return (
    <main
      aria-busy={pending || undefined}
      {...{
        [contentWindowAttribute]: query.data.readFor,
        [answerWindowAttribute]: answerWindowKey(answered),
      }}
    >
      {pending && <WindowPending window={selection.window} />}
      <section
        className={`@container ${panel}`}
        aria-labelledby={experimentChooserId}
        inert={pending}
      >
        <h3 id={experimentChooserId} className={heading}>
          Choose an experiment
        </h3>
        <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
          Experiments with sessions from {between(answered.from, answered.to)}
        </p>
        {total_unknown !== null && (
          <p className={textSecondaryOnSurface}>
            Experiment membership is unknown in this window. {total_unknown.detail}
          </p>
        )}
        {total === 0 ? (
          <p className={textSecondaryOnSurface}>No experiment has sessions in this window.</p>
        ) : items.length === 0 ? (
          <p className={textSecondaryOnSurface}>
            {total === null
              ? "No confirmed experiments on this page."
              : `This page starts past the end of the list, which now holds ${count.format(total)} experiments.`}
          </p>
        ) : (
          <ul className="grid gap-1">
            {items.map((experiment) => (
              <li key={experiment.experiment} className="flex items-center gap-3">
                <button
                  type="button"
                  className={secondaryButtonCompact}
                  onClick={() =>
                    setSelection({
                      scope: { kind: "experiments", ids: [experiment.experiment] },
                      window: answered,
                    })
                  }
                >
                  {experiment.experiment}
                </button>
                <span className={`text-sm tabular-nums ${textSecondaryOnSurface}`}>
                  {experiment.sessions !== null
                    ? sessionCount(experiment.sessions)
                    : experiment.sessions_unknown &&
                        experiment.sessions_unknown !== total_unknown?.detail
                      ? sentence(`Sessions unknown: ${experiment.sessions_unknown}`)
                      : "Sessions unknown."}
                </span>
              </li>
            ))}
          </ul>
        )}
        {(total === null ? offset > 0 || items.length === limit : total > 0) && (
          <div className="mt-3 flex flex-wrap items-center gap-3 text-sm">
            <button
              type="button"
              className={secondaryButtonCompact}
              disabled={offset === 0}
              onClick={() => move(Math.min(lastStart, Math.max(0, offset - limit)))}
            >
              Previous
            </button>
            {items.length > 0 && (
              <span className={`tabular-nums ${textSecondaryOnSurface}`}>
                {count.format(offset + 1)}–{count.format(offset + items.length)}
                {total !== null && ` of ${count.format(total)}`}
              </span>
            )}
            <button
              type="button"
              className={secondaryButtonCompact}
              disabled={total === null ? items.length < limit : offset + limit >= total}
              onClick={() => move(offset + limit)}
            >
              Next
            </button>
          </div>
        )}
      </section>
    </main>
  );
}

function ExperimentSurface({ selection, setSelection, onWindowRead }: SurfaceProps) {
  const chosen = selection.scope.kind === "experiments";
  const [choice, setChoice] = useState<string>();
  const [role, markDrawn] = usePageReadRole(selection);
  const fromChooser =
    selection.scope.kind === "experiments" && choice === JSON.stringify(selection.scope.ids);
  const options = experimentQuery(selection, fromChooser ? "press" : role);
  const query = useQuery({
    ...options,
    queryFn: chosen ? options.queryFn : skipToken,
    placeholderData: previousWindow(options.queryKey),
  });
  const pending = query.isPlaceholderData;
  markDrawn(chosen && query.isSuccess && !pending);
  // While the old window's answer stands in, the window read is not this selection's.
  const windowRead = pending ? undefined : query.data?.receipt.window;
  if (fromChooser && windowRead) setChoice(undefined);
  useEffect(() => {
    if (windowRead) onWindowRead({ selection, window: windowRead });
  }, [windowRead, onWindowRead, selection]);
  useReadAhead(
    selection,
    options.queryKey,
    chosen && query.isSuccess && !pending,
    (client, other) =>
      new QueryObserver(client, experimentQuery(other, "ahead")).subscribe(() => undefined)
  );
  if (!chosen) {
    return (
      <ExperimentChooser
        selection={selection}
        setSelection={(next) => {
          if (next.scope.kind === "experiments") setChoice(JSON.stringify(next.scope.ids));
          setSelection(next);
        }}
      />
    );
  }
  if (!query.data)
    return (
      <main>
        {query.error ? (
          <LoadError error={query.error} reload={() => query.refetch()} />
        ) : (
          <p role="status" className={loadingClass}>
            Loading the experiment…
          </p>
        )}
      </main>
    );
  return (
    <ExperimentPage
      experiment={query.data}
      pendingWindow={pending ? selection.window : undefined}
    />
  );
}

const surface: SurfaceDescriptor = {
  path: experimentFirstRead.path,
  label: "Experiment",
  order: 5,
  Component: ExperimentSurface,
};
export default surface;
