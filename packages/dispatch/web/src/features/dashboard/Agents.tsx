import type { LegionIssueResponse } from "@legion/contracts";
import type { ReactNode } from "react";
import { pageInkText, pageMutedText } from "../../theme/shell-classes";
import { authorText, pageChrome } from "../issue-page/page-structure";
import { DASHBOARD_WORDS } from "../issue-page/page-words";
import { PartHeading } from "./PartHeading";
import { legionRuns } from "./phase-track";
import { agentsAtWork } from "./role-words";

export function Agents({ legion }: { legion: LegionIssueResponse | undefined }): ReactNode {
  if (!legionRuns(legion)) return null;
  const lines = agentsAtWork(legion.state.roles);
  return (
    <section aria-label={DASHBOARD_WORDS.parts.agents} className="space-y-2">
      <PartHeading>{DASHBOARD_WORDS.parts.agents}</PartHeading>
      <ul className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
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
