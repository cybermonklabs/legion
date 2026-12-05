import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { type ReactNode, useEffect, useState } from "react";
import { Link, MemoryRouter, useLocation, useNavigate } from "react-router-dom";

import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { graphNode } from "../../__tests__/graph-fixture";
import { answerRequests } from "../../__tests__/network";
import {
  artifactRecordHandler,
  decisionsAndReadMarkHandlers,
} from "../../__tests__/proof-document";
import { api } from "../../api/client";
import type { IssueDetails, IssueReferences } from "../../api/types";
import { DocumentRuntime } from "../doc/runtime";
import { parseIssuePath } from "../refs/page-routes";
import {
  type FollowRecord,
  FollowRecordProvider,
  KEPT_RECORDS,
  useFollowRecord,
} from "./chip-return";
import { artifact, issueDetails } from "./decisions-filter/decisions-fixtures";
import {
  escapeWayBack,
  useFollowWayBack,
  useOpenDocument,
  useReturnFocus,
} from "./document-address";
import { presetPath } from "./issue-address";
import { DETAILS_ATTRIBUTE } from "./margin-slot";
import { TWO_THREADS } from "./outline-fixtures";
import { ProvidersSlot } from "./slots/providers";
import { StageSlot } from "./slots/stage";
import { AppProviders, stubReads } from "./slots/stage-fixtures";

/**
 * The page's record of the follow that opened a document of the issue (part N's R1, R2, the
 * plan's location table): `RowText.tsx` follows a chip in place with no state, and every link
 * outside a row - in Details, in the header, in an opened document - follows with none either,
 * so the page hears each press on the document and records, for a chip, the row that held it,
 * its `href`, which of the row's links to that `href` it is, and the address it was pressed at,
 * for the document's way back, which puts the focus back on that chip; and for a link outside
 * every row the address it was pressed at alone, which Documents' list then goes back to.
 */

/** What the record reads at the location the router holds, as the case asks for it. */
let recorded: () => FollowRecord | undefined = () => undefined;

/** Reads the page's record of the follow that drew the location the router holds. */
function Recorded(): null {
  const { record } = useFollowRecord();
  recorded = () => record;
  return null;
}

/** The page's root around a row of the outline that holds `to` as a chip, at the address the
 *  router holds, with that address drawn, and Back. */
function Page({ to }: { to: string }): ReactNode {
  const { hash, pathname, search } = useLocation();
  const navigate = useNavigate();
  return (
    <FollowRecordProvider issueKey="CORE-1">
      <Recorded />
      <div data-issue-page="">
        <output data-testid="where">{`${pathname}${search}${hash}`}</output>
        <div data-node-id="head-b" data-node-row="" data-row-key="head-b">
          The words of head-b, which cite <Link to={to}>the notes</Link>.
        </div>
        <button onClick={() => navigate(-1)} type="button">
          Back
        </button>
      </div>
    </FollowRecordProvider>
  );
}

function drawPage(to: string) {
  return render(
    <MemoryRouter initialEntries={["/issues/CORE-1/conversation?comment=head-b"]}>
      <Page to={to} />
    </MemoryRouter>
  );
}

/** Where the router is, as the page draws it. */
function where(): HTMLElement {
  return screen.getByTestId("where");
}

