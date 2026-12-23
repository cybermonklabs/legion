import { expect, spyOn } from "bun:test";
import { screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { renderWithQueries } from "../../__tests__/query-provider";
import { test } from "../../__tests__/unmounting-test";
import { api } from "../../api/client";
import { useBlockQuestion } from "./block-question";
import { RetiredContext } from "./early-decision";

const DOCUMENT = "artifact-1";
const MARKDOWN = ":::ask{#ship_it}\nShip it?\n\n- Yes\n- No\n:::\n";

/** The decision's question as its card reads it from the block's document. */
function CardQuestion(): ReactNode {
  return <p>{useBlockQuestion({ block_artifact: { id: DOCUMENT }, block_id: "ship_it" })}</p>;
}

test("a retired document's current text and its decision's question send one read of the document", async () => {
  const text = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue({
    blocks: [{ from: 0, id: "ship_it", to: MARKDOWN.lastIndexOf(":::") + 3, type: "ask" }],
    markdown: MARKDOWN,
  } as never);
  try {
    renderWithQueries(
      <>
        <RetiredContext
          artifactId={DOCUMENT}
          blockId="ship_it"
          hold={() => undefined}
          holdQuestion={() => undefined}
          item="ask-1"
        />
        <CardQuestion />
      </>
    );
    await screen.findByText("Ship it?");
    expect(text).toHaveBeenCalledTimes(1);
  } finally {
    text.mockRestore();
  }
});
