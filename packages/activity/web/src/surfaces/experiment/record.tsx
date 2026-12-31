import { Fragment, type ReactNode } from "react";
import {
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../../../../dispatch/web/src/theme/shell-classes";
import type { Experiment } from "../../../../server/surfaces/experiment/contract";
import { TableScroll } from "../../table-scroll";
import { sourceAge } from "./source-age";

export const recordHeading = "The experiment's own record";

type ExperimentRecord = Experiment["record"];

/** A reading's time to the millisecond, as recorded. */
const readingTime = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  fractionalSecondDigits: 3,
  timeZone: "UTC",
});
const cell = "px-2 py-1";

/** A metric's name with a line break allowed after each dot, so a narrow column wraps it there. */
function MetricName({ name }: { name: string }) {
  const parts = name.split(".");
  const shown: ReactNode[] = [];
  let offset = 0;
  for (const part of parts.slice(0, -1)) {
    offset += part.length + 1;
    shown.push(
      <Fragment key={offset}>
        {part}.<wbr />
      </Fragment>
    );
  }
  shown.push(parts.at(-1));
  return shown;
}

/** A reason as a sentence after `label`, with one full stop at its end. */
const sentence = (label: string, reason: string) =>
  `${label}: ${reason}${reason.endsWith(".") ? "" : "."}`;

/**
 * One run of the experiment's own record: the run it names, if any, its repository for audit,
 * and each reading in the window. A record that names no run says why in its reason, and a run
 * with readings whose window passes its last read says so above them. Values and steps are
 * printed as recorded, so no rounding or grouping changes them, and a value the record does not
 * hold stays absent. When the table is wider than the page, it scrolls sideways in its own box
 * under a line that says so.
 */
function RecordRun({
  run,
  metrics,
}: {
  run: ExperimentRecord["runs"][number];
  metrics: ExperimentRecord["metrics"];
}) {
  const unknown = sentence("Unknown", run.reason ?? "the answer gives no reason");
  return (
    <section className="mt-3 min-w-0" aria-label={`Record of ${run.experiment}`}>
      <h4 className="text-sm font-medium">{run.experiment}</h4>
      {(run.runName !== null || run.runId !== null) && (
        <p className={`text-xs ${textMutedOnSurface}`}>
          {`Run ${run.runName ?? "without a name"} ${run.runId ?? ""}`.trim()}
        </p>
      )}
      {run.repository !== null && (
        <p className={`mb-2 text-xs ${textMutedOnSurface}`}>
          Repository {run.repository}, shown for audit: it selects nothing on this page.
        </p>
      )}
      {run.readings.length === 0 ? (
        <p className={textSecondaryOnSurface}>{unknown}</p>
      ) : (
        <>
          {run.reason !== null && (
            <p className={`mb-2 text-xs ${textSecondaryOnSurface}`}>
              {sentence("Not complete", run.reason)}
            </p>
          )}
          <TableScroll label={`Readings of ${run.experiment}`}>
            <table className="w-full text-sm tabular-nums">
              <thead>
                <tr className={`text-xs ${textMutedOnSurface}`}>
                  <th className={`${cell} whitespace-nowrap text-start align-bottom font-medium`}>
                    Time (UTC)
                  </th>
                  <th className={`${cell} text-end align-bottom font-medium`}>Step</th>
                  {metrics.map((metric) => (
                    <th key={metric} className={`${cell} text-end align-bottom font-medium`}>
                      <MetricName name={metric} />
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {run.readings.map((reading) => (
                  <tr key={`${reading.at}\u0000${reading.step}`}>
                    <td className={`${cell} whitespace-nowrap`}>
                      {readingTime.format(new Date(reading.at))}
                    </td>
                    <td className={`${cell} text-end`}>{String(reading.step)}</td>
                    {metrics.map((metric) => {
                      const value = reading.values[metric];
                      return (
                        <td key={metric} className={`${cell} text-end`}>
                          {value === undefined ? "—" : String(value)}
                        </td>
                      );
                    })}
                  </tr>
                ))}
              </tbody>
            </table>
          </TableScroll>
        </>
      )}
    </section>
  );
}

/**
 * The experiment's own record beside the merges: what the experiment records of itself, each run
 * of the selected experiments, and the age of the read it comes from. A failed read keeps the
 * last good record, so its reason shows with that read's time whatever its age. `inert` holds
 * while the page shows an older window's answer under a pending window change.
 */
export function RecordPanel({
  record,
  source,
  ageLimitSeconds,
  now,
  className,
  headingClassName,
  inert = false,
}: {
  record: ExperimentRecord;
  source: Experiment["sources"]["record"];
  ageLimitSeconds: number | undefined;
  now: number;
  className: string;
  headingClassName: string;
  inert?: boolean;
}) {
  const age = sourceAge(source, ageLimitSeconds, now, recordHeading, { timeWithReason: true });
  return (
    <section className={className} aria-labelledby="experiment-record" inert={inert}>
      <h3 id="experiment-record" className={headingClassName}>
        {recordHeading}
      </h3>
      {age !== null && <p className={`mb-3 text-xs ${textMutedOnSurface}`}>{age}</p>}
      <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
        The experiment writes this record itself. The values are shown as recorded, and no figure on
        this page is made from them. A dash is a value the record does not hold at that time. This
        is not the CI grade, and it marks no merge.
      </p>
      {record.runs.map((run) => (
        // A selected experiment that keeps no record can share its name with another's record.
        <RecordRun
          key={`${run.experiment}/${run.runId ?? run.reason ?? ""}`}
          run={run}
          metrics={record.metrics}
        />
      ))}
    </section>
  );
}
