import type { ExternalLink } from "@legion/contracts";
import type { ReactNode } from "react";
import { CappedGroup } from "../../components/CappedGroup";
import { pressClearanceMore } from "../../theme/shell-classes";
import { GitHubLink } from "./GitHubLink";

export function ChildLinks({ links }: { links: readonly ExternalLink[] }): ReactNode {
  if (links.length === 0) return null;
  return (
    <CappedGroup
      className={`flex min-w-0 max-w-full flex-wrap items-center gap-x-3 gap-y-1 ${pressClearanceMore}`}
      label="links"
      name="child-links"
    >
      {links.map((link) => (
        <span className="flex min-w-0 max-w-full items-center" key={link.url}>
          <GitHubLink link={link} />
        </span>
      ))}
    </CappedGroup>
  );
}
