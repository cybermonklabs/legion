import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { projectAccessQuery } from "../api/queries";
import {
  borderDefault,
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
  card,
  textPrimaryOnCanvas,
} from "../theme/shell-classes";
import { usePageWords } from "./tooltips";

const shape =
  "inline-flex h-6 shrink-0 items-center rounded-full border px-3 text-xs font-semibold whitespace-nowrap";

export function PrivacyBadge({ project }: { project: string }): ReactNode {
  const page = usePageWords();
  const access = useQuery(projectAccessQuery(project)).data;
  if (access?.visibility !== "private") return null;
  const going = access.closing !== undefined;
  return (
    <span
      className={`${shape} ${
        going
          ? `${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`
          : `${borderDefault} ${card} ${textPrimaryOnCanvas}`
      }`}
      {...page?.pageChrome}
    >
      {going ? "Going private" : "Private"}
    </span>
  );
}
