import type { ReactNode, Ref } from "react";

import { pageQuietText } from "../../theme/shell-classes";
import { pageChrome } from "../issue-page/page-structure";

export function PartHeading({
  children,
  ref,
}: {
  readonly children: string;
  readonly ref?: Ref<HTMLHeadingElement>;
}): ReactNode {
  return (
    <h2
      className={`text-xs font-semibold outline-none ${pageQuietText}`}
      ref={ref}
      tabIndex={ref === undefined ? undefined : -1}
      {...pageChrome}
    >
      {children}
    </h2>
  );
}
