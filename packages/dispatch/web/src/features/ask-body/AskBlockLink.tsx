import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { isDecisionAsk } from "../inbox/ask-decision";
import type { OwnedAsk } from "../inbox/ask-name";
import { blockFragment } from "../refs/block-reference";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { ASK_LINK_WORDS } from "./ask-body-words";

/** "Open in document" of a question asked in a document's block: a link to the block. `className`
 *  is its look, which the card gives it: the design language's ghost control, as every other
 *  control of the card is, where it stood as plain ink. */
export function AskBlockLink({ ask, className }: { ask: OwnedAsk; className?: string }): ReactNode {
  if (!isDecisionAsk(ask)) {
    return null;
  }
  const fragment = blockFragment(ask.block_id);
  if (ask.issue_key !== null) {
    const route = ask.block_artifact.primary
      ? buildIssuePath({ key: ask.issue_key, kind: "spec" })
      : buildIssuePath({ key: ask.issue_key, kind: "artifact", slug: ask.block_artifact.slug });
    return (
      <Link className={className} to={`${route}${fragment}`}>
        {ASK_LINK_WORDS.open_in_document}
      </Link>
    );
  }
  if (ask.document !== undefined) {
    return (
      <Link
        className={className}
        to={`${buildProjectPath({ kind: "document", project: ask.document.project, slug: ask.document.slug })}${fragment}`}
      >
        {ASK_LINK_WORDS.open_in_document}
      </Link>
    );
  }
  return null;
}
