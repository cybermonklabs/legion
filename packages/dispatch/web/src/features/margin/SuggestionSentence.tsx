import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Fragment, type ReactNode } from "react";
import { Link, useLocation } from "react-router-dom";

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
import { buildProjectPath, conversationIsTree, inConversationTree } from "../refs/page-routes";
import { ReferenceHostIs } from "../refs/reference-host";
import { commentInDocument, documentAddress, OPEN_IN_DOCUMENT } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { type MarkedSentence, unseenAsSpaces, useDocumentOpen } from "./open-sentences";
import type { MarginOwner } from "./useMarginItems";

const isUnseen = (text: string) => unseenAsSpaces(text).trim() === "";
const withoutLineBreaks = (text: string) => text.replaceAll("\n", "");
const withSpacesForLineBreaks = (text: string) =>
  text.replace(/[ \t\n]+/g, (run) => (run.includes("\n") ? " " : run));

function characterCode(character: string): string {
  const code = character.codePointAt(0) ?? 0;
  return `U+${code.toString(16).toUpperCase().padStart(4, "0")}`;
}

function Unseen({ text }: { readonly text: string }): ReactNode {
  if (text === "") return <span className="sr-only">white space</span>;
  return [...text.matchAll(/ +|[^ ]+/gu)].map(({ 0: run, index: at }) => (
    <Fragment key={at}>
      {at === 0 ? null : " "}
      {run.startsWith(" ") ? (
        <>
          <span aria-hidden="true">{"␣".repeat(run.length)}</span>
          <span className="sr-only">white space</span>
        </>
      ) : (
        Array.from(run, characterCode).join(" ")
      )}
    </Fragment>
  ));
}

function newWords(
  { atBlockEdge, inCodeBlock, kind, marked }: MarkedSentence,
  { replace_with }: Suggestion
): string {
  if (kind === "insert") return marked;
  const written = replace_with.replace(/\r\n?/g, "\n");
  if (inCodeBlock) return atBlockEdge ? written.slice(0, endBefore(written, "\n")) : written;
  const from = written.search(/[^ \t\n]/);
  if (from < 0) return atBlockEdge ? "" : withoutLineBreaks(written);
  const to = endBefore(written, " \t\n");
  return (
    withoutLineBreaks(written.slice(0, from)) +
    written.slice(from, to) +
    withoutLineBreaks(written.slice(to))
  );
}

function endBefore(text: string, trailing: string): number {
  let end = text.length;
  while (end > 0 && trailing.includes(text.charAt(end - 1))) end -= 1;
  return end;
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
  const { after, before, inCodeBlock, kind, marked } = sentence;
  const comes = newWords(sentence, suggestion);
  const inLine = (text: string) => (inCodeBlock ? text : withSpacesForLineBreaks(text));
  const unseen = (text: string) => <Unseen text={inCodeBlock ? text : withoutLineBreaks(text)} />;
  return (
    <span
      className={`block font-sans text-sm wrap-anywhere whitespace-pre-wrap ${textPrimaryOnSurface}`}
      id={id}
      {...{ elementtiming: firstText ? elementtiming : undefined }}
    >
      {inLine(before)}
      {kind === "insert" ? null : (
        <>
          <span className="sr-only">removed </span>
          <del className={`${suggestionRemovedBg} ${suggestionRemovedText}`}>
            {isUnseen(marked) ? unseen(marked) : inLine(marked)}
          </del>
          {comes === "" ? null : " "}
        </>
      )}
      {comes === "" ? null : (
        <>
          <span className="sr-only">added </span>
          <ins className={`${suggestionAddedBg} ${suggestionAddedText}`}>
            {isUnseen(comes) ? (
              unseen(comes)
            ) : (
              <ReferenceHostIs host="diff">
                <MarkdownBody
                  markdown={inLine(comes)}
                  surface="margin-suggestion-diff"
                  taskComments={WHOLE_TEXT}
                  variant="inline"
                />
              </ReferenceHostIs>
            )}
          </ins>
        </>
      )}
      {inLine(after)}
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
  const { search } = useLocation();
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
  const namesItsPage = owner.kind === "issue" && (page === "outline" || conversationIsTree(search));
  return (
    <Link className={className} to={namesItsPage ? inConversationTree(address) : address}>
      {OPEN_IN_DOCUMENT}
    </Link>
  );
}
