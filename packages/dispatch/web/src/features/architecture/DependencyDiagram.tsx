import type { MouseEventHandler, ReactNode } from "react";
import { useId } from "react";
import { Link } from "react-router-dom";
import { textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  borderStrong,
  linkHoverText,
  linkText,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import type { DependencyTarget } from "./logic/architecture-model";

export interface ComponentLinkProps {
  readonly onClick: MouseEventHandler<HTMLAnchorElement>;
  readonly to: string;
}

export type DependencyDirection = "in" | "out";

export function dependencyLinkKey(direction: DependencyDirection, id: string): string {
  return `${direction} ${id}`;
}

const dependencyDashes = { build: undefined, runtime: "4 3", unspecified: "1 3" };

export function DependencyDiagram({
  componentLink,
  dependencies,
  direction,
  title,
}: {
  componentLink: (id: string, direction: DependencyDirection) => ComponentLinkProps;
  dependencies: readonly DependencyTarget[];
  direction: DependencyDirection;
  title: string;
}): ReactNode {
  if (dependencies.length === 0) return <span className={textMutedOnSurface}>Nothing</span>;
  const label = direction === "out" ? `${title} depends on` : `${title} is used by`;
  return (
    <figure aria-label={label} className="max-w-lg">
      <div
        className={`w-fit max-w-full rounded-lg border px-3 py-2 font-medium [overflow-wrap:anywhere] ${borderStrong} ${surfaceMutedBg} ${textPrimaryOnSurface}`}
      >
        {title}
      </div>
      <ul aria-label={label} className="ml-3">
        {dependencies.map((dependency) => (
          <DependencyBranch
            componentLink={componentLink}
            dependency={dependency}
            direction={direction}
            key={dependency.id}
          />
        ))}
      </ul>
    </figure>
  );
}

const shafts: Record<DependencyDirection, string> = { in: "M1 6h27", out: "M0 6h27" };

const arrowHeads: Record<DependencyDirection, string> = {
  in: "m6 2-5 4 5 4",
  out: "m22 2 5 4-5 4",
};

function DependencyBranch({
  componentLink,
  dependency,
  direction,
}: {
  componentLink: (id: string, direction: DependencyDirection) => ComponentLinkProps;
  dependency: DependencyTarget;
  direction: DependencyDirection;
}): ReactNode {
  const kindId = useId();
  const { id, kind, title } = dependency;
  return (
    <li
      className={`relative grid grid-cols-[1.75rem_minmax(0,1fr)] items-center before:absolute before:inset-y-0 before:left-0 before:border-l before:border-current last:before:bottom-1/2 ${textSecondaryOnSurface}`}
    >
      <svg
        aria-hidden="true"
        className="pointer-events-none h-3 w-7"
        fill="none"
        stroke="currentColor"
        strokeWidth="1.5"
        viewBox="0 0 28 12"
      >
        <path d={shafts[direction]} strokeDasharray={dependencyDashes[kind ?? "unspecified"]} />
        <path d={arrowHeads[direction]} />
      </svg>
      <div className={`my-1 min-w-0 rounded-lg border ${borderDefault} ${surfaceBg}`}>
        {title === undefined ? (
          <code
            className="block px-3 py-2 text-xs [overflow-wrap:anywhere]"
            title="Not in the current model"
          >
            {id}
          </code>
        ) : (
          <Link
            aria-describedby={kindId}
            className={`flex min-h-11 items-center rounded-lg px-3 py-2 font-medium ${linkText} ${linkHoverText}`}
            data-dependency-link={dependencyLinkKey(direction, id)}
            {...componentLink(id, direction)}
          >
            <span className="min-w-0 [overflow-wrap:anywhere]">{title}</span>
          </Link>
        )}
        <span className="block px-3 pb-2 text-xs" id={kindId}>
          {kind ?? "Kind unspecified"}
        </span>
      </div>
    </li>
  );
}
