import type { ReactNode } from "react";

import { pageQuietText } from "../../theme/classes";
import { pageChrome } from "./page-structure";
import { loadingSentence } from "./page-words";

/** The line a view draws while a read it needs is out (`ViewLoadingLine`). */
export const VIEW_LOADING = "[data-view-loading]";

/**
 * What a view draws in its place while a read it needs has no answer yet (part N's R19): one
 * line in the page's quiet text that names each read still out, in the view's order, "Loading
 * the plan and the spec…", so the view is never blank while it waits. It is a status the screen
 * reader says, drawn over the view's tree and never in it, as a failed read's line is
 * (`FailedReadLine`): a status inside a tree would break the tree's own structure of rows. A
 * view draws it only while no read stands failed, since the failed line with its Retry is then
 * what the reader acts on, and never for a read that holds an answer and is read again.
 *
 * `names` are the words each view holds for its reads (`VIEW_LOADING_LINES`), each read still
 * out once and none that has answered.
 */
export function ViewLoadingLine({ names }: { names: readonly string[] }): ReactNode {
  return (
    <p
      className={`py-1 text-sm leading-5 ${pageQuietText}`}
      data-view-loading=""
      role="status"
      {...pageChrome}
    >
      {loadingSentence(names)}
    </p>
  );
}
