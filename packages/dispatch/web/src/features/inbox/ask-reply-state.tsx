import type { ReactNode } from "react";

import type { ArtifactOwner } from "../../api/client";
import type { Ask } from "../../api/types";
import { useTooltips } from "../../components/tooltips";
import { pageInkText, pageLineBorder, pageQuietText } from "../../theme/shell-classes";
import type { DocumentOwner } from "../refs/routes";
import { useReplyDraftSelected } from "./reply-drafts";
import { UnsentText } from "./UnsentText";

export function askDocumentProject(
  ask: Pick<Ask, "anchor_artifact">,
  documentOwner: DocumentOwner | undefined
): string | undefined {
  return (documentOwner ?? ask.anchor_artifact)?.project;
}

export function askUploadOwner(
  ask: Pick<Ask, "anchor_artifact" | "issue_key">,
  documentOwner: DocumentOwner | undefined
): ArtifactOwner | undefined {
  if (ask.issue_key !== null) return { issue: ask.issue_key };
  const project = askDocumentProject(ask, documentOwner);
  return project === undefined ? undefined : { project };
}

export function takesReply(ask: Pick<Ask, "state">): boolean {
  return ask.state !== "open";
}

export function useUnsentReply(ask: Pick<Ask, "id" | "state">): string {
  const settled = takesReply(ask);
  return useReplyDraftSelected(ask.id, (draft) =>
    settled || !draft.writtenSettled || draft.text.trim() === "" ? "" : draft.text
  );
}

const UNSENT_REPLY_WHY =
  "This question opened again before you sent your reply, so it was not sent. Your text is here to copy.";

const ON_PAGE = {
  ink: pageInkText,
  quiet: pageQuietText,
  rule: pageLineBorder,
} as const;

export function UnsentBox({
  className,
  testId,
  text,
  why,
}: {
  className?: string;
  testId: string;
  text: string;
  why: string;
}): ReactNode {
  const tooltips = useTooltips();
  if (tooltips) {
    return <UnsentText className={className} testId={testId} text={text} why={why} />;
  }
  return (
    <div
      className={`rounded-xl border p-3 ${ON_PAGE.rule} ${className ?? ""}`}
      data-testid={testId}
    >
      <p className={`text-xs ${ON_PAGE.quiet}`}>{why}</p>
      <p
        className={`mt-1 max-w-full text-sm whitespace-pre-wrap [overflow-wrap:anywhere] ${ON_PAGE.ink}`}
      >
        {text}
      </p>
    </div>
  );
}

export function UnsentReply({ className, text }: { className?: string; text: string }): ReactNode {
  return (
    <div className={className} data-ask-unsent-reply="">
      <UnsentBox testId="ask-unsent-reply" text={text} why={UNSENT_REPLY_WHY} />
    </div>
  );
}
