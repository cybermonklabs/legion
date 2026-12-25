import { hours } from "../../shared/timeline";

export { hours };

const count = new Intl.NumberFormat();

/** Hours for a narrow table cell: whole hours from 100 h, so the value fits with no digit cut. */
export function cellHours(ms: number) {
  return ms >= 360_000_000 ? `${count.format(Math.round(ms / 3_600_000))} h` : hours(ms);
}
