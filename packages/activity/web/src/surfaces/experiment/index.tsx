import { skipToken, useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import {
  card,
  linkText,
  secondaryButtonCompact,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../../../../dispatch/web/src/theme/shell-classes";
import {
  type Experiment,
  experimentListSchema,
  experimentSchema,
  type MergeKind,
} from "../../../../server/surfaces/experiment/contract";
import { type Selection, selectionParams } from "../../../../shared/contract";
import { hours, type TimeParts } from "../../../../shared/timeline";
import { readActivity } from "../../api";
import { CoverageNotice, receiptTime as clock, LoadError, useNow } from "../../receipt";
import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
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
const panel = `min-w-0 rounded-lg border ${card} p-4`;
const heading = "mb-3 text-sm font-semibold";
const mergesHeading = "Merges by day";
/** The tool table lists this many classes and sums the rest. */
const tableClasses = 12;
const noGradeRead = "No scoped grade read yet";
const gradeCounts = ["proofs", "links", "functions", "points"] as const;
const numberCell = "px-2 py-1 text-end tabular-nums";
const between = (from: string, to: string) =>
  `${clock.format(new Date(from))} to ${clock.format(new Date(to))} UTC`;
const sentence = (text: string) => (text.endsWith(".") ? text : `${text}.`);
const hostList = new Intl.ListFormat("en", { type: "conjunction" });

function perProofValue(
  value: number | null,
  proofs: number | null,
  format: (value: number) => string
) {
  if (value !== null) return format(value);
  return proofs === 0 ? "No delivered proof" : "Unknown";
}

function callsGap(tools: Exclude<Experiment["tools"], { state: "costed" }>) {
  if (tools.state === "partial") {
    const read = `read only in part, from ${between(tools.from, tools.through)}`;
    return {
      cost: `Model cost ${read}`,
      tools: `Tool time and model cost are ${read}, so they are not shown for this window.`,
    };
  }
  if (tools.hosts.length === 0)
    return {
      cost: "Model cost not read yet",
      tools: "Tool time and model cost are not read yet for this window.",
    };
  const missing = `${tools.hosts.length === 1 ? "a host" : "hosts"} whose calls were not read: ${hostList.format(tools.hosts)}`;
  return {
    cost: `Model cost misses ${missing}`,
    tools: `Tool time and model cost miss ${missing}, so they are not shown for this window.`,
  };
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
};

const kindLabels: Record<MergeKind, string> = {
  proof: "Adds a proof",
  proofChange: "Changes a proof",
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

function wholeHours(selection: Selection): Selection | null {
  if ("hours" in selection.window) return selection;
  const floor = (bound: string) => Math.floor(Date.parse(bound) / 3_600_000) * 3_600_000;
  const from = floor(selection.window.from);
  const to = floor(selection.window.to);
  return from < to
    ? {
        ...selection,
        window: { from: new Date(from).toISOString(), to: new Date(to).toISOString() },
      }
    : null;
}

function askedWindow(window: Selection["window"]) {
  if (!("hours" in window)) return between(window.from, window.to);
  return window.hours === 168 ? "the last 7 days" : "the last 24 hours";
}

function sameScope(left: Selection | null | undefined, right: Selection | null) {
  return (
    left !== null &&
    left !== undefined &&
    right !== null &&
    JSON.stringify(left.scope) === JSON.stringify(right.scope)
  );
}

function RoleRows({
  role,
  timelineWindow,
}: {
  role: Experiment["roles"][number];
  timelineWindow: Selection["window"];
}) {
  const [open, setOpen] = useState(false);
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
        <td className={numberCell}>{role.parts ? hours(role.parts.work) : "Unknown"}</td>
        <td className={`${numberCell} ${textSecondaryOnSurface}`}>
          {role.parts ? hours(role.parts.waiting) : "Unknown"}
        </td>
        <td className="px-2 py-1">
          <TimeBar value={role.parts} />
        </td>
        <td className={numberCell}>{role.usd === null ? "Unknown" : dollars.format(role.usd)}</td>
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
          <td className={numberCell}>{hours(session.workMs)}</td>
          <td colSpan={2} />
          <td className={`${numberCell} ${textSecondaryOnSurface}`}>
            {session.usd === null ? "Unknown" : dollars.format(session.usd)}
          </td>
          <td className={`px-2 py-1 text-xs ${textSecondaryOnSurface}`}>
            {session.tools.map((tool) => `${tool.class} ${hours(tool.ms)}`).join(", ")}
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
    <div className="overflow-x-auto">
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
    </div>
  );
}

/**
 * The Experiment page for one answer. `loading`, when set, names the window being read while the
 * page still shows this answer's figures.
 */
export function ExperimentPage({
  experiment,
  loading = null,
}: {
  experiment: Experiment;
  loading?: string | null;
}) {
  const { delivered, graded, total, roles, receipt, perProof, cost, tools } = experiment;
  const waiting = timeOf(total.parts, "waiting");
  const work = timeOf(total.parts, "work");
  const now = useNow(30_000);
  const ages = (...names: (keyof Experiment["sources"])[]) =>
    names.flatMap((name) => {
      const text = sourceAge(
        experiment.sources[name],
        receipt.ageLimitSeconds,
        now,
        sourceLabels[name]
      );
      return text === null ? [] : [text];
    });
  const divisor = `divided by the window's delivered proofs (${perProof.proofs === null ? "unknown" : count.format(perProof.proofs)})`;
  const unmeasured =
    total.unmeasured === null
      ? ["Sessions not measured: unknown for this data set, so some work may not be counted."]
      : total.unmeasured === 0
        ? []
        : [
            `${count.format(total.unmeasured)} session${total.unmeasured === 1 ? "" : "s"} not measured; their work is not counted.`,
          ];
  const noProof = perProof.proofs === 0;
  const why = (reason: string | null, countIsZero = false) =>
    reason === null
      ? []
      : [
          sentence(
            countIsZero
              ? `${reason.charAt(0).toUpperCase()}${reason.slice(1)}`
              : `Unknown: ${reason}`
          ),
        ];
  const sessionNotes = [...ages("sessions"), ...unmeasured];
  const callNotes = ages("calls");
  return (
    <main className="@container grid min-w-0 gap-4" aria-busy={loading === null ? undefined : true}>
      {loading !== null && (
        <p role="status" className="loading">
          Loading {loading}. The figures below are for{" "}
          {between(receipt.window.from, receipt.window.to)} until it loads.
        </p>
      )}
      <CoverageNotice receipt={receipt} />
      <section className={panel} aria-label="Summary">
        <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
          Window, set down to whole UTC hours: {between(receipt.window.from, receipt.window.to)}
        </p>
        <dl className="grid grid-cols-2 gap-4 @min-[40rem]:grid-cols-3 @min-[64rem]:grid-cols-5">
          <Stat
            label="Delivered proofs"
            value={delivered.proofs === null ? "Unknown" : count.format(delivered.proofs)}
            detail={
              delivered.merges === null
                ? `Merges unknown; see ${mergesHeading}`
                : delivered.proofChanges === null
                  ? `${count.format(delivered.merges)} merges; delivered proofs unknown, see ${mergesHeading}`
                  : `${count.format(delivered.merges)} merges, ${count.format(delivered.proofChanges)} change a proof`
            }
            notes={ages("merges")}
          />
          <Stat
            label="Agent work"
            value={work === null ? "Unknown" : hours(work)}
            detail={`${count.format(total.sessions)} sessions; ${waiting === null ? "waiting unknown" : `${hours(waiting)} waiting`}`}
            notes={[...ages("sessions"), ...unmeasured]}
          />
          <Stat
            label="Work per delivered proof"
            value={perProofValue(perProof.workMs, perProof.proofs, hours)}
            detail={`The window's total agent work ${divisor}`}
            notes={[
              ...ages("sessions", "merges"),
              ...unmeasured,
              ...why(perProof.workMsReason, noProof),
            ]}
          />
          <Stat
            label="Model cost"
            value={cost?.usd == null ? "Unknown" : dollars.format(cost.usd)}
            detail={tools.state === "costed" ? "Model cost of the window" : callsGap(tools).cost}
            notes={ages("calls")}
          />
          <Stat
            label="Cost per delivered proof"
            value={perProofValue(perProof.usd, perProof.proofs, (usd) => dollars.format(usd))}
            detail={`The window's model cost ${divisor}`}
            notes={[...ages("calls", "merges"), ...why(perProof.usdReason, noProof)]}
          />
        </dl>
      </section>

      <section className={panel} aria-labelledby="experiment-roles">
        <h3 id="experiment-roles" className={heading}>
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
        <div className="overflow-x-auto">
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
              <RoleRows key={role.role} role={role} timelineWindow={receipt.window} />
            ))}
          </table>
        </div>
      </section>

      <section className={panel} aria-labelledby="experiment-tools">
        <h3 id="experiment-tools" className={heading}>
          Tool time by kind of call
        </h3>
        <Notes texts={callNotes} />
        {tools.state === "costed" ? (
          <>
            <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
              The hours that tool calls ran in the window,{" "}
              {between(receipt.window.from, receipt.window.to)}, by the telemetry pipeline's kind of
              call.
            </p>
            <ToolTable tools={tools} roles={roles.map((role) => role.role)} />
            {experiment.others && experiment.others.sessions > 0 && (
              <div className={`mt-4 rounded-md bg-surface-muted p-3 text-sm`}>
                <p className="font-medium">
                  {count.format(experiment.others.sessions)} other sessions on{" "}
                  {experiment.others.hosts.join(" and ")} cost{" "}
                  {dollars.format(experiment.others.usd)} in the window
                </p>
                <p className={`mt-1 text-xs ${textSecondaryOnSurface}`}>
                  They belong to no experiment, for example a controller and its helpers, which work
                  outside an experiment's workspace. Every experiment on these hosts shares them.
                  Their most tool time:{" "}
                  {experiment.others.tools
                    .map((tool) => `${tool.class} ${hours(tool.ms)}`)
                    .join(", ")}
                  .
                </p>
              </div>
            )}
          </>
        ) : (
          <p className={textSecondaryOnSurface}>{callsGap(tools).tools}</p>
        )}
      </section>

      <section className={panel} aria-labelledby="experiment-delivered">
        <h3 id="experiment-delivered" className={heading}>
          {mergesHeading}
        </h3>
        <Notes texts={ages("merges")} />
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
            <p className={textSecondaryOnSurface}>
              {count.format(delivered.merges)} merges in the window.
            </p>
          ) : (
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
                  <span className={`col-start-2 text-xs wrap-anywhere ${textSecondaryOnSurface}`}>
                    {commit.changedPaths === null
                      ? "The facts hold no file of this commit"
                      : commit.changedPaths.join(", ")}
                  </span>
                </li>
              ))}
            </ol>
          </section>
        )}
      </section>

      <section className={panel} aria-labelledby="experiment-graded">
        <h3 id="experiment-graded" className={heading}>
          Graded output
        </h3>
        <Notes
          texts={[...ages("grades"), ...(graded.repositories.length > 0 ? why(graded.reason) : [])]}
        />
        {graded.repositories.length === 0 ? (
          <p className={textSecondaryOnSurface}>
            {graded.reason === null || graded.reason.toLowerCase() === noGradeRead.toLowerCase()
              ? `${noGradeRead}.`
              : sentence(`${noGradeRead}: ${graded.reason}`)}
          </p>
        ) : (
          <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
            Each CI grade: the proofs that built, the links that built, the functions whose proof
            and link both built, and the boot points proved. The push time is when the graded commit
            was pushed; the grade time is when its grade ended.
          </p>
        )}
        {graded.repositories.map((repository) => (
          <div key={repository.repo} className="mb-4 overflow-x-auto">
            <p className="mb-1 text-sm font-medium">
              {repository.repo}
              {repository.added === null
                ? ": no grade pushed in the window"
                : `: ${
                    [
                      repository.added.functions === null
                        ? null
                        : `+${count.format(repository.added.functions)} functions`,
                      repository.added.points === null
                        ? null
                        : `+${count.format(repository.added.points)} points`,
                    ]
                      .filter((part) => part !== null)
                      .join(", ") || "change unknown"
                  }, ${clock.format(new Date(repository.added.from))} to ${clock.format(new Date(repository.added.through))} UTC`}
            </p>
            <table className="w-full min-w-[40rem] text-sm tabular-nums">
              <thead>
                <tr className={`text-xs ${textMutedOnSurface}`}>
                  <th className="text-start font-medium">Commit</th>
                  <th className="text-start font-medium">Pushed (UTC)</th>
                  <th className="text-start font-medium">Graded (UTC)</th>
                  <th className="text-end font-medium">Proofs</th>
                  <th className="text-end font-medium">Links</th>
                  <th className="text-end font-medium">Functions</th>
                  <th className="text-end font-medium">Points</th>
                </tr>
              </thead>
              <tbody>
                {[
                  ...(repository.before ? [{ ...repository.before, label: "before" }] : []),
                  ...repository.grades.map((grade) => ({ ...grade, label: "" })),
                ].map((grade) => (
                  <tr key={grade.commit + grade.pushedAt} className="border-t border-line">
                    <td className="font-mono text-xs">
                      {grade.commit.slice(0, 8)}
                      {grade.label ? ` (${grade.label} the window)` : ""}
                    </td>
                    <td>{clock.format(new Date(grade.pushedAt))}</td>
                    <td>{clock.format(new Date(grade.gradedAt))}</td>
                    {grade.reason === null ? (
                      gradeCounts.map((key) => {
                        const value = grade[key];
                        return (
                          <td key={key} className="text-end">
                            {value === null ? "Unknown" : count.format(value)}
                          </td>
                        );
                      })
                    ) : (
                      <td colSpan={gradeCounts.length} className={`text-end ${textMutedOnSurface}`}>
                        Unknown: {grade.reason}
                      </td>
                    )}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ))}
      </section>

      <section
        className={`text-xs ${textSecondaryOnSurface}`}
        aria-label="How these numbers are made"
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

function ExperimentChooser({
  listWindow,
  selection,
  setSelection,
}: Pick<SurfaceProps, "selection" | "setSelection"> & { listWindow: Selection["window"] }) {
  const query = useQuery({
    queryKey: ["experiment-list", listWindow],
    queryFn: ({ signal }) =>
      readActivity(
        "/api/experiment/list",
        experimentListSchema,
        { scope: { kind: "all" }, window: listWindow },
        signal
      ),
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
  return (
    <section className={`@container ${panel}`} aria-labelledby="experiment-choose">
      <h3 id="experiment-choose" className={heading}>
        Choose an experiment
      </h3>
      {query.data.experiments.length === 0 ? (
        <p className={textSecondaryOnSurface}>No experiment has sessions in this window.</p>
      ) : (
        <ul className="grid gap-1">
          {query.data.experiments.map((experiment) => (
            <li key={experiment.id} className="flex items-center gap-3">
              <button
                type="button"
                className={secondaryButtonCompact}
                onClick={() =>
                  setSelection({
                    scope: { kind: "experiments", ids: [experiment.id] },
                    window: selection.window,
                  })
                }
              >
                {experiment.id}
              </button>
              <span className={`text-sm tabular-nums ${textSecondaryOnSurface}`}>
                {count.format(experiment.sessions)} sessions
                {experiment.repository ? "" : " · no grade repository"}
              </span>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function ExperimentSurface({ selection, setSelection, onWindowRead }: SurfaceProps) {
  const chosen = selection.scope.kind === "experiments";
  const asked = wholeHours(selection);
  const query = useQuery({
    queryKey: ["experiment", asked] as const,
    queryFn:
      chosen && asked !== null
        ? ({ signal }) => readActivity("/api/experiment", experimentSchema, asked, signal)
        : skipToken,
    retry: false,
    placeholderData: (previous, previousQuery) =>
      sameScope(previousQuery?.queryKey[1], asked) ? previous : undefined,
  });
  const windowRead = query.isPlaceholderData ? undefined : query.data?.receipt.window;
  useEffect(() => {
    if (windowRead) onWindowRead({ selection, window: windowRead });
  }, [windowRead, onWindowRead, selection]);
  if (asked === null)
    return (
      <main>
        <p className={textSecondaryOnSurface}>
          This window holds no whole UTC hour. The Experiment page counts model cost in whole UTC
          hours, so choose a window that holds one.
        </p>
      </main>
    );
  if (!chosen)
    return (
      <ExperimentChooser
        listWindow={asked.window}
        selection={selection}
        setSelection={setSelection}
      />
    );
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
  return (
    <ExperimentPage
      experiment={query.data}
      loading={query.isPlaceholderData ? askedWindow(asked.window) : null}
    />
  );
}

const surface: SurfaceDescriptor = {
  path: "/experiment",
  label: "Experiment",
  order: 5,
  Component: ExperimentSurface,
};
export default surface;
