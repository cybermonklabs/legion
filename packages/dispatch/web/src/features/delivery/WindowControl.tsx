import { type ReactNode, useId, useState } from "react";

import type { ControlSize } from "../../components/control-names";
import { MultiSelect } from "../../components/MultiSelect";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderStrong,
  dangerText,
  secondaryButtonCompact,
  surfaceMutedBg,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import {
  customRange,
  isPreset,
  lastUtcDate,
  PRESET_LABELS,
  utcDate,
  WINDOW_PRESETS,
  type WindowChoice,
} from "./lib/window";

/** The look the Window list's trigger and the custom range's fields share. The trigger takes its
 *  room from the page's size (`MultiSelect`'s `size`); each field writes its own. */
const fieldLook = `rounded border text-sm ${surfaceMutedBg} ${borderStrong} ${textPrimaryOnCanvas}`;
/** The classes of a control's field: a select's, a date input's. */
export const fieldClass = `${fieldLook} px-2 py-1`;

/** The option of the Window list that opens the custom range's fields. */
const CUSTOM = "custom";

/** The Window list's options: each preset, then the custom range. */
const WINDOW_OPTIONS: readonly string[] = [...WINDOW_PRESETS, CUSTOM];

/** The window a choice names, as one string: two choices of the same window give the same one. */
function windowKey(value: WindowChoice): string {
  return value.kind === "custom" ? `${value.from}|${value.to}` : value.preset;
}

/** The dates a range puts in the custom range's fields: its own days, else none. */
function rangeDates(range: { readonly from: string; readonly to: string } | null): {
  from: string;
  to: string;
} {
  return range === null
    ? { from: "", to: "" }
    : { from: utcDate(range.from), to: lastUtcDate(range.to) };
}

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
  /** Starts the entry again from `start`'s dates (blank for none), with no refusal: a new range
   *  chosen elsewhere, the address changing under the control. Called during the render that
   *  sees the new range, as React's state derived from props is. */
  readonly restart: (start: { readonly from: string; readonly to: string } | null) => void;
  /** Hands the range to `onApply` once both dates are set and it spans at most 84 days, the
   *  server's limit; a longer one is refused with the limit stated. */
  readonly apply: () => void;
}

/** The entry of a custom range, its dates at first those of `start` (blank for none). */
export function useCustomRange(
  start: { readonly from: string; readonly to: string } | null,
  onApply: (range: { from: string; to: string }) => void
): CustomRangeEntry {
  const [dates, setDates] = useState(() => rangeDates(start));
  const [refused, setRefused] = useState<string | null>(null);
  return {
    apply: () => {
      const range = customRange(dates.from, dates.to);
      if ("refused" in range) {
        setRefused(range.refused);
        return;
      }
      setRefused(null);
      onApply(range);
    },
    clearRefused: () => setRefused(null),
    fromDate: dates.from,
    refused,
    restart: (next) => {
      setDates(rangeDates(next));
      setRefused(null);
    },
    setFromDate: (from) => setDates({ ...dates, from }),
    setToDate: (to) => setDates({ ...dates, to }),
    toDate: dates.to,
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

/** The Evals tab's window: a rolling preset (the last 7, 14, 28 or 84 days) or a custom range
 *  of whole UTC days, picked from the shared list's single pick (`MultiSelect`), whose text box
 *  narrows the options as the reader types. A pick of the option the list shows does nothing, as
 *  a `<select>` set to the value it holds fires nothing, so the page keeps its brush. A custom
 *  range is applied only once both dates are set and it spans at most 84 days, the server's
 *  limit; a longer one is refused here with the limit stated. The list's trigger takes `size`,
 *  the page's (`ControlSize`). */
export function WindowControl({
  size = "comfortable",
  value,
  onChange,
}: {
  size?: ControlSize;
  value: WindowChoice;
  onChange: (next: WindowChoice) => void;
}): ReactNode {
  const id = useId();
  const [listOpen, setListOpen] = useState(false);
  const [custom, setCustom] = useState(value.kind === "custom");
  const range = useCustomRange(value.kind === "custom" ? value : null, (dates) =>
    onChange({ kind: "custom", ...dates })
  );
  // A new window - the control's own pick, or the address changing under it - starts the draft
  // again from that window. It is set during render (React's pattern for state derived from
  // props) rather than by a key on the control: a new key would remount the Window list under the
  // reader who picked a window, and drop their focus on the body.
  const key = windowKey(value);
  const [seeded, setSeeded] = useState(key);
  if (key !== seeded) {
    setSeeded(key);
    setCustom(value.kind === "custom");
    range.restart(value.kind === "custom" ? value : null);
  }
  const shown = custom || value.kind === "custom" ? CUSTOM : value.preset;

  return (
    <div className={`flex flex-wrap items-center gap-2 text-sm ${textMutedOnCanvas}`}>
      {/* The list is named for the field itself, so its words here are for the eye alone. */}
      <span aria-hidden="true">Window</span>
      <MultiSelect
        emptyMessage="No window matches that."
        label="Window"
        mode="single"
        onOpenChange={setListOpen}
        onPick={(next) => {
          if (next === shown) return;
          if (!isPreset(next)) {
            setCustom(true);
            return;
          }
          setCustom(false);
          range.clearRefused();
          onChange({ kind: "preset", preset: next });
        }}
        open={listOpen}
        optionLabel={(option) => (isPreset(option) ? PRESET_LABELS[option] : "Custom range…")}
        options={WINDOW_OPTIONS}
        searchLabel="Search windows"
        size={size}
        triggerClassName={`${fieldLook} text-left`}
        value={shown}
      />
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
