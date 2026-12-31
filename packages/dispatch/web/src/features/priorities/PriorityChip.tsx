import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { badgePrimary, textMutedOnCanvas } from "../../theme/classes";
import { borderStrong, borderTransparent, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { orderLabel, priorityName } from "./priorities-model";
import { priorityPath } from "./priority-routes";

export function PriorityChip({
  id,
  inherited,
  place,
  title,
  titled = false,
}: {
  id: string;
  inherited: boolean;
  place: number | undefined;
  title: string | undefined;
  titled?: boolean;
}): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const label = place === undefined ? id : orderLabel(place - 1);
  const named = priorityName(id, place, title);
  const whole = title ?? id;
  const chip = `inline-flex min-h-5 items-center rounded-md border px-1 text-xs font-semibold tabular-nums whitespace-nowrap group-hover:underline ${
    inherited
      ? `border-dashed ${borderStrong} ${textMutedOnCanvas}`
      : `${borderTransparent} ${badgePrimary.bg} ${badgePrimary.text}`
  }`;
  return (
    <Link
      aria-label={
        inherited ? `${named}, ${page?.CONTROL_LABELS.advances_inherited ?? "inherited"}` : named
      }
      className={
        titled
          ? "group flex min-w-0 items-baseline gap-2"
          : "group inline-flex shrink-0 items-center max-md:relative max-md:min-w-0! max-md:after:absolute max-md:after:inset-y-0 max-md:after:left-1/2 max-md:after:w-11 max-md:after:-translate-x-1/2"
      }
      title={tooltips ? (inherited ? `${whole}, inherited from an issue above` : whole) : undefined}
      to={priorityPath(id)}
    >
      <span className={titled ? `shrink-0 ${chip}` : chip}>{label}</span>
      {}
      {titled && title !== undefined ? (
        <>
          {" "}
          <span className={`min-w-0 break-words group-hover:underline ${textSecondaryOnCanvas}`}>
            {title}
          </span>
        </>
      ) : null}
    </Link>
  );
}
