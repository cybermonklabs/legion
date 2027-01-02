import { ChipLink, ChipText } from "@legion/design/ui";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { textSecondaryOnCanvas } from "../../theme/shell-classes";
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
  const tone = inherited ? "draft" : "info";
  const words = {
    "aria-label": inherited
      ? `${named}, ${page?.CONTROL_LABELS.advances_inherited ?? "inherited"}`
      : named,
    title: inherited ? `${whole}, inherited from an issue above` : whole,
  };
  if (!titled || title === undefined) {
    return (
      <ChipLink
        {...words}
        label={label}
        render={<Link to={priorityPath(id)} />}
        room="target"
        tone={tone}
      />
    );
  }
  return (
    <Link
      {...words}
      className="group flex min-w-0 items-baseline gap-2"
      title={tooltips ? words.title : undefined}
      to={priorityPath(id)}
    >
      <ChipText label={label} tone={tone} />{" "}
      <span className={`min-w-0 break-words group-hover:underline ${textSecondaryOnCanvas}`}>
        {title}
      </span>
    </Link>
  );
}
