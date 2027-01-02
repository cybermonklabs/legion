import type { IDCandidate } from "@legion/contracts";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { badgeLow, textMutedOnCanvas } from "../../theme/classes";
import {
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { DeletedBody, EditedMark } from "../refs/PostMarks";
import { PlainText } from "../refs/plain-text";
import { postDeletion } from "../refs/post-marks";
import { parseDispatchReference, referenceHref, shortForm } from "../refs/routes";
import { EMPTY_CUT } from "../refs/task-comments";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import type { ItemRoute } from "./useItemLanding";

const candidateNoun: Record<IDCandidate["kind"], string> = {
  artifact: "Document",
  ask: "Ask",
  block: "Block",
  comment: "Comment",
  message: "Message",
};

function ownerOf(candidate: IDCandidate): string | undefined {
  if (candidate.issue_key !== undefined && candidate.issue_key !== "") {
    return candidate.issue_key;
  }
  if (candidate.document === undefined || candidate.document === "") {
    return undefined;
  }
  const route = parseDispatchReference(candidate.document);
  return route === undefined ? candidate.document : shortForm(route);
}

export function ItemMatchList({
  candidates,
  route,
}: {
  candidates: readonly IDCandidate[];
  route: ItemRoute;
}): ReactNode {
  return (
    <section>
      <h1 className={`mb-2 text-xl font-semibold ${textPrimaryOnCanvas}`}>
        Several items match that link
      </h1>
      <p className={textSecondaryOnCanvas}>
        <code>{route.id}</code> names {candidates.length} items on {route.key}. Open the one you
        meant, or write more of the id.
      </p>
      <ul className="mt-4 space-y-3 text-sm">
        {candidates.map((candidate) => (
          <ItemMatch candidate={candidate} key={`${candidate.kind}:${candidate.id}`} />
        ))}
      </ul>
      <Link
        className={`mt-4 inline-block text-sm font-medium underline ${linkText} ${linkHoverText}`}
        to={`/issues/${route.key}`}
      >
        Back to {route.key}
      </Link>
    </section>
  );
}

function ItemMatch({ candidate }: { candidate: IDCandidate }): ReactNode {
  const reference = candidate.ref === "" ? undefined : parseDispatchReference(candidate.ref);
  const href = reference === undefined ? undefined : referenceHref(reference);
  const owner = ownerOf(candidate);
  const deleted = postDeletion(candidate);
  return (
    <li className="min-w-0">
      <div
        // biome-ignore lint/plugin/literal-style: a header without a reviewed design keeps its spacing (INFRA-8370 R3)
        className={`flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-xs ${textMutedOnCanvas}`}
      >
        <span
          className={`inline-flex min-h-5 items-center rounded-full px-2 font-medium ${badgeLow.bg} ${badgeLow.text}`}
        >
          {candidateNoun[candidate.kind]}
        </span>
        {owner === undefined ? null : (
          <span className="min-w-0 [overflow-wrap:anywhere]">{owner}</span>
        )}
        <EditedMark at={candidate.edited_at} deleted={deleted} />
      </div>
      {href === undefined ? null : (
        <Link
          className={`block min-w-0 [overflow-wrap:anywhere] ${linkText} ${linkHoverText}`}
          to={href}
        >
          {deleted !== null ? (
            <DeletedBody deleted={deleted} />
          ) : candidate.kind === "artifact" ? (
            candidate.first_line || candidate.id
          ) : (
            <PlainText
              taskComments={EMPTY_CUT}
              markdown={candidate.first_line}
              source={textSourceOf(
                textSourceKind(candidate.kind),
                candidate.id,
                candidate.issue_key,
                candidate.question_document,
                undefined
              )}
              surface="item-match-first-line"
              tree={candidate.first_line_tree}
            >
              {}
              {(line) => (line ?? candidate.first_line) || candidate.id}
            </PlainText>
          )}
        </Link>
      )}
    </li>
  );
}