test("a chip's follow keeps its record as before: its row, its href and its address", async () => {
  const user = userEvent.setup();
  const view = drawPage("/issues/CORE-1/artifacts/notes-md#b-intro");
  try {
    await user.click(screen.getByRole("link", { name: "the notes" }));
    await waitFor(() =>
      expect(where()).toHaveTextContent("/issues/CORE-1/artifacts/notes-md#b-intro")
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
      expect(where()).toHaveTextContent("/issues/CORE-1/conversation?comment=head-b")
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
    await waitFor(() => expect(where()).toHaveTextContent("/issues/CORE-2/artifacts/notes-md"));
    expect(recorded()).toBeUndefined();
  } finally {
    view.unmount();
  }
});

/** The notes' own address, and the conversation's, where the row that cites them is drawn. */
const NOTES = "/issues/CORE-1/artifacts/notes-md";
const CONVERSATION = "/issues/CORE-1/conversation";

/** The address the links outside every row are pressed at: a view, with words and a node. */
const PRESSED_AT = "/issues/CORE-1/spec?q=plan#b-r1";

/** Stops the browser's own follow of a press it takes itself, elsewhere - with a key held, of a
 *  link that downloads, or of one that names a window of its own - as the press bubbles to the
 *  document, after the page has heard it: that follow is no part of the case. */
function stopBrowsersOwn(event: globalThis.MouseEvent): void {
  const link = event.target instanceof Element ? event.target.closest("a") : null;
  const own =
    event.ctrlKey ||
    event.metaKey ||
    event.shiftKey ||
    link?.hasAttribute("download") === true ||
    (link?.target ?? "") !== "";
  if (own) event.preventDefault();
}

/** The page at the address the router holds with a link to the notes in each place a link
 *  outside every row stands: in the header and in the page's root, inside it, and in Details,
 *  which the shell draws outside it (`margin-slot.tsx`); with a link that downloads the notes,
 *  one that opens them in a window of its own, a control that opens them with no link, and
 *  Back. */
function LinksPage(): ReactNode {
  const { hash, pathname, search } = useLocation();
  const navigate = useNavigate();
  useEffect(() => {
    document.addEventListener("click", stopBrowsersOwn);
    return () => document.removeEventListener("click", stopBrowsersOwn);
  }, []);
  return (
    <FollowRecordProvider issueKey="CORE-1">
      <Recorded />
      <div data-issue-page="">
        <header>
          <Link to={`${NOTES}#b-intro`}>The notes, from the header</Link>
        </header>
        <output data-testid="where">{`${pathname}${search}${hash}`}</output>
        <p>
          <Link to={NOTES}>The notes, from the page</Link>
        </p>
        <a download="" href={NOTES}>
          Download the notes
        </a>
        <Link target="_blank" to={NOTES}>
          The notes, in a window of their own
        </Link>
        <button onClick={() => navigate(NOTES)} type="button">
          Open the notes
        </button>
        <button onClick={() => navigate(-1)} type="button">
          Back
        </button>
      </div>
      <aside {...{ [DETAILS_ATTRIBUTE]: "" }}>
        <Link to={`${NOTES}?mark=c-1`}>The notes, in Details</Link>
      </aside>
    </FollowRecordProvider>
  );
}

test("a link outside every row to a document of the issue records the address it was activated at, in Details as on the page", async () => {
  const user = userEvent.setup();
  const view = render(
    <MemoryRouter initialEntries={[PRESSED_AT]}>
      <LinksPage />
    </MemoryRouter>
  );
  try {
    for (const [name, to] of [
      ["The notes, in Details", `${NOTES}?mark=c-1`],
      ["The notes, from the page", NOTES],
      ["The notes, from the header", `${NOTES}#b-intro`],
    ] as const) {
      await user.click(screen.getByRole("link", { name }));
      await waitFor(() => expect(where().textContent).toBe(to));
      expect(recorded(), name).toEqual({ address: PRESSED_AT });
      await user.click(screen.getByRole("button", { name: "Back" }));
      await waitFor(() => expect(where().textContent).toBe(PRESSED_AT));
      expect(recorded(), `Back from the document ${name} opened`).toBeUndefined();
    }
    // A press with a key held, a link that downloads and one that names a window of its own are
    // each the browser's own follow, elsewhere: none records anything, so the document the page
    // opens next with no link reads no record.
    await user.keyboard("{Control>}");
    await user.click(screen.getByRole("link", { name: "The notes, from the page" }));
    await user.keyboard("{/Control}");
    await user.click(screen.getByRole("link", { name: "Download the notes" }));
    await user.click(screen.getByRole("link", { name: "The notes, in a window of their own" }));
    expect(where().textContent, "a press the browser follows itself moved the page").toBe(
      PRESSED_AT
    );
    await user.click(screen.getByRole("button", { name: "Open the notes" }));
    await waitFor(() => expect(where().textContent).toBe(NOTES));
    expect(recorded(), "a press the browser follows itself was recorded").toBeUndefined();
  } finally {
    view.unmount();
  }
});

/** The page at the address the router holds with a link whose href the URL parser refuses. */
function UnparsedLinkPage(): ReactNode {
  const { hash, pathname, search } = useLocation();
  return (
    <FollowRecordProvider issueKey="CORE-1">
      <Recorded />
      <div data-issue-page="">
        <output data-testid="where">{`${pathname}${search}${hash}`}</output>
        <a href="http://[x">An unparsed link</a>
      </div>
    </FollowRecordProvider>
  );
}

test("a press on a link whose href the URL parser refuses throws nothing and records nothing", async () => {
  const user = userEvent.setup();
  const thrown: unknown[] = [];
  const heard = (event: ErrorEvent) => thrown.push(event.error);
  // The browser's own follow of the link is no part of the case.
  const stop = (event: Event) => event.preventDefault();
  window.addEventListener("error", heard);
  document.addEventListener("click", stop);
  const view = render(
    <MemoryRouter initialEntries={[PRESSED_AT]}>
      <UnparsedLinkPage />
    </MemoryRouter>
  );
  try {
    await user.click(screen.getByRole("link", { name: "An unparsed link" }));
    expect(thrown, "the page's press listener threw on the unparsed href").toEqual([]);
    expect(where().textContent).toBe(PRESSED_AT);
    expect(recorded()).toBeUndefined();
  } finally {
    view.unmount();
    document.removeEventListener("click", stop);
    window.removeEventListener("error", heard);
  }
});

/** Another document of the issue, which a link in an opened document opens. */
const PLAN = "/issues/CORE-1/artifacts/plan-md";

/** The chip's record of the notes, pressed at the conversation's address. */
const CHIP_RECORD: FollowRecord = {
  address: CONVERSATION,
  href: NOTES,
  index: 0,
  mark: "data-row-chip",
  row: "head-b",
};

/** A version of the notes picked as the version control and the opened document's editor pick
 *  one (`useOpenDocument`), under the page's record, which the pick carries. */
function PickVersion(): ReactNode {
  const openDocument = useOpenDocument("CORE-1");
  return (
    <button onClick={() => openDocument(`${NOTES}?v=2`)} type="button">
      Pick version 2
    </button>
  );
}

/** The page at the address the router holds: a row of the outline that cites the notes as a
 *  chip; a link outside every row to the plan, at an address of its own on every location, as an
 *  opened document's "what it references" draws one; a version of the notes picked
 *  (`PickVersion`); Back; Back past as many entries as the map keeps records of; and Forward. */
function FollowsPage(): ReactNode {
  const { hash, key, pathname, search, state } = useLocation();
  const navigate = useNavigate();
  return (
    <FollowRecordProvider issueKey="CORE-1">
      <Recorded />
      <div data-issue-page="">
        <output data-state={JSON.stringify(state ?? null)} data-testid="where">
          {`${pathname}${search}${hash}`}
        </output>
        <div data-node-id="head-b" data-node-row="" data-row-key="head-b">
          The words of head-b, which cite{" "}
          <Link data-row-chip="" to={NOTES}>
            the notes
          </Link>
          .
        </div>
        <Link to={`${PLAN}?from=${key}`}>The plan</Link>
        <PickVersion />
        <button onClick={() => navigate(-1)} type="button">
          Back
        </button>
        <button onClick={() => navigate(-KEPT_RECORDS)} type="button">
          Back past every record kept
        </button>
        <button onClick={() => navigate(1)} type="button">
          Forward
        </button>
      </div>
    </FollowRecordProvider>
  );
}

function drawFollows() {
  return render(
    <MemoryRouter initialEntries={[CONVERSATION]}>
      <FollowsPage />
    </MemoryRouter>
  );
}

test("Back to a document a chip opened, after a link followed out of it, keeps the chip's record", async () => {
  const user = userEvent.setup();
  const view = drawFollows();
  try {
    await user.click(screen.getByRole("link", { name: "the notes" }));
    await waitFor(() => expect(where().textContent).toBe(NOTES));
    expect(recorded()).toEqual(CHIP_RECORD);
    await user.click(screen.getByRole("link", { name: "The plan" }));
    await waitFor(() => expect(where().textContent).toMatch(new RegExp(`^${PLAN}\\?from=`)));
    expect(recorded(), "the link out of the notes records the notes' address").toEqual({
      address: NOTES,
    });
    await user.click(screen.getByRole("button", { name: "Back" }));
    await waitFor(() => expect(where().textContent).toBe(NOTES));
    expect(recorded(), "Back to the notes lost the chip's record").toEqual(CHIP_RECORD);
  } finally {
    view.unmount();
  }
});

test("the record map keeps the 100 newest locations and drops the oldest", async () => {
  const user = userEvent.setup();
  const view = drawFollows();
  try {
    await user.click(screen.getByRole("link", { name: "the notes" }));
    await waitFor(() => expect(where().textContent).toBe(NOTES));
    expect(recorded()).toEqual(CHIP_RECORD);
    // As many follows again, each of a link outside every row to an address of its own: the
    // chip's record is the oldest of one more than the map keeps.
    for (let follow = 0; follow < KEPT_RECORDS; follow += 1) {
      const before = where().textContent;
      await user.click(screen.getByRole("link", { name: "The plan" }));
      await waitFor(() => expect(where().textContent).not.toBe(before));
    }
    expect(recorded(), "the newest follow holds no record").toEqual({
      address: expect.stringMatching(new RegExp(`^${PLAN}\\?from=`)),
    });
    await user.click(screen.getByRole("button", { name: "Back past every record kept" }));
    await waitFor(() => expect(where().textContent).toBe(NOTES));
    expect(recorded(), "the oldest record was kept").toBeUndefined();
    await user.click(screen.getByRole("button", { name: "Forward" }));
    await waitFor(() => expect(where().textContent).toMatch(new RegExp(`^${PLAN}\\?from=`)));
    expect(recorded(), "the oldest record kept was dropped").toEqual({ address: NOTES });
  } finally {
    view.unmount();
  }
});

test("a version picked in a document a chip opened carries the chip's record to the version", async () => {
  const user = userEvent.setup();
  const view = drawFollows();
  try {
    await user.click(screen.getByRole("link", { name: "the notes" }));
    await waitFor(() => expect(where().textContent).toBe(NOTES));
    await user.click(screen.getByRole("button", { name: "Pick version 2" }));
    await waitFor(() => expect(where().textContent).toBe(`${NOTES}?v=2`));
    expect(recorded(), "the version holds no record of the chip").toEqual(CHIP_RECORD);
    // The chip's record is the way back: the version hands over no address of its own but
    // Documents' list, which a cold load of the notes goes back to.
    expect(JSON.parse(where().dataset.state ?? "null")).toEqual({
      outline: presetPath("CORE-1", "documents"),
    });
  } finally {
    view.unmount();
  }
});

/** A comment's whole id, and the id written short that a `?mark=` names it by. */
const WHOLE_ID = "4c9f3e12-1111-4222-8333-444444444444";
const SHORT_ID = "4c9f3e12";

/** The issue with the notes beside its spec. */
const NOTES_DOCUMENT = artifact("artifact-notes", "notes-md");
const STAGE_ISSUE: IssueDetails = {
  ...issueDetails(),
  artifacts: [...(issueDetails().artifacts ?? []), NOTES_DOCUMENT],
};

/** The page's stage at the address the router holds under the page's own providers, as the
 *  page's root draws them, with a row that cites the notes as a chip at a `?mark=` that names a
 *  comment by its id written short, which the stage writes whole in place. */
function StagePage(): ReactNode {
  const { hash, pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <div data-issue-page="">
      <ProvidersSlot issue={STAGE_ISSUE} route={route}>
        <Recorded />
        <output data-testid="where">{`${pathname}${search}${hash}`}</output>
        <div data-node-id="head-b" data-node-row="" data-row-key="head-b">
          The words of head-b, which cite{" "}
          <Link data-row-chip="" to={`${NOTES}?mark=${SHORT_ID}`}>
            the notes
          </Link>
          .
        </div>
        <StageSlot issue={STAGE_ISSUE} route={route} />
      </ProvidersSlot>
    </div>
  );
}

test("a rewrite of a short id in the address of a document a chip opened keeps the chip's record", async () => {
  const reads = [
    ...stubReads(),
    spyOn(api, "listComments").mockResolvedValue([
      { ...(TWO_THREADS[0] as (typeof TWO_THREADS)[number]), id: WHOLE_ID },
    ]),
    // The short id's graph read answers the comment it names, under its whole id.
    spyOn(api, "getReferences").mockImplementation(async (reference) => ({
      edges: [],
      node: graphNode({
        id: WHOLE_ID,
        kind: "comment",
        ref: reference.replace(SHORT_ID, WHOLE_ID),
      }),
    })),
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "The notes",
      token: "sha256:notes",
      version: null,
      unsettled: true,
    }),
  ];
  // What an opened document reads beside its text: its record, its blocks, the issue's
  // decisions and the reader's read mark, and what the issue's documents reference.
  answerRequests(
    artifactRecordHandler((id) => (STAGE_ISSUE.artifacts ?? []).find((each) => each.id === id)),
    http.get("/api/v1/artifacts/:id/blocks", () => Response.json([])),
    http.get("/api/v1/issues/:key/references", () =>
      Response.json({
        linked_from: [],
        links: [],
        members: [],
        truncated: false,
      } satisfies IssueReferences)
    ),
    ...decisionsAndReadMarkHandlers()
  );
  const user = userEvent.setup();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={[presetPath("CORE-1", "documents")]}>
      <AppProviders client={client}>
        <DocumentRuntime.Provider value={fakeDocumentRuntime({ text: "The notes" }).runtime}>
          <StagePage />
        </DocumentRuntime.Provider>
      </AppProviders>
    </MemoryRouter>
  );
  try {
    await user.click(screen.getByRole("link", { name: "the notes" }));
    await waitFor(() => expect(where().textContent).toBe(`${NOTES}?mark=${WHOLE_ID}`));
    expect(recorded(), "the rewritten address holds no record of the chip").toEqual({
      address: presetPath("CORE-1", "documents"),
      href: `${NOTES}?mark=${SHORT_ID}`,
      index: 0,
      mark: "data-row-chip",
      row: "head-b",
    });
  } finally {
    view.unmount();
    for (const read of reads) read.mockRestore();
  }
});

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

/** At the notes, a Close that follows their way back (`escapeWayBack`) by the page's record,
 *  which puts the focus where it says (`useReturnFocus`); elsewhere, the row. */
function WayBackStage(): ReactNode {
  const { record } = useFollowRecord();
  const followWayBack = useFollowWayBack();
  useReturnFocus();
  return useLocation().pathname === NOTES ? (
    <button
      onClick={() => followWayBack(escapeWayBack("CORE-1", "notes-md", CONVERSATION, record))}
      type="button"
    >
      Close
    </button>
  ) : (
    <CitingRow />
  );
}

/** The page's root at the address the router holds, under the page's record. */
function WayBackPage(): ReactNode {
  return (
    <FollowRecordProvider issueKey="CORE-1">
      <div data-issue-page="">
        <WayBackStage />
      </div>
    </FollowRecordProvider>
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
