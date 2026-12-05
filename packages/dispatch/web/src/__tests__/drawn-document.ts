import { expect } from "bun:test";
import { screen, waitFor, within } from "@testing-library/react";

import { DOCUMENT_DRAWN_ATTRIBUTE } from "../features/doc/DocumentView";

/** The document's article once its last batch has landed (`DOCUMENT_DRAWN_ATTRIBUTE`): the one
 *  in `scope` where a row names one, else the one on the page. */
export function drawnDocument(scope?: HTMLElement): Promise<HTMLElement> {
  return waitFor(() => {
    const article = (scope === undefined ? screen : within(scope)).getByRole("article", {
      name: "Document",
    });
    expect(article).toHaveAttribute(DOCUMENT_DRAWN_ATTRIBUTE, "true");
    return article;
  });
}
