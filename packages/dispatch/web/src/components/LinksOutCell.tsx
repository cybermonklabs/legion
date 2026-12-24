import type { ReactNode } from "react";
import { textMutedOnCanvas } from "../theme/classes";
import { linkHoverText, linkText } from "../theme/shell-classes";

export interface LinkOut {
  readonly href: string;
  readonly label: string;
  readonly relation?: string;
}

export interface LinksOutCellProps {
  readonly links: readonly LinkOut[];
  readonly empty?: ReactNode;
}

function hostOf(href: string): string {
  try {
    return new URL(href).host;
  } catch {
    return "";
  }
}

export function LinksOutCell({ empty = "—", links }: LinksOutCellProps): ReactNode {
  if (links.length === 0) return <span className={textMutedOnCanvas}>{empty}</span>;
  return (
    <span className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
      {links.map(({ href, label, relation }) => {
        const detail = [relation ?? "", hostOf(href)].filter((part) => part !== "").join(" · ");
        return (
          <span className="flex min-w-0 items-baseline gap-1" key={`${relation ?? ""} ${href}`}>
            <a
              className={`truncate underline ${linkText} ${linkHoverText}`}
              href={href}
              rel="noreferrer"
              target="_blank"
            >
              {label}
            </a>
            {detail === "" ? null : (
              <span className={`truncate text-xs ${textMutedOnCanvas}`}>{detail}</span>
            )}
          </span>
        );
      })}
    </span>
  );
}
