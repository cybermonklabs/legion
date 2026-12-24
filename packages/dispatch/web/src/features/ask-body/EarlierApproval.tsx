import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo, useState } from "react";

import { comparedTexts } from "../../api/artifact-version";
import { api } from "../../api/client";
import type { AskApproval } from "../../api/types";
import { ChevronIcon, DisclosureToggle } from "../../components/DisclosureToggle";
import { InboxOpenTextBox } from "../../components/InboxOpenTextBox";
import { useTooltips } from "../../components/tooltips";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { pageFailedText } from "../../theme/classes";
import { dangerText, pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { ChangeView } from "../doc/ChangeView";
import { cutDecisionBlocks } from "../doc/decision-blocks";
import { WRAPPING_NAME_CLASS } from "../refs/byline-classes";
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
  const wordsBox = useInboxOpenElementTiming();
  const { approved } = approval;
  if (approved === undefined) {
    return null;
  }
  const label = diffOpen ? ASK_APPROVAL_WORDS.hide_diff : ASK_APPROVAL_WORDS.show_diff;
  const words = (
    <>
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
    </>
  );
  return (
    <div className={`mt-1 text-xs ${tones.quiet}`}>
      <p {...marks?.pageChrome}>
        {wordsBox === undefined ? (
          words
        ) : (
          <InboxOpenTextBox
            attributes={{ "data-earlier-approval": "" }}
            className={WRAPPING_NAME_CLASS}
            identifier={wordsBox}
            shows={[String(approved.version), approved.at]}
          >
            {words}
          </InboxOpenTextBox>
        )}
        <AskAgent actor={approved.by} agentNames={agentNames} inline marks={marks} />
      </p>
      {palette === "page" ? (
        // biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged
        <button
          aria-expanded={diffOpen}
          className={`flex min-h-11 items-center gap-1 text-sm font-medium ${tones.quiet}`}
          onClick={() => setDiffOpen((open) => !open)}
          type="button"
          {...marks?.pageChrome}
        >
          {label}
          <ChevronIcon expanded={diffOpen} />
        </button>
      ) : (
        ownPart(
          marks,
          <DisclosureToggle
            expanded={diffOpen}
            label={label}
            onToggle={() => setDiffOpen((open) => !open)}
            textClassName={tones.quiet}
          />
        )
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
