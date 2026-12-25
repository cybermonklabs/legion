import type { ReactNode } from "react";

import { linkHoverText, linkText } from "../../theme/shell-classes";
import { referenceTriggerProps } from "./reference-trigger";
import { parseNodeReference, referenceHref, shortForm } from "./routes";
import { WorkspaceLink } from "./WorkspaceLink";

export function ReferenceLink({
  className = `underline ${linkText} ${linkHoverText}`,
  label,
  reference,
  testId,
}: {
  className?: string;
  label?: string;
  reference: string;
  testId?: string;
}): ReactNode {
  const route = parseNodeReference(reference);
  if (route === undefined) {
    return <span data-testid={testId}>{reference}</span>;
  }
  const words = label ?? shortForm(route);
  const href = referenceHref(route);
  if (href === undefined) {
    return <span data-testid={testId}>{words}</span>;
  }
  return (
    <WorkspaceLink
      {...referenceTriggerProps(route)}
      className={className}
      data-testid={testId}
      to={href}
    >
      {words}
    </WorkspaceLink>
  );
}
