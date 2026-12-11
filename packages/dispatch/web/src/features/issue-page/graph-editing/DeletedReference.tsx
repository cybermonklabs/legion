import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { pageChrome } from "../page-structure";
import { type DeletedReferenceFacts, deletedReferenceView } from "./graph-editing-model";

export interface DeletedReferenceProps extends DeletedReferenceFacts {
  readonly nodeId: string;
}

/** A gone node never exposes its old name. Its authorized history address is the link target,
 *  not an invented address or the node's current route (R20.35). */
export function DeletedReference({ nodeId, ...facts }: DeletedReferenceProps): ReactNode {
  const view = deletedReferenceView(facts);
  return (
    <span data-to={nodeId} {...pageChrome}>
      {view.kind === "link" ? (
        <Link className="underline underline-offset-2" to={view.href}>
          {view.words}
        </Link>
      ) : (
        view.words
      )}
    </span>
  );
}
