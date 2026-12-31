import { Fragment, type ReactNode } from "react";
import type { z } from "zod";
import {
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../../../../dispatch/web/src/theme/shell-classes";
import type { experimentItemSchema } from "../../../../shared/experiment-api";
import { TableScroll } from "../../table-scroll";
import { answerInstant } from "./answer-time";
import { sourceAge } from "./source-age";

export const recordHeading = "The experiment's own record";

type Item = z.output<typeof experimentItemSchema>;
type ExperimentRecord = NonNullable<Item["record"]>;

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
 * The run of the experiment's own record: the run it names, if any, its repository for audit,
 * and each reading in the window. A record with no reading says why in its reason, and readings
 * that may miss some of the window say so above them. Values and steps are printed as recorded,
 * so no rounding or grouping changes them, and a value the record does not hold stays absent.
 * When the table is wider than the page, it scrolls sideways in its own box under a line that
 * says so.
 */
function RecordRun({ record, experiment }: { record: ExperimentRecord; experiment: string }) {
  return (
    <section className="mt-3 min-w-0" aria-label={`Record of ${experiment}`}>
      <h4 className="text-sm font-medium">{experiment}</h4>
      {(record.run_name !== null || record.run_id !== null) && (
        <p className={`text-xs ${textMutedOnSurface}`}>
          {`Run ${record.run_name ?? "without a name"} ${record.run_id ?? ""}`.trim()}
        </p>
      )}
      {record.repository !== null && (
        <p className={`mb-2 text-xs ${textMutedOnSurface}`}>
          Repository {record.repository}, shown for audit: it selects nothing on this page.
        </p>
      )}
      {record.readings.length === 0 ? (
        <p className={textSecondaryOnSurface}>
          {sentence("Unknown", record.reason ?? "the answer gives no reason")}
        </p>
      ) : (
        <>
          {record.readings_unknown !== null && (
            <p className={`mb-2 text-xs ${textSecondaryOnSurface}`}>
              {sentence("Not complete", record.readings_unknown)}
            </p>
          )}
          <TableScroll label={`Readings of ${experiment}`}>
            <table className="w-full text-sm tabular-nums">
              <thead>
                <tr className={`text-xs ${textMutedOnSurface}`}>
                  <th className={`${cell} whitespace-nowrap text-start align-bottom font-medium`}>
                    Time (UTC)
                  </th>
                  <th className={`${cell} text-end align-bottom font-medium`}>Step</th>
                  {record.metrics.map((metric) => (
                    <th key={metric} className={`${cell} text-end align-bottom font-medium`}>
                      <MetricName name={metric} />
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {record.readings.map((reading) => (
                  <tr key={`${reading.at}\u0000${reading.step}`}>
                    <td className={`${cell} whitespace-nowrap`}>
                      {readingTime.format(answerInstant(reading.at))}
                    </td>
                    <td className={`${cell} text-end`}>{String(reading.step)}</td>
                    {record.metrics.map((metric) => {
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
 * The experiment's own record beside the merges: what the experiment records of itself, and the
 * age of the read it comes from with that source's reason. Where the answer sends no record, the
 * source's reason says why, and the panel shows no run.
 */
export function RecordPanel({
  record,
  source,
  experiment,
  now,
  className,
  headingClassName,
}: {
  record: Item["record"];
  source: Item["sources"]["record"];
  /** The experiment the record is kept for, which names its run's section. */
  experiment: string;
  now: number;
  className: string;
  headingClassName: string;
}) {
  return (
    <section className={className} aria-labelledby="experiment-record">
      <h3 id="experiment-record" className={headingClassName}>
        {recordHeading}
      </h3>
      <p className={`mb-3 text-xs ${textMutedOnSurface}`}>
        {sourceAge(source, now, recordHeading)}
      </p>
      <p className={`mb-3 text-xs ${textSecondaryOnSurface}`}>
        The experiment writes this record itself. The values are shown as recorded, and no figure on
        this page is made from them. A dash is a value the record does not hold at that time. This
        is not the CI grade, and it marks no merge.
      </p>
      {record !== null && <RecordRun record={record} experiment={experiment} />}
    </section>
  );
}
