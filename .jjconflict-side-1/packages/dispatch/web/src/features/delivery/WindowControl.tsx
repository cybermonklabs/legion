import { type ReactNode, useId, useState } from "react";

import type { ControlSize } from "../../components/control-names";
import { type ListMarks, MultiSelect } from "../../components/MultiSelect";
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

const fieldLook = `rounded border text-sm ${surfaceMutedBg} ${borderStrong} ${textPrimaryOnCanvas}`;
const fieldClass = `${fieldLook} px-2 py-1`;

const CUSTOM = "custom";

const WINDOW_OPTIONS: readonly string[] = [...WINDOW_PRESETS, CUSTOM];

const WINDOW_TRIGGER_ATTRIBUTE = "data-delivery-window";
const WINDOW_MARKS: ListMarks = { trigger: { [WINDOW_TRIGGER_ATTRIBUTE]: "" } };
export const WINDOW_TRIGGER_SELECTOR = `[${WINDOW_TRIGGER_ATTRIBUTE}]`;

function windowKey(value: WindowChoice): string {
  return value.kind === "custom" ? `${value.from}|${value.to}` : value.preset;
}

function draftDates(value: WindowChoice): { from: string; to: string } {
  return value.kind === "custom"
    ? { from: utcDate(value.from), to: lastUtcDate(value.to) }
    : { from: "", to: "" };
}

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
  const [dates, setDates] = useState(() => draftDates(value));
  const [refused, setRefused] = useState<string | null>(null);
  const key = windowKey(value);
  const [seeded, setSeeded] = useState(key);
  if (key !== seeded) {
    setSeeded(key);
    setCustom(value.kind === "custom");
    setDates(draftDates(value));
    setRefused(null);
  }
  const shown = custom || value.kind === "custom" ? CUSTOM : value.preset;

  const apply = () => {
    const range = customRange(dates.from, dates.to);
    if ("refused" in range) {
      setRefused(range.refused);
      return;
    }
    setRefused(null);
    onChange({ kind: "custom", ...range });
  };

  return (
    <div className={`flex flex-wrap items-center gap-2 text-sm ${textMutedOnCanvas}`}>
      {}
      <span aria-hidden="true">Window</span>
      <MultiSelect
        emptyMessage="No window matches that."
        label="Window"
        marks={WINDOW_MARKS}
        mode="single"
        onOpenChange={setListOpen}
        onPick={(next) => {
          if (next === shown) return;
          if (!isPreset(next)) {
            setCustom(true);
            return;
          }
          setCustom(false);
          setRefused(null);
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
        <>
          <label className="flex items-center gap-1" htmlFor={`${id}-from`}>
            From
          </label>
          <input
            className={fieldClass}
            id={`${id}-from`}
            onChange={(event) => setDates({ ...dates, from: event.target.value })}
            type="date"
            value={dates.from}
          />
          <label className="flex items-center gap-1" htmlFor={`${id}-to`}>
            To
          </label>
          <input
            className={fieldClass}
            id={`${id}-to`}
            onChange={(event) => setDates({ ...dates, to: event.target.value })}
            type="date"
            value={dates.to}
          />
          <span className="text-xs">(UTC)</span>
          <button className={secondaryButtonCompact} onClick={apply} type="button">
            Apply
          </button>
          {refused === null ? null : (
            <p className={`basis-full text-xs ${dangerText}`} role="alert">
              {refused}
            </p>
          )}
        </>
      ) : null}
    </div>
  );
}
