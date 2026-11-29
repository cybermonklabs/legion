import { expect, test } from "bun:test";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect, useState } from "react";
import { Link, MemoryRouter, useLocation, useNavigate } from "react-router-dom";

import { type ChipRecord, useChipRecord } from "./chip-return";
import { escapeWayBack, useFollowWayBack, useReturnFocus } from "./document-address";

/**
 * The page's record of a chip's follow to a document of the issue (part N's R1, R2, the plan's
 * location table): `RowText.tsx` follows a chip in place with no state, so the page's root hears
 * the press and records the row that held the chip, its `href`, which of the row's links to that
 * `href` it is, and the address it was pressed at, for the document's way back, which puts the
 * focus back on that chip.
 */

/** What the record reads at the location the router holds, as the case asks for it. */
let recorded: () => ChipRecord | undefined = () => undefined;

/** The page's root around a row of the outline that holds `to` as a chip, at the address the
 *  router holds, with that address drawn, and Back. */
function Page({ to }: { to: string }): ReactNode {
  recorded = useChipRecord("CORE-1");
  const { hash, pathname, search } = useLocation();
  const navigate = useNavigate();
  return (
    <div data-issue-page="">
      <output data-testid="where">{`${pathname}${search}${hash}`}</output>
      <div data-node-id="head-b" data-node-row="" data-row-key="head-b">
        The words of head-b, which cite <Link to={to}>the notes</Link>.
      </div>
      <button onClick={() => navigate(-1)} type="button">
        Back
      </button>
    </div>
  );
}

function drawPage(to: string) {
  return render(
    <MemoryRouter initialEntries={["/issues/CORE-1/conversation?comment=head-b"]}>
      <Page to={to} />
    </MemoryRouter>
  );
}

test("a chip's follow to a document records its row, its href and its address", async () => {
  const user = userEvent.setup();
  const view = drawPage("/issues/CORE-1/artifacts/notes-md#b-intro");
  try {
    await user.click(screen.getByRole("link", { name: "the notes" }));
    await waitFor(() =>
      expect(screen.getByTestId("where")).toHaveTextContent(
        "/issues/CORE-1/artifacts/notes-md#b-intro"
      )
    );
    expect(recorded()).toEqual({
      address: "/issues/CORE-1/conversation?comment=head-b",
      href: "/issues/CORE-1/artifacts/notes-md#b-intro",
      index: 0,
      mark: undefined,
      row: "head-b",
    });
    // The record is the document's location's: Back to the address the chip was pressed at
    // reads none.
    await user.click(screen.getByRole("button", { name: "Back" }));
    await waitFor(() =>
      expect(screen.getByTestId("where")).toHaveTextContent(
        "/issues/CORE-1/conversation?comment=head-b"
      )
    );
    expect(recorded()).toBeUndefined();
  } finally {
    view.unmount();
  }
});

test("a link to another issue's document records nothing", async () => {
  const user = userEvent.setup();
  const view = drawPage("/issues/CORE-2/artifacts/notes-md");
  try {
    await user.click(screen.getByRole("link", { name: "the notes" }));
    await waitFor(() =>
      expect(screen.getByTestId("where")).toHaveTextContent("/issues/CORE-2/artifacts/notes-md")
    );
    expect(recorded()).toBeUndefined();
  } finally {
    view.unmount();
  }
});

/** The notes' own address, and the conversation's, where the row that cites them is drawn. */
const NOTES = "/issues/CORE-1/artifacts/notes-md";
const CONVERSATION = "/issues/CORE-1/conversation";

/** Whether the row's words draw their chip as the row is drawn, and how a case draws it later,
 *  as the words' reads come in. */
let wordsAtMount = true;
let drawWords: () => void = () => {};

/** A row of the outline that links the notes twice, as `NodeRow.tsx` draws one: the chip in its
 *  words (`RowText.tsx`, `data-row-chip`), drawn as `wordsAtMount` says or once a case draws it,
 *  after the node's own chip (`data-chip-name`), which is drawn with the row. */
function CitingRow(): ReactNode {
  const [words, setWords] = useState(wordsAtMount);
  useEffect(() => {
    drawWords = () => setWords(true);
  }, []);
  return (
    <div data-node-id="head-b" data-node-row="" data-row-key="head-b" tabIndex={-1}>
      {words ? (
        <span>
          The words of head-b, which cite{" "}
          <Link data-row-chip="" to={NOTES}>
            the notes
          </Link>
          .
        </span>
      ) : null}
      <Link data-chip-name="" to={NOTES}>
        document
      </Link>
    </div>
  );
}

/** The page's root at the address the router holds: the row at the conversation's address, and
 *  at the notes' a Close that follows their way back (`escapeWayBack`), which puts the focus
 *  where it says (`useReturnFocus`). */
function WayBackPage(): ReactNode {
  const chip = useChipRecord("CORE-1");
  const followWayBack = useFollowWayBack();
  useReturnFocus();
  return (
    <div data-issue-page="">
      {useLocation().pathname === NOTES ? (
        <button
          onClick={() => followWayBack(escapeWayBack("CORE-1", "notes-md", CONVERSATION, chip()))}
          type="button"
        >
          Close
        </button>
      ) : (
        <CitingRow />
      )}
    </div>
  );
}

// A row draws the node's own chip with the row and the chip in its words once their reads come
// in, so on the way back from a document the words chip opened, the row draws the node's chip to
// the same address first. The focus goes back to the chip the reader pressed once it is drawn,
// and not to the other link of its address.
test("the way back puts the focus on the chip the reader pressed, drawn after the node's own chip", async () => {
  const user = userEvent.setup();
  wordsAtMount = true;
  const view = render(
    <MemoryRouter initialEntries={[CONVERSATION]}>
      <WayBackPage />
    </MemoryRouter>
  );
  try {
    await user.click(screen.getByRole("link", { name: "the notes" }));
    const close = await screen.findByRole("button", { name: "Close" });
    wordsAtMount = false;
    await user.click(close);
    const nodeChip = await screen.findByRole("link", { name: "document" });
    expect(screen.queryByRole("link", { name: "the notes" })).toBeNull();
    act(() => drawWords());
    const wordsChip = screen.getByRole("link", { name: "the notes" });
    await waitFor(() => expect(wordsChip, "the focus is not on the words' chip").toHaveFocus());
    expect(nodeChip).not.toHaveFocus();
  } finally {
    view.unmount();
    wordsAtMount = true;
  }
});
