import { linkHoverText, linkText } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";
import { referenceTriggerProps } from "./reference-trigger";
import { parseNodeReference, referenceHref, shortForm } from "./routes";
import { WorkspaceLink } from "./WorkspaceLink";

/**
 * A `dispatch://` reference drawn as a link to what it names, with the preview the whole app
 * shows when a reader hovers it. The words are `label` when the caller knows a better name — a
 * block's own words, read from the reference graph — and the reference's short form otherwise.
 * A reference this app can route nowhere is drawn as the text it is, since there is nowhere to
 * go. `className` replaces the app's link colours where the surface draws links in colours of
 * its own (the issue page's, inside `NoTooltips`).
 */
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
  // A person has no page (R5), as has any reference whose path the gate refuses: the words
  // stand on their own, since there is nowhere for them to go.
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
