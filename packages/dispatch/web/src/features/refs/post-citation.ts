import type { Actor, ReferenceTarget } from "@legion/contracts";
import type { AgentText } from "./AgentName";
import { routeItem } from "./block-reference";
import { deletedLineText, editedName, type PostDeletion } from "./post-marks";
import type { DispatchReferenceRoute } from "./routes";
import { referenceTargetKind } from "./target-id";

export type AskPartType = NonNullable<ReferenceTarget["ask_part"]>;

export interface CitedPost {
  readonly author?: Actor;
  readonly askPart?: AskPartType;
  readonly documentName?: string;
}

const CITATION_WORDS = Object.freeze({
  answer: "answer",
  ask: "question",
  by: "by",
  comment: "comment",
  comment_block: "block of a comment",
  message: "message",
  message_block: "block of a message",
} as const);

interface CitationFacts {
  readonly author?: string | undefined;
  readonly askPart?: AskPartType | undefined;
  readonly deletedLine?: string | undefined;
  readonly documentName?: string | undefined;
  readonly edited?: boolean | undefined;
}

function citedKind(
  route: DispatchReferenceRoute,
  askPart: AskPartType | undefined
): string | undefined {
  const item = routeItem(route);
  if (item === undefined) return undefined;
  if (referenceTargetKind(route) !== "block") return CITATION_WORDS[item.kind];
  switch (item.kind) {
    case "ask":
      return askPart === "answer" ? CITATION_WORDS.answer : CITATION_WORDS.ask;
    case "comment":
      return CITATION_WORDS.comment_block;
    case "message":
      return CITATION_WORDS.message_block;
  }
}

export function citesPost(route: DispatchReferenceRoute | undefined): boolean {
  return route !== undefined && citedKind(route, undefined) !== undefined;
}

function postCitation(route: DispatchReferenceRoute, facts: CitationFacts): string | undefined {
  const kind = citedKind(route, facts.askPart);
  if (kind === undefined) return undefined;
  const owner =
    route.kind === "document"
      ? facts.documentName === undefined || facts.documentName === ""
        ? route.project
        : facts.documentName
      : "key" in route
        ? route.key
        : undefined;
  if (owner === undefined) return undefined;
  const author = facts.author?.trim() ?? "";
  const citation = `${owner} · ${kind}${author === "" ? "" : ` ${CITATION_WORDS.by} ${author}`}`;
  return facts.deletedLine === undefined
    ? editedName(citation, facts.edited === true)
    : `${citation} · ${facts.deletedLine}`;
}

export function citedPostName(
  route: DispatchReferenceRoute,
  cited: CitedPost | undefined,
  text: Pick<AgentText, "author" | "label">,
  { deleted, edited = false }: { deleted?: PostDeletion | null; edited?: boolean } = {}
): string | undefined {
  return postCitation(route, {
    askPart: cited?.askPart,
    author: cited?.author === undefined ? undefined : text.author(cited.author),
    deletedLine:
      deleted === undefined || deleted === null ? undefined : deletedLineText(deleted, text),
    documentName: cited?.documentName,
    edited,
  });
}
