import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { lateEndings } from "../../../__tests__/late-endings";
import { refusedBeforeKey } from "../../../__tests__/refused-before-key";
import { stoppedWriteNote } from "../../writes/keyed-write";
import { refusedNote } from "../../writes/useKeyedWrite";
import { IssueStatusNotes } from "./IssueStatusNotes";

const said = (refusal: Error) => {
  const view = render(
    <IssueStatusNotes
      issueKey="CORE-1"
      noteClassName=""
      statusMove={{ question: undefined, refusal }}
    />
  );
  try {
    return screen.getByRole("alert").textContent;
  } finally {
    view.unmount();
  }
};

test.each(lateEndings)("a status %s says that it may have been saved", (_ending, { stopped }) => {
  expect(said(stopped)).toBe(
    stoppedWriteNote("the new status of CORE-1", "saved", {
      anew: "Picking the status again sends it as a new write.",
      stopped,
    })
  );
});

test("a status that Dispatch refused says why, and no doubt", () => {
  const refusal = refusedBeforeKey();
  expect(said(refusal)).toBe(refusedNote("change the status of CORE-1", refusal));
});
