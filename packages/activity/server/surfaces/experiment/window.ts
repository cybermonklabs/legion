import { type Scope, SelectionError, type Window } from "../../../shared/contract";
import {
  experimentBounds,
  floorMillis,
  formatExperimentTime,
  nanosPerMs,
} from "../../../shared/experiment-window";
import { HttpError } from "../../http";
import type { ReadModel } from "../../model";
import { iso, type SelectionRead, withSelection } from "../../selection";

export type ExperimentRead = SelectionRead & {
  trims?: { fromTrimNs: number; toTrimNs: number };
};

/** The Experiment readers read only an exact window: their edge trims and 168-hour limit need one. */
export type ExperimentSelection = { scope: Scope; window: Window };

/** A whole-millisecond envelope finds the integral stored rows. Edge trims recover the exact window. */
export function withExperimentSelection<T>(
  model: ReadModel,
  selection: ExperimentSelection,
  read: (window: ExperimentRead) => T
): T {
  const { window } = selection;
  const bounds = experimentBounds(window);
  if (bounds === null)
    throw new SelectionError("Use a start time before the end time. Set both times in UTC.");
  if (bounds.to - bounds.from > 168n * 3_600_000n * nanosPerMs)
    throw new HttpError(
      400,
      "INVALID_QUERY",
      `The Experiment routes read at most 168 hours, and ${window.from} to ${window.to} is longer.`
    );
  if (bounds.from % nanosPerMs === 0n && bounds.to % nanosPerMs === 0n)
    return withSelection(model, selection, read);

  const envelope = {
    from: iso(Number(floorMillis(bounds.from))),
    to: iso(Number(-floorMillis(-bounds.to))),
  };
  return withSelection(model, { ...selection, window: envelope }, (selected) => {
    const first = BigInt(selected.from) * nanosPerMs;
    const last = BigInt(selected.to) * nanosPerMs;
    const from = bounds.from < first ? first : bounds.from;
    const to = bounds.to > last ? last : bounds.to;
    const available = { from: formatExperimentTime(from), to: formatExperimentTime(to) };
    const { receipt } = selected;
    receipt.window = available;
    for (const source of receipt.coverage)
      if (source.source === "read model" && source.state === "partial")
        source.detail = `The available window is ${available.from} to ${available.to}.`;
    return read({
      ...selected,
      trims: { fromTrimNs: Number(from - first), toTrimNs: Number(last - to) },
    });
  });
}
