import type { ReactNode } from "react";

import { borderDefault, textMutedOnSurface, textPrimaryOnSurface } from "../../theme/classes";

/**
 * One named group of the issue page's sidebar (dispatch://INFRA-6758; the design's Part 2,
 * 11.2): a 12 px heading in sentence case, then its fields. Every group shows even when its
 * values are empty, so the reader learns where each field lives; a rule parts it from the next.
 */
export function SidebarGroup({
  children,
  id,
  title,
}: {
  children: ReactNode;
  id?: string;
  title: string;
}): ReactNode {
  return (
    <section
      aria-label={title}
      className={`flex min-w-0 flex-col gap-2 border-b pb-4 last:border-b-0 ${borderDefault}`}
      data-sidebar-group={title}
      id={id}
    >
      <h2 className={`text-xs leading-4 font-semibold ${textPrimaryOnSurface}`}>{title}</h2>
      {children}
    </section>
  );
}

/** One field of a group: its 12 px label, then its value as plain 14 px text beside it, or under
 *  it on a phone, so a long value never wraps in a narrow column. */
export function SidebarRow({ children, label }: { children: ReactNode; label: string }): ReactNode {
  return (
    <div
      className="grid min-w-0 grid-cols-[7rem_minmax(0,1fr)] items-start gap-x-3 max-[760px]:grid-cols-1 max-[760px]:gap-y-1"
      data-sidebar-row={label}
    >
      <span className={`pt-1 text-xs leading-4 ${textMutedOnSurface}`}>{label}</span>
      <div className={`flex min-w-0 flex-wrap items-center gap-2 text-sm ${textPrimaryOnSurface}`}>
        {children}
      </div>
    </div>
  );
}

/** An empty value, said in words ("None", "No one"), as the design language's field form says. */
export function EmptyValue({ children }: { children: string }): ReactNode {
  return <span className={textMutedOnSurface}>{children}</span>;
}
