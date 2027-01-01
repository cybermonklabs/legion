import type { ReactNode } from "react";

import { pageQuietText } from "../../theme/shell-classes";
import { pageChrome } from "../issue-page/page-structure";

export function PartHeading({ children }: { readonly children: string }): ReactNode {
  return (
    <h2 className={`text-xs font-semibold ${pageQuietText}`} {...pageChrome}>
      {children}
    </h2>
  );
}
