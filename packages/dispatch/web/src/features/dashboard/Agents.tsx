import type { ReactNode } from "react";

import type { LegionIssueResponse } from "../../api/types";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { authorText, pageChrome } from "../issue-page/page-structure";
import { DASHBOARD_WORDS } from "../issue-page/page-words";
import { legionRuns } from "./phase-track";
import { agentsAtWork } from "./role-words";

/**
 * Dashboard's fourth part (dispatch://INFRA-5702/spec#b-r-agents): for an issue Legion runs, each
 * role of its Legion state that holds a claim, in the order the state gives, with its claim state
 * in the role words. A `retired` claim is not listed, and an issue Legion does not run draws none
 * of it.
 */
export function Agents({ legion }: { legion: LegionIssueResponse | undefined }): ReactNode {
  if (!legionRuns(legion)) return null;
  const lines = agentsAtWork(legion.state.roles);
  return (
    <section aria-label={DASHBOARD_WORDS.parts.agents} className="space-y-2">
      <h2
        // Sentence case: the design language draws no word in capitals (the design's Part 3,
        // 15.1; the triage's item 46).
        className={`text-xs font-semibold ${pageQuietText}`}
        data-dashboard-heading=""
        {...pageChrome}
      >
        {DASHBOARD_WORDS.parts.agents}
      </h2>
      <ul className="flex flex-wrap gap-x-5 gap-y-1 text-sm">
        {lines.map((line, index) => (
          // biome-ignore lint/suspicious/noArrayIndexKey: nothing holds a state to one line per role
          <li key={`${line.role}-${index}`} {...pageChrome}>
            <span className={`font-medium ${pageInkText}`} {...authorText}>
              {line.role}
            </span>{" "}
            <span className={pageMutedText}>{line.words}</span>
          </li>
        ))}
      </ul>
    </section>
  );
}
