import { DisclosureButton } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo, useState } from "react";

import { comparedTexts } from "../../api/artifact-version";
import { api } from "../../api/client";
import type { AskApproval } from "../../api/types";
import { useTooltips } from "../../components/tooltips";
import { pageFailedText } from "../../theme/classes";
import { dangerText, pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { ChangeView } from "../doc/ChangeView";
import { cutDecisionBlocks } from "../doc/decision-blocks";
import { AskAgent } from "./ask-agent";
import { ASK_APPROVAL_WORDS } from "./ask-body-words";
import { type AskPalette, authored, ownPart, type TextMarks } from "./ask-text";

const TONES = {
  main: { failed: dangerText, quiet: textMutedOnSurface },
  page: { failed: pageFailedText, quiet: pageQuietText },
} as const;

function ApprovedChangeView({
  approvedVersion,
  artifactId,
  marks,
  palette,
  version,
}: {
  approvedVersion: number;
  artifactId: string;
  marks: TextMarks | undefined;
  palette: AskPalette;
  version: number;
}): ReactNode {
  const tones = TONES[palette];
  const before = useQuery({
    queryKey: ["artifact", artifactId, "version", approvedVersion],
    queryFn: () => api.getArtifactVersion(artifactId, approvedVersion),
  });
  const after = useQuery({
    queryKey: ["artifact", artifactId, "version", version],
    queryFn: () => api.getArtifactVersion(artifactId, version),
  });
  const compared = comparedTexts(before, after);
  const beforeMarkdown = typeof compared === "string" ? undefined : compared.before;
  const afterMarkdown = typeof compared === "string" ? undefined : compared.after;
  const cut = useMemo(
    () =>
      beforeMarkdown === undefined || afterMarkdown === undefined
        ? undefined
        : { after: cutDecisionBlocks(afterMarkdown), before: cutDecisionBlocks(beforeMarkdown) },
    [afterMarkdown, beforeMarkdown]
  );
  if (compared === "failed") {
    return (
      <p className={`text-sm ${tones.failed}`} {...marks?.pageChrome}>
        {ASK_APPROVAL_WORDS.diff_failed}
      </p>
    );
  }
  if (cut !== undefined) {
    const view = <ChangeView after={cut.after} before={cut.before} />;
    return marks === undefined ? (
      view
    ) : (
      <div className="contents" {...marks.authorText}>
        {view}
      </div>
    );
  }
  return (
    <p className={`text-sm ${tones.quiet}`} {...marks?.pageChrome}>
      {ASK_APPROVAL_WORDS.diff_loading}
    </p>
  );
}

export function EarlierApproval({
  agentNames = "live",
  approval,
  marks,
  palette = "main",
}: {
  agentNames?: AgentNames;
  approval: AskApproval;
  marks?: TextMarks;
  palette?: AskPalette;
}): ReactNode {
  const [diffOpen, setDiffOpen] = useState(false);
  const tooltips = useTooltips();
  const tones = TONES[palette];
  const { approved } = approval;
  if (approved === undefined) {
    return null;
  }
  const label = diffOpen ? ASK_APPROVAL_WORDS.hide_diff : ASK_APPROVAL_WORDS.show_diff;
  return (
    <div className={`mt-1 text-xs ${tones.quiet}`}>
      <p {...marks?.pageChrome}>
        {`${ASK_APPROVAL_WORDS.approved.at_version} `}
        {authored(marks, approved.version)}
        {` ${ASK_APPROVAL_WORDS.approved.on}`}{" "}
        <time
          dateTime={approved.at}
          title={tooltips ? approved.at : undefined}
          {...marks?.authorText}
        >
          {approved.at.slice(0, 10)}
        </time>{" "}
        {`${ASK_APPROVAL_WORDS.approved.by} `}
        <AskAgent actor={approved.by} agentNames={agentNames} inline marks={marks} />
      </p>
      {ownPart(
        marks,
        <div className="flex min-h-11 items-center text-sm font-medium">
          <DisclosureButton dense onClick={() => setDiffOpen((open) => !open)} open={diffOpen}>
            {label}
          </DisclosureButton>
        </div>
      )}
      {diffOpen ? (
        <ApprovedChangeView
          approvedVersion={approved.version}
          artifactId={approval.artifact_id}
          marks={marks}
          palette={palette}
          version={approval.version}
        />
      ) : null}
    </div>
  );
}
