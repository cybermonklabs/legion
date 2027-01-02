import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { heldIssueQuery } from "../../api/queries";
import type { Comment, Suggestion } from "../../api/types";
import { useTurnFirstScreen } from "../../components/turn-first-screen";
import {
  suggestionAddedBg,
  suggestionAddedText,
  suggestionRemovedBg,
  suggestionRemovedText,
  textPrimaryOnSurface,
} from "../../theme/classes";
import { linkText } from "../../theme/shell-classes";
import { useIssuePageChoice } from "../issue-page/choice";
import { MarkdownBody } from "../refs/MarkdownBody";
import { buildProjectPath, inConversationTree } from "../refs/page-routes";
import { ReferenceHostIs } from "../refs/reference-host";
import { commentInDocument, documentAddress, OPEN_IN_DOCUMENT } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { type MarkedSentence, useDocumentOpen } from "./open-sentences";
import type { MarginOwner } from "./useMarginItems";

const isWhiteSpace = (text: string) => text.trim() === "";
const withoutLineBreaks = (text: string) => text.replaceAll("\n", "");

function WhiteSpace({ text }: { readonly text: string }): ReactNode {
  return (
    <>
      <span aria-hidden="true">{"␣".repeat(withoutLineBreaks(text).length)}</span>
      <span className="sr-only">white space</span>
    </>
  );
}

function newWords(
  { atBlockEdge, kind, marked }: MarkedSentence,
  { replace_with }: Suggestion
): string {
  if (kind === "insert") return marked;
  if (/[^ \t\n]/.test(replace_with)) return replace_with;
  return atBlockEdge ? "" : withoutLineBreaks(replace_with);
}

export function SuggestionSentence({
  firstText = false,
  id,
  sentence,
  suggestion,
}: {
  readonly firstText?: boolean;
  readonly id: string;
  readonly sentence: MarkedSentence;
  readonly suggestion: Suggestion;
}): ReactNode {
  const { elementtiming } = useTurnFirstScreen();
  const { after, before, kind, marked } = sentence;
  const comes = newWords(sentence, suggestion);
  return (
    <span
      className={`block font-sans text-sm wrap-anywhere ${textPrimaryOnSurface}`}
      id={id}
      {...{ elementtiming: firstText ? elementtiming : undefined }}
    >
      {before}
      {kind === "insert" ? null : (
        <>
          <span className="sr-only">removed </span>
          <del className={`${suggestionRemovedBg} ${suggestionRemovedText}`}>
            {isWhiteSpace(marked) ? <WhiteSpace text={marked} /> : marked}
          </del>
          {comes === "" ? null : " "}
        </>
      )}
      {comes === "" ? null : (
        <>
          <span className="sr-only">added </span>
          <ins className={`${suggestionAddedBg} ${suggestionAddedText}`}>
            {isWhiteSpace(comes) ? (
              <WhiteSpace text={comes} />
            ) : (
              <ReferenceHostIs host="diff">
                <MarkdownBody
                  markdown={comes}
                  surface="margin-suggestion-diff"
                  taskComments={WHOLE_TEXT}
                  variant="inline"
                />
              </ReferenceHostIs>
            )}
          </ins>
        </>
      )}
      {after}
    </span>
  );
}

export function SuggestionDocumentLink({
  className = `text-sm ${linkText}`,
  comment,
  owner,
}: {
  readonly className?: string;
  readonly comment: Pick<Comment, "anchor" | "id" | "issue_key">;
  readonly owner: MarginOwner;
}): ReactNode {
  const queryClient = useQueryClient();
  const open = useDocumentOpen(comment.anchor?.artifact_id);
  const [page] = useIssuePageChoice();
  const issue = useQuery({
    ...heldIssueQuery(queryClient, comment.issue_key ?? undefined),
    enabled: false,
  });
  const item = commentInDocument(comment);
  const address =
    owner.kind === "document"
      ? buildProjectPath({
          item: { id: comment.id, kind: "comment" },
          kind: "document",
          project: owner.project,
          slug: owner.slug,
        })
      : item === undefined
        ? undefined
        : documentAddress(item, issue.data?.artifacts);
  if (open || address === undefined) return null;
  return (
    <Link className={className} to={page === "outline" ? inConversationTree(address) : address}>
      {OPEN_IN_DOCUMENT}
    </Link>
  );
}
