import { type ReactNode, useId, useState } from "react";

import {
  borderStrong,
  dangerText,
  secondaryButtonCompact,
  surfaceMutedBg,
  textMutedOnCanvas,
  textPrimaryOnCanvas,
} from "../../theme/classes";
import {
  customRange,
  lastUtcDate,
  PRESET_LABELS,
  utcDate,
  WINDOW_PRESETS,
  type WindowChoice,
} from "./lib/window";

/** The classes of a control's field: a select's, a date input's. */
export const fieldClass = `rounded border px-2 py-1 text-sm ${surfaceMutedBg} ${borderStrong} ${textPrimaryOnCanvas}`;

/** A custom range of whole UTC days as its fields hold it while it is entered
 *  (`useCustomRange`). */
export interface CustomRangeEntry {
  readonly fromDate: string;
  readonly toDate: string;
  readonly refused: string | null;
  readonly setFromDate: (date: string) => void;
  readonly setToDate: (date: string) => void;
  /** Forgets the last refusal, as choosing anything but a custom range does. */
  readonly clearRefused: () => void;
  /** Hands the range to `onApply` once both dates are set and it spans at most 84 days, the
   *  server's limit; a longer one is refused with the limit stated. */
  readonly apply: () => void;
}

/** The entry of a custom range, its dates at first those of `start` (blank for none). */
export function useCustomRange(
  start: { readonly from: string; readonly to: string } | null,
  onApply: (range: { from: string; to: string }) => void
): CustomRangeEntry {
  const [fromDate, setFromDate] = useState(start === null ? "" : utcDate(start.from));
  const [toDate, setToDate] = useState(start === null ? "" : lastUtcDate(start.to));
  const [refused, setRefused] = useState<string | null>(null);
  return {
    apply: () => {
      const range = customRange(fromDate, toDate);
      if ("refused" in range) {
        setRefused(range.refused);
        return;
      }
      setRefused(null);
      onApply(range);
    },
    clearRefused: () => setRefused(null),
    fromDate,
    refused,
    setFromDate,
    setToDate,
    toDate,
  };
}

/** A custom range's fields (`entry`): its first and last date under `labels`, "(UTC)", Apply, and
 *  the refusal of a range the server does not read. */
export function CustomRangeFields(props: {
  entry: CustomRangeEntry;
  id: string;
  labels: readonly [from: string, to: string];
  labelClass?: string;
}): ReactNode {
  const { entry, id, labelClass } = props;
  return (
    <>
      <label className={labelClass} htmlFor={`${id}-from`}>
        {props.labels[0]}
      </label>
      <input
        className={fieldClass}
        id={`${id}-from`}
        onChange={(event) => entry.setFromDate(event.target.value)}
        type="date"
        value={entry.fromDate}
      />
      <label className={labelClass} htmlFor={`${id}-to`}>
        {props.labels[1]}
      </label>
      <input
        className={fieldClass}
        id={`${id}-to`}
        onChange={(event) => entry.setToDate(event.target.value)}
        type="date"
        value={entry.toDate}
      />
      <span className="text-xs">(UTC)</span>
      <button className={secondaryButtonCompact} onClick={entry.apply} type="button">
        Apply
      </button>
      {entry.refused === null ? null : (
        <p className={`basis-full text-xs ${dangerText}`} role="alert">
          {entry.refused}
        </p>
      )}
    </>
  );
}

/** The Delivery page's window: a rolling preset (the last 7, 14, 28 or 84 days) or a custom range
 *  of whole UTC days. A custom range is applied only once both dates are set and it spans at most
 *  84 days, the server's limit; a longer one is refused here with the limit stated. */
export function WindowControl({
  value,
  onChange,
}: {
  value: WindowChoice;
  onChange: (next: WindowChoice) => void;
}): ReactNode {
  const id = useId();
  const [custom, setCustom] = useState(value.kind === "custom");
  const range = useCustomRange(value.kind === "custom" ? value : null, (dates) =>
    onChange({ kind: "custom", ...dates })
  );

  return (
    <div className={`flex flex-wrap items-center gap-2 text-sm ${textMutedOnCanvas}`}>
      <label className="flex items-center gap-2" htmlFor={`${id}-window`}>
        Window
      </label>
      <select
        className={fieldClass}
        id={`${id}-window`}
        onChange={(event) => {
          const next = event.target.value;
          const preset = WINDOW_PRESETS.find((candidate) => candidate === next);
          if (preset === undefined) {
            setCustom(true);
            return;
          }
          setCustom(false);
          range.clearRefused();
          onChange({ kind: "preset", preset });
        }}
        value={custom ? "custom" : value.kind === "preset" ? value.preset : "custom"}
      >
        {WINDOW_PRESETS.map((preset) => (
          <option key={preset} value={preset}>
            {PRESET_LABELS[preset]}
          </option>
        ))}
        <option value="custom">Custom range…</option>
      </select>
      {custom ? (
        <CustomRangeFields
          entry={range}
          id={id}
          labelClass="flex items-center gap-1"
          labels={["From", "To"]}
        />
      ) : null}
    </div>
  );
}
